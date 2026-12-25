package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/sqliteuri"
)

// The email address a single sign-on account belongs to is the one of its
// profile (users.email), unless a note in server_config says otherwise:
// the provider did not vouch for that address, the profile holds a cut
// one, or the database has no profile columns (the server without its
// console). The note counts only as long as the profile has the address it
// was written for, so an address SCIM or an administrator gave since
// counts by itself.

// SignOnAddressKey is the server_config key of the note of the account id.
func SignOnAddressKey(id int64) string { return "signon_address_" + strconv.FormatInt(id, 10) }

// signOnNote is the value of the note.
type signOnNote struct {
	// Profile is the address in the profile the note was written for.
	Profile string `json:"profile"`
	// Verified is the address the account belongs to, "" for none.
	Verified string `json:"verified"`
}

// signOnAddress is what the database has about an account's address.
type signOnAddress struct {
	profile string
	note    string
}

// verified is the address the account belongs to, "" when none is known.
func (a signOnAddress) verified() (string, error) {
	if a.note == "" {
		return a.profile, nil
	}
	var n signOnNote
	if err := json.Unmarshal([]byte(a.note), &n); err != nil {
		return "", fmt.Errorf("the note on the account's address: %w", err)
	}
	if n.Profile != a.profile {
		return a.profile, nil
	}
	return n.Verified, nil
}

// after is the note once profile is stored for a sign-in with address; ""
// is none. An address that is not verified leaves the one before.
func (a signOnAddress) after(profile, address string, verified bool) (string, error) {
	owner := address
	if !verified {
		var err error
		if owner, err = a.verified(); err != nil {
			return "", err
		}
	}
	if owner == profile {
		return "", nil
	}
	raw, err := json.Marshal(signOnNote{Profile: profile, Verified: owner})
	return string(raw), err
}

// userColumns are the profile columns the users table has.
func userColumns(count func(column string) (int, error)) (func(column string) bool, error) {
	has := map[string]bool{}
	for _, column := range []string{"email", "first_name", "last_name"} {
		n, err := count(column)
		if err != nil {
			return nil, err
		}
		has[column] = n > 0
	}
	return func(column string) bool { return has[column] }, nil
}

// signOnStatements are the parts of StoreSignOn's update: the profile
// columns with their values, and the note.
func (a signOnAddress) signOnStatements(address, displayName string, verified bool, has func(string) bool) (sets []string, values []any, note string, err error) {
	sets, values = providerProfile(address, displayName, has)
	if address == "" {
		return sets, values, a.note, nil
	}
	profile := ""
	if has("email") {
		profile = values[0].(string)
	}
	note, err = a.after(profile, address, verified)
	return sets, values, note, err
}

