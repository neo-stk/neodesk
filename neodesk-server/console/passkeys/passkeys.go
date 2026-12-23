// Package passkeys keeps the passkeys and security keys of console
// accounts (WebAuthn credentials) and runs the browser ceremonies that add
// one and sign in with one.
//
// A passkey is a second factor next to the authenticator app, and it
// signs in without a password when the authenticator verified the person
// (a PIN, a fingerprint, the device's screen lock). The table
// passkey_credentials keeps one row per credential: the account, the name
// the person gave it, the relying party it was made for, and the
// credential record of the WebAuthn library as JSON (public key, sign
// counter, flags, transports). No secret is stored: the private key never
// leaves the authenticator.
//
// passkey_user_handles gives every account a random user handle, which the
// authenticator keeps with a discoverable credential and hands back at a
// sign-in without a user name. The account's row id is not used, so a
// handle tells nothing about the account and an id used again after a
// deletion matches no old passkey.
package passkeys

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// MaxPerAccount is how many passkeys one account may have.
const MaxPerAccount = 20

// MaxNameLength is the longest name of a passkey, in characters.
const MaxNameLength = 64

var tables = []struct{ sqlite, postgres string }{
	{`CREATE TABLE IF NOT EXISTS passkey_credentials (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			user_id INTEGER NOT NULL,
			credential_id TEXT NOT NULL UNIQUE,
			rp_id TEXT NOT NULL,
			name TEXT NOT NULL DEFAULT '',
			record TEXT NOT NULL,
			passwordless INTEGER NOT NULL DEFAULT 0,
			created_ms INTEGER NOT NULL,
			last_used_ms INTEGER
		)`,
		`CREATE TABLE IF NOT EXISTS passkey_credentials (
			id BIGSERIAL PRIMARY KEY,
			user_id BIGINT NOT NULL,
			credential_id TEXT NOT NULL UNIQUE,
			rp_id TEXT NOT NULL,
			name TEXT NOT NULL DEFAULT '',
			record TEXT NOT NULL,
			passwordless INTEGER NOT NULL DEFAULT 0,
			created_ms BIGINT NOT NULL,
			last_used_ms BIGINT
		)`},
	{`CREATE INDEX IF NOT EXISTS idx_passkey_credentials_user ON passkey_credentials(user_id)`,
		`CREATE INDEX IF NOT EXISTS idx_passkey_credentials_user ON passkey_credentials(user_id)`},
	{`CREATE TABLE IF NOT EXISTS passkey_user_handles (
			user_id INTEGER PRIMARY KEY,
			handle TEXT NOT NULL UNIQUE
		)`,
		`CREATE TABLE IF NOT EXISTS passkey_user_handles (
			user_id BIGINT PRIMARY KEY,
			handle TEXT NOT NULL UNIQUE
		)`},
}

// Ensure creates the tables when they are missing. Running it again
// changes nothing.
func Ensure(ctx context.Context, db *store.DB) error {
	for _, t := range tables {
		if _, err := db.Exec(ctx, db.Pick(t.sqlite, t.postgres)); err != nil {
			return fmt.Errorf("passkeys: %w", err)
		}
	}
	return nil
}

// Errors the routes answer with their own text.
var (
	// ErrNotFound is a passkey that does not exist or is another account's.
	ErrNotFound = errors.New("passkey not found")
	// ErrTooMany is an account that has MaxPerAccount passkeys already.
	ErrTooMany = errors.New("too many passkeys")
	// ErrBadName is a name that is empty, too long or has control
	// characters.
	ErrBadName = errors.New("passkey name not allowed")
	// ErrKnown is a credential that is registered already.
	ErrKnown = errors.New("passkey registered already")
)

// Passkey is a stored credential as the console lists it.
type Passkey struct {
	ID     int64  `json:"id"`
	UserID int64  `json:"-"`
	Name   string `json:"name"`
	// RPID is the domain the passkey was made for. It signs in only there.
	RPID string `json:"rp_id"`
	// Passwordless says the authenticator keeps the credential and
	// verified the person when it was made: it signs in without a
	// password.
	Passwordless bool `json:"passwordless"`
	// Synced says the passkey is backed up by its provider (a password
	// manager, the phone's account); a security key is not.
	Synced     bool            `json:"synced"`
	CreatedAt  httpx.MilliTime `json:"created_at"`
	LastUsedAt httpx.MilliTime `json:"last_used_at"`

	credentialID string
	record       webauthn.Credential
}

// Store reads and writes passkeys.
type Store struct {
	db  *store.DB
	now func() time.Time
}

// New returns a Store on db. A nil now is time.Now.
func New(db *store.DB, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{db: db, now: now}
}

// CleanName returns the name trimmed, or ErrBadName.
func CleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > MaxNameLength || !utf8.ValidString(name) {
		return "", ErrBadName
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return "", ErrBadName
		}
	}
	return name, nil
}

const passkeyColumns = `id, user_id, credential_id, rp_id, name, record, passwordless, created_ms, last_used_ms`

func scanPasskey(scan func(...any) error) (*Passkey, error) {
	var (
		p            Passkey
		record       string
		passwordless int64
		lastUsed     sql.NullInt64
	)
	if err := scan(&p.ID, &p.UserID, &p.credentialID, &p.RPID, &p.Name, &record, &passwordless, &p.CreatedAt, &lastUsed); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(record), &p.record); err != nil {
		return nil, fmt.Errorf("passkeys: read the record of passkey %d: %w", p.ID, err)
	}
	p.Passwordless = passwordless != 0
	p.Synced = p.record.Flags.BackupEligible
	p.LastUsedAt = httpx.MilliTime(lastUsed.Int64)
	return &p, nil
}

// missingTable reports an error of a database where the console never
// made the table, read by a process that did not set it up.
func missingTable(db *store.DB, err error) bool {
	return err != nil && strings.Contains(err.Error(), db.Pick("no such table", "does not exist"))
}

// List returns the account's passkeys, oldest first.
func (s *Store) List(ctx context.Context, userID int64) ([]Passkey, error) {
	rows, err := s.db.Query(ctx, `SELECT `+passkeyColumns+` FROM passkey_credentials WHERE user_id = ? ORDER BY id`, userID)
	if missingTable(s.db, err) {
		return []Passkey{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("passkeys: list: %w", err)
	}
	defer rows.Close()
	out := []Passkey{}
	for rows.Next() {
		p, err := scanPasskey(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, *p)
	}
	return out, rows.Err()
}

// Count returns how many passkeys the account has.
func (s *Store) Count(ctx context.Context, userID int64) (int, error) {
	return Count(ctx, s.db, userID)
}

// Count returns how many passkeys the account has on q; 0 where the
// table does not exist yet.
func Count(ctx context.Context, db *store.DB, userID int64) (int, error) {
	var n int
	err := db.QueryRow(ctx, `SELECT COUNT(*) FROM passkey_credentials WHERE user_id = ?`, userID).Scan(&n)
	if missingTable(db, err) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("passkeys: count: %w", err)
	}
	return n, nil
}