func (s *SQLiteDB) userColumns() (func(string) bool, error) {
	return userColumns(func(column string) (n int, err error) {
		err = s.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('users') WHERE name = ?`, column).Scan(&n)
		return n, err
	})
}

func (pg *PostgresDB) userColumns() (func(string) bool, error) {
	return userColumns(func(column string) (n int, err error) {
		err = pg.pool.QueryRow(pg.ctx, `SELECT COUNT(*) FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = 'users' AND column_name = $1`, column).Scan(&n)
		return n, err
	})
}

// emailColumn is what a query reads the profile's address from.
func emailColumn(has func(string) bool) string {
	if has("email") {
		return `COALESCE(email, '')`
	}
	return `''`
}

// SignOnAddress returns the email address a single sign-on account belongs
// to, or "" when none is known.
func (s *SQLiteDB) SignOnAddress(id int64) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	has, err := s.userColumns()
	if err != nil {
		return "", fmt.Errorf("db: SignOnAddress: %w", err)
	}
	var a signOnAddress
	err = s.db.QueryRow(`SELECT `+emailColumn(has)+`, COALESCE((SELECT value FROM server_config WHERE key = ?), '') FROM users WHERE id = ?`,
		SignOnAddressKey(id), id).Scan(&a.profile, &a.note)
	if err != nil {
		return "", fmt.Errorf("db: SignOnAddress: %w", err)
	}
	return a.verified()
}

// SignOnAddress returns the email address a single sign-on account belongs
// to, or "" when none is known.
func (pg *PostgresDB) SignOnAddress(id int64) (string, error) {
	has, err := pg.userColumns()
	if err != nil {
		return "", fmt.Errorf("db: SignOnAddress: %w", err)
	}
	var a signOnAddress
	err = pg.pool.QueryRow(pg.ctx, `SELECT `+emailColumn(has)+`, COALESCE((SELECT value FROM server_config WHERE key = $1), '') FROM users WHERE id = $2`,
		SignOnAddressKey(id), id).Scan(&a.profile, &a.note)
	if err != nil {
		return "", fmt.Errorf("db: SignOnAddress: %w", err)
	}
	return a.verified()
}

// signOnAddressesQuery reads the name, the profile's address and the note
// of every account OpenID Connect or SCIM made.
func signOnAddressesQuery(has func(string) bool) string {
	return `SELECT username, ` + emailColumn(has) + `, COALESCE(c.value, '') FROM users
		LEFT JOIN server_config c ON c.key = 'signon_address_' || CAST(users.id AS TEXT)
		WHERE auth_provider IN ('` + AuthProviderOIDC + `', '` + AuthProviderSCIM + `')`
}

// readSignOnAddresses reads the rows of signOnAddressesQuery. A note that
// can't be read leaves its account without an address and the others alone.
func readSignOnAddresses(next func() bool, scan func(...any) error) (map[string]string, error) {
	addresses := map[string]string{}
	for next() {
		var name string
		var a signOnAddress
		if err := scan(&name, &a.profile, &a.note); err != nil {
			return nil, err
		}
		address, err := a.verified()
		if err != nil {
			log.Printf("[db] The account %s: %v", name, err)
		}
		addresses[name] = address
	}
	return addresses, nil
}

// SignOnAddresses returns the email address each single sign-on account
// belongs to, by the account's name; "" when none is known.
func (s *SQLiteDB) SignOnAddresses() (map[string]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	has, err := s.userColumns()
	if err != nil {
		return nil, fmt.Errorf("db: SignOnAddresses: %w", err)
	}
	rows, err := s.db.Query(signOnAddressesQuery(has))
	if err != nil {
		return nil, fmt.Errorf("db: SignOnAddresses: %w", err)
	}
	defer rows.Close()
	addresses, err := readSignOnAddresses(rows.Next, rows.Scan)
	if err = errors.Join(err, rows.Err()); err != nil {
		return nil, fmt.Errorf("db: SignOnAddresses: %w", err)
	}
	return addresses, nil
}

// SignOnAddresses returns the email address each single sign-on account
// belongs to, by the account's name; "" when none is known.
func (pg *PostgresDB) SignOnAddresses() (map[string]string, error) {
	has, err := pg.userColumns()
	if err != nil {
		return nil, fmt.Errorf("db: SignOnAddresses: %w", err)
	}
	rows, err := pg.pool.Query(pg.ctx, signOnAddressesQuery(has))
	if err != nil {
		return nil, fmt.Errorf("db: SignOnAddresses: %w", err)
	}
	defer rows.Close()
	addresses, err := readSignOnAddresses(rows.Next, rows.Scan)
	if err = errors.Join(err, rows.Err()); err != nil {
		return nil, fmt.Errorf("db: SignOnAddresses: %w", err)
	}
	return addresses, nil
}

// userColumnsIn is userColumns for a command, which has no Database.
func userColumnsIn(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, postgres bool) (func(string) bool, error) {
	query := `SELECT COUNT(*) FROM pragma_table_info('users') WHERE name = ?`
	if postgres {
		query = `SELECT COUNT(*) FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = 'users' AND column_name = $1`
	}
	return userColumns(func(column string) (n int, err error) {
		err = q.QueryRowContext(ctx, query, column).Scan(&n)
		return n, err
	})
}

// SignOnAddressesIn is SignOnAddresses for a command, which has no Database.
func SignOnAddressesIn(ctx context.Context, q *sql.DB, postgres bool) (map[string]string, error) {
	has, err := userColumnsIn(ctx, q, postgres)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, signOnAddressesQuery(has))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	addresses, err := readSignOnAddresses(rows.Next, rows.Scan)
	return addresses, errors.Join(err, rows.Err())
}

// SignOnAccount is an account of OpenID Connect or SCIM.
type SignOnAccount struct {
	ID       int64
	Name     string
	Provider string
	// Address is the one the account belongs to, "" when none is known.
	Address  string
	Disabled bool
	// Unconfirmed: an address is stored, but the provider did not vouch
	// for it, or the note about it can't be read.
	Unconfirmed bool
}

// SignOnAccounts returns the accounts of OpenID Connect and SCIM by name,
// for a command, which has no Database.
func SignOnAccounts(ctx context.Context, tx *sql.Tx, postgres bool) ([]SignOnAccount, error) {
	has, err := userColumnsIn(ctx, tx, postgres)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT users.id, username, auth_provider, users.disabled, `+emailColumn(has)+`, COALESCE(c.value, '') FROM users
		LEFT JOIN server_config c ON c.key = 'signon_address_' || CAST(users.id AS TEXT)
		WHERE auth_provider IN ('`+AuthProviderOIDC+`', '`+AuthProviderSCIM+`') ORDER BY username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var accounts []SignOnAccount
	for rows.Next() {
		var account SignOnAccount
		var a signOnAddress
		if err := rows.Scan(&account.ID, &account.Name, &account.Provider, &account.Disabled, &a.profile, &a.note); err != nil {
			return nil, err
		}
		account.Address, _ = a.verified()
		account.Unconfirmed = account.Address == "" && (a.profile != "" || a.note != "")
		accounts = append(accounts, account)
	}
	return accounts, rows.Err()
}

// EnterSignOnAddress is EnterSignOnAddressIn in a transaction of its own.
func EnterSignOnAddress(ctx context.Context, q *sql.DB, postgres bool, id int64, address string) error {
	tx, err := q.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := EnterSignOnAddressIn(ctx, tx, postgres, id, address); err != nil {
		return err
	}
	return tx.Commit()
}

// EnterSignOnAddressIn makes address the one the account belongs to, for a
// command, which has no Database: in the profile, or in the note when the
// database has no profile columns.
func EnterSignOnAddressIn(ctx context.Context, tx *sql.Tx, postgres bool, id int64, address string) error {
	has, err := userColumnsIn(ctx, tx, postgres)
	if err != nil {
		return err
	}
	email, forget, write := `UPDATE users SET email = ? WHERE id = ?`, `DELETE FROM server_config WHERE key = ?`,
		`INSERT INTO server_config (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`
	if postgres {
		email, forget, write = `UPDATE users SET email = $1 WHERE id = $2`, `DELETE FROM server_config WHERE key = $1`,
			`INSERT INTO server_config (key, value) VALUES ($1, $2) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`
	}
	if has("email") {
		if _, err := tx.ExecContext(ctx, email, address, id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, forget, SignOnAddressKey(id))
	} else {
		var note string
		if note, err = (signOnAddress{}).after("", address, true); err == nil {
			_, err = tx.ExecContext(ctx, write, SignOnAddressKey(id), note)
		}
	}
	return err
}

// StoreSignOn stores the email address and display name of a single
// sign-on in the profile, as UpdateUserFromProvider does, and whether the
// provider vouched for the address: one it did not leaves the address the
// account belongs to as it was.
func (s *SQLiteDB) StoreSignOn(id int64, address string, verified bool, displayName string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	has, err := s.userColumns()
	if err != nil {
		return fmt.Errorf("db: StoreSignOn: %w", err)
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("db: StoreSignOn: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var a signOnAddress
	key := SignOnAddressKey(id)
	if err := tx.QueryRow(`SELECT `+emailColumn(has)+`, COALESCE((SELECT value FROM server_config WHERE key = ?), '') FROM users WHERE id = ?`,
		key, id).Scan(&a.profile, &a.note); err != nil {
		return fmt.Errorf("db: StoreSignOn: %w", err)
	}
	sets, values, note, err := a.signOnStatements(address, displayName, verified, has)
	if err != nil {
		return fmt.Errorf("db: StoreSignOn: %w", err)
	}
	if len(sets) > 0 {
		if _, err := tx.Exec("UPDATE users SET "+strings.Join(sets, " = ?, ")+" = ? WHERE id = ?", append(values, id)...); err != nil {
			return fmt.Errorf("db: StoreSignOn: %w", err)
		}
	}
	switch {
	case note == a.note:
	case note == "":
		_, err = tx.Exec(`DELETE FROM server_config WHERE key = ?`, key)
	default:
		_, err = tx.Exec(`INSERT INTO server_config (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, key, note)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		return fmt.Errorf("db: StoreSignOn: %w", err)
	}
	return nil
}

// StoreSignOn stores the email address and display name of a single
// sign-on in the profile, as UpdateUserFromProvider does, and whether the
// provider vouched for the address: one it did not leaves the address the
// account belongs to as it was.
func (pg *PostgresDB) StoreSignOn(id int64, address string, verified bool, displayName string) error {
	has, err := pg.userColumns()
	if err != nil {
		return fmt.Errorf("db: StoreSignOn: %w", err)
	}
	tx, err := pg.pool.Begin(pg.ctx)
	if err != nil {
		return fmt.Errorf("db: StoreSignOn: %w", err)
	}
	defer func() { _ = tx.Rollback(pg.ctx) }()
	var a signOnAddress
	key := SignOnAddressKey(id)
	if err := tx.QueryRow(pg.ctx, `SELECT `+emailColumn(has)+`, COALESCE((SELECT value FROM server_config WHERE key = $1), '') FROM users WHERE id = $2 FOR UPDATE`,
		key, id).Scan(&a.profile, &a.note); err != nil {
		return fmt.Errorf("db: StoreSignOn: %w", err)
	}
	sets, values, note, err := a.signOnStatements(address, displayName, verified, has)
	if err != nil {
		return fmt.Errorf("db: StoreSignOn: %w", err)
	}
	if len(sets) > 0 {
		parts := make([]string, len(sets))
		for i, column := range sets {
			parts[i] = fmt.Sprintf("%s = $%d", column, i+1)
		}
		if _, err := tx.Exec(pg.ctx, fmt.Sprintf("UPDATE users SET %s WHERE id = $%d", strings.Join(parts, ", "), len(sets)+1), append(values, id)...); err != nil {
			return fmt.Errorf("db: StoreSignOn: %w", err)
		}
	}
	switch {
	case note == a.note:
	case note == "":
		_, err = tx.Exec(pg.ctx, `DELETE FROM server_config WHERE key = $1`, key)
	default:
		_, err = tx.Exec(pg.ctx, `INSERT INTO server_config (key, value) VALUES ($1, $2) ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value`, key, note)
	}
	if err == nil {
		err = tx.Commit(pg.ctx)
	}
	if err != nil {
		return fmt.Errorf("db: StoreSignOn: %w", err)
	}
	return nil
}

// UsersNamed returns the accounts whose name is username in any letter
// case, the one with exactly that name first.
func (s *SQLiteDB) UsersNamed(username string) ([]*User, error) {
	names, err := s.namesLike(username)
	if err != nil {
		return nil, fmt.Errorf("db: UsersNamed: %w", err)
	}
	return usersByName(names, s.GetUser)
}

func (s *SQLiteDB) namesLike(username string) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.db.Query(`SELECT username FROM users WHERE `+sqliteuri.FoldCase+`(username) = `+sqliteuri.FoldCase+`(?) ORDER BY username = ? DESC, id`, username, username)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

// UsersNamed returns the accounts whose name is username in any letter
// case, the one with exactly that name first.
func (pg *PostgresDB) UsersNamed(username string) ([]*User, error) {
	rows, err := pg.pool.Query(pg.ctx, `SELECT username FROM users WHERE LOWER(username) = LOWER($1) ORDER BY (username = $1) DESC, id`, username)
	if err != nil {
		return nil, fmt.Errorf("db: UsersNamed: %w", err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("db: UsersNamed: %w", err)
	}
	return usersByName(names, pg.GetUser)
}

// usersByName loads the accounts of names; one that is gone since is left
// out.
func usersByName(names []string, get func(string) (*User, error)) ([]*User, error) {
	var users []*User
	for _, name := range names {
		u, err := get(name)
		if err != nil {
			return nil, fmt.Errorf("db: UsersNamed: %w", err)
		}
		if u != nil {
			users = append(users, u)
		}
	}
	return users, nil
}