// PasswordlessAccounts returns the accounts with a passkey that signs in
// without a password.
func (s *Store) PasswordlessAccounts(ctx context.Context) ([]int64, error) {
	rows, err := s.db.Query(ctx, `SELECT DISTINCT user_id FROM passkey_credentials WHERE passwordless <> 0`)
	if missingTable(s.db, err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("passkeys: passwordless accounts: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Counts returns the number of passkeys of every account that has one.
func (s *Store) Counts(ctx context.Context) (map[int64]int, error) {
	out := map[int64]int{}
	rows, err := s.db.Query(ctx, `SELECT user_id, COUNT(*) FROM passkey_credentials GROUP BY user_id`)
	if missingTable(s.db, err) {
		return out, nil
	}
	if err != nil {
		return nil, fmt.Errorf("passkeys: counts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// Get returns one passkey of the account, or ErrNotFound.
func (s *Store) Get(ctx context.Context, userID, id int64) (*Passkey, error) {
	row := s.db.QueryRow(ctx, `SELECT `+passkeyColumns+` FROM passkey_credentials WHERE id = ? AND user_id = ?`, id, userID)
	p, err := scanPasskey(row.Scan)
	if errors.Is(err, sql.ErrNoRows) || missingTable(s.db, err) {
		return nil, ErrNotFound
	}
	return p, err
}

// byCredentialID returns the passkey with this credential id, or
// ErrNotFound.
func (s *Store) byCredentialID(ctx context.Context, credentialID []byte) (*Passkey, error) {
	row := s.db.QueryRow(ctx, `SELECT `+passkeyColumns+` FROM passkey_credentials WHERE credential_id = ?`, encode(credentialID))
	p, err := scanPasskey(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return p, err
}

// Rename gives a passkey of the account a new name.
func (s *Store) Rename(ctx context.Context, userID, id int64, name string) (*Passkey, error) {
	name, err := CleanName(name)
	if err != nil {
		return nil, err
	}
	res, err := s.db.Exec(ctx, `UPDATE passkey_credentials SET name = ? WHERE id = ? AND user_id = ?`, name, id, userID)
	if err != nil {
		return nil, fmt.Errorf("passkeys: rename: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.Get(ctx, userID, id)
}

// Remove deletes a passkey of the account and returns it as it was.
func (s *Store) Remove(ctx context.Context, userID, id int64) (*Passkey, error) {
	p, err := s.Get(ctx, userID, id)
	if err != nil {
		return nil, err
	}
	res, err := s.db.Exec(ctx, `DELETE FROM passkey_credentials WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return nil, fmt.Errorf("passkeys: remove: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return p, nil
}

// RemoveAll deletes every passkey of the account and returns how many
// there were. An admin's reset of the account's second factor and the
// account's deletion call it.
func (s *Store) RemoveAll(ctx context.Context, userID int64) (int, error) {
	return RemoveAll(ctx, s.db, userID)
}

// RemoveAll deletes every passkey of the account on db.
func RemoveAll(ctx context.Context, db *store.DB, userID int64) (int, error) {
	res, err := db.Exec(ctx, `DELETE FROM passkey_credentials WHERE user_id = ?`, userID)
	if missingTable(db, err) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("passkeys: remove all: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// ForgetAccount deletes the passkeys and the user handle of an account
// that is deleted, so nothing of it is left to match.
func ForgetAccount(ctx context.Context, db *store.DB, userID int64) error {
	if _, err := RemoveAll(ctx, db, userID); err != nil {
		return err
	}
	_, err := db.Exec(ctx, `DELETE FROM passkey_user_handles WHERE user_id = ?`, userID)
	if missingTable(db, err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("passkeys: forget the account: %w", err)
	}
	return nil
}

// handle returns the account's user handle, made on first use.
func (s *Store) handle(ctx context.Context, userID int64) ([]byte, error) {
	var text string
	err := s.db.QueryRow(ctx, `SELECT handle FROM passkey_user_handles WHERE user_id = ?`, userID).Scan(&text)
	if err == nil {
		return decode(text)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("passkeys: read the user handle: %w", err)
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	if _, err := s.db.Exec(ctx, `INSERT INTO passkey_user_handles (user_id, handle) VALUES (?, ?) ON CONFLICT (user_id) DO NOTHING`, userID, encode(raw)); err != nil {
		return nil, fmt.Errorf("passkeys: store the user handle: %w", err)
	}
	// Of two requests that made one at once, the stored one counts
	if err := s.db.QueryRow(ctx, `SELECT handle FROM passkey_user_handles WHERE user_id = ?`, userID).Scan(&text); err != nil {
		return nil, fmt.Errorf("passkeys: read the user handle: %w", err)
	}
	return decode(text)
}

// userOfHandle returns the account of a user handle, 0 for none.
func (s *Store) userOfHandle(ctx context.Context, handle []byte) (int64, error) {
	var id int64
	err := s.db.QueryRow(ctx, `SELECT user_id FROM passkey_user_handles WHERE handle = ?`, encode(handle)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("passkeys: look up the user handle: %w", err)
	}
	return id, nil
}

// add stores a new credential of the account.
func (s *Store) add(ctx context.Context, userID int64, rpID, name string, cred *webauthn.Credential, passwordless bool) (*Passkey, error) {
	record, err := json.Marshal(cred)
	if err != nil {
		return nil, err
	}
	var id int64
	err = s.db.InTx(ctx, func(tx *store.Tx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM passkey_credentials WHERE user_id = ?`, userID).Scan(&n); err != nil {
			return err
		}
		if n >= MaxPerAccount {
			return ErrTooMany
		}
		var known int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM passkey_credentials WHERE credential_id = ?`, encode(cred.ID)).Scan(&known); err != nil {
			return err
		}
		if known > 0 {
			return ErrKnown
		}
		flag := 0
		if passwordless {
			flag = 1
		}
		id, err = tx.Insert(ctx, `INSERT INTO passkey_credentials (user_id, credential_id, rp_id, name, record, passwordless, created_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, userID, encode(cred.ID), rpID, name, string(record), flag, s.now().UnixMilli())
		return err
	})
	if err != nil {
		if errors.Is(err, ErrTooMany) || errors.Is(err, ErrKnown) {
			return nil, err
		}
		return nil, fmt.Errorf("passkeys: add: %w", err)
	}
	return s.Get(ctx, userID, id)
}

// used notes a sign-in with the passkey: the new record (sign counter,
// flags) and the time.
func (s *Store) used(ctx context.Context, p *Passkey, cred *webauthn.Credential) error {
	record, err := json.Marshal(cred)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, `UPDATE passkey_credentials SET record = ?, last_used_ms = ? WHERE id = ?`, string(record), s.now().UnixMilli(), p.ID)
	if err != nil {
		return fmt.Errorf("passkeys: note the sign-in: %w", err)
	}
	return nil
}

func encode(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func decode(s string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(s) }
