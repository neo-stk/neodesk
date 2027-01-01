package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

const pgSharedAddressBookColumns = `guid, name, note, owner_id, data, rev, self_join, created_at, updated_at`

func scanPgSharedAddressBook(row pgx.Row) (*SharedAddressBook, error) {
	b := &SharedAddressBook{}
	if err := row.Scan(&b.GUID, &b.Name, &b.Note, &b.OwnerID, &b.Data, &b.Rev, &b.SelfJoin, &b.CreatedAt, &b.UpdatedAt); err != nil {
		return nil, err
	}
	b.CreatedAt = httpx.TimeOf(b.CreatedAt.UTC())
	b.UpdatedAt = httpx.TimeOf(b.UpdatedAt.UTC())
	return b, nil
}

// ListSharedAddressBooks returns every shared address book by name.
func (pg *PostgresDB) ListSharedAddressBooks() ([]SharedAddressBook, error) {
	ctx, cancel := pg.opCtx()
	defer cancel()
	rows, err := pg.pool.Query(ctx, `SELECT `+pgSharedAddressBookColumns+` FROM shared_address_books ORDER BY LOWER(name), guid`)
	if err != nil {
		return nil, fmt.Errorf("db: list shared address books: %w", err)
	}
	defer rows.Close()
	out := []SharedAddressBook{}
	for rows.Next() {
		b, err := scanPgSharedAddressBook(rows)
		if err != nil {
			return nil, fmt.Errorf("db: list shared address books: %w", err)
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

// GetSharedAddressBook returns the book, or nil when there is none.
func (pg *PostgresDB) GetSharedAddressBook(guid string) (*SharedAddressBook, error) {
	ctx, cancel := pg.opCtx()
	defer cancel()
	b, err := scanPgSharedAddressBook(pg.pool.QueryRow(ctx, `SELECT `+pgSharedAddressBookColumns+` FROM shared_address_books WHERE guid = $1`, guid))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("db: get shared address book: %w", err)
	}
	return b, nil
}

// pgSharedAddressBookNameTaken reports whether a book other than guid has
// name, in any letter case.
func pgSharedAddressBookNameTaken(ctx context.Context, tx pgx.Tx, name, guid string) (bool, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM shared_address_books WHERE LOWER(name) = LOWER($1) AND guid <> $2`, name, guid).Scan(&n)
	return n > 0, err
}

// CreateSharedAddressBook stores a new book; an empty GUID gets a new
// UUID, an empty Data "{}". ErrSharedAddressBookNameTaken when another
// book has the name.
func (pg *PostgresDB) CreateSharedAddressBook(b *SharedAddressBook) error {
	if b.GUID == "" {
		b.GUID = uuid.NewString()
	}
	if strings.TrimSpace(b.Data) == "" {
		b.Data = "{}"
	}
	b.CreatedAt = httpx.TimeOf(orNow(b.CreatedAt.Time).Truncate(time.Second))
	b.UpdatedAt = b.CreatedAt
	b.Rev = 0
	ctx, cancel := pg.opCtx()
	defer cancel()
	tx, err := pg.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("db: create shared address book: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if taken, err := pgSharedAddressBookNameTaken(ctx, tx, b.Name, b.GUID); err != nil {
		return fmt.Errorf("db: create shared address book: %w", err)
	} else if taken {
		return ErrSharedAddressBookNameTaken
	}
	if _, err := tx.Exec(ctx, `INSERT INTO shared_address_books (guid, name, note, owner_id, data, rev, created_at, updated_at) VALUES ($1, $2, $3, $4, $5, 0, $6, $6)`,
		b.GUID, b.Name, b.Note, b.OwnerID, b.Data, b.CreatedAt); err != nil {
		return fmt.Errorf("db: create shared address book: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("db: create shared address book: %w", err)
	}
	return nil
}

// UpdateSharedAddressBook changes the name and note of a book.
// ErrSharedAddressBookNotFound when there is no such book,
// ErrSharedAddressBookNameTaken when another book has the name.
func (pg *PostgresDB) UpdateSharedAddressBook(guid, name, note string) error {
	ctx, cancel := pg.opCtx()
	defer cancel()
	tx, err := pg.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("db: update shared address book: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if taken, err := pgSharedAddressBookNameTaken(ctx, tx, name, guid); err != nil {
		return fmt.Errorf("db: update shared address book: %w", err)
	} else if taken {
		return ErrSharedAddressBookNameTaken
	}
	tag, err := tx.Exec(ctx, `UPDATE shared_address_books SET name = $1, note = $2, updated_at = NOW() WHERE guid = $3`, name, note, guid)
	if err != nil {
		return fmt.Errorf("db: update shared address book: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrSharedAddressBookNotFound
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("db: update shared address book: %w", err)
	}
	return nil
}

// SetSharedAddressBookSelfJoin turns on or off that devices may add
// themselves to a book.
func (pg *PostgresDB) SetSharedAddressBookSelfJoin(guid string, on bool) error {
	ctx, cancel := pg.opCtx()
	defer cancel()
	tag, err := pg.pool.Exec(ctx, `UPDATE shared_address_books SET self_join = $1, updated_at = NOW() WHERE guid = $2`, on, guid)
	if err != nil {
		return fmt.Errorf("db: set shared address book self join: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrSharedAddressBookNotFound
	}
	return nil
}

// GetSharedAddressBookByName returns the book with the name in any letter
// case, or nil when there is none.
func (pg *PostgresDB) GetSharedAddressBookByName(name string) (*SharedAddressBook, error) {
	ctx, cancel := pg.opCtx()
	defer cancel()
	b, err := scanPgSharedAddressBook(pg.pool.QueryRow(ctx, `SELECT `+pgSharedAddressBookColumns+` FROM shared_address_books WHERE LOWER(name) = LOWER($1)`, name))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("db: get shared address book by name: %w", err)
	}
	return b, nil
}

// SetSharedAddressBookOwner gives a book another owner, who then is no
// member of it any more. ErrSharedAddressBookNotFound when there is no
// such book.
func (pg *PostgresDB) SetSharedAddressBookOwner(guid string, ownerID int64) error {
	ctx, cancel := pg.opCtx()
	defer cancel()
	tx, err := pg.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("db: set shared address book owner: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tag, err := tx.Exec(ctx, `UPDATE shared_address_books SET owner_id = $1, updated_at = NOW() WHERE guid = $2`, ownerID, guid)
	if err != nil {
		return fmt.Errorf("db: set shared address book owner: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrSharedAddressBookNotFound
	}
	if _, err := tx.Exec(ctx, `DELETE FROM shared_address_book_members WHERE guid = $1 AND user_id = $2`, guid, ownerID); err != nil {
		return fmt.Errorf("db: set shared address book owner: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("db: set shared address book owner: %w", err)
	}
	return nil
}

// SaveSharedAddressBookData replaces the data of a book whose revision is
// still rev and counts the revision up. ErrSharedAddressBookChanged when
// another write came first, ErrSharedAddressBookNotFound when the book is
// gone.
func (pg *PostgresDB) SaveSharedAddressBookData(guid, data string, rev int64) error {
	ctx, cancel := pg.opCtx()
	defer cancel()
	tag, err := pg.pool.Exec(ctx, `UPDATE shared_address_books SET data = $1, rev = rev + 1, updated_at = NOW() WHERE guid = $2 AND rev = $3`, data, guid, rev)
	if err != nil {
		return fmt.Errorf("db: save shared address book: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	var n int
	if err := pg.pool.QueryRow(ctx, `SELECT COUNT(*) FROM shared_address_books WHERE guid = $1`, guid).Scan(&n); err != nil {
		return fmt.Errorf("db: save shared address book: %w", err)
	}
	if n == 0 {
		return ErrSharedAddressBookNotFound
	}
	return ErrSharedAddressBookChanged
}

// DeleteSharedAddressBook removes a book with its members.
func (pg *PostgresDB) DeleteSharedAddressBook(guid string) error {
	ctx, cancel := pg.opCtx()
	defer cancel()
	tx, err := pg.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("db: delete shared address book: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, stmt := range []string{
		`DELETE FROM shared_address_book_members WHERE guid = $1`,
		`DELETE FROM shared_address_books WHERE guid = $1`,
	} {
		if _, err := tx.Exec(ctx, stmt, guid); err != nil {
			return fmt.Errorf("db: delete shared address book: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("db: delete shared address book: %w", err)
	}
	return nil
}

func (pg *PostgresDB) querySharedAddressBookMembers(where string, arg any) ([]SharedAddressBookMember, error) {
	ctx, cancel := pg.opCtx()
	defer cancel()
	rows, err := pg.pool.Query(ctx, `SELECT guid, user_id, rule FROM shared_address_book_members WHERE `+where+` ORDER BY guid, user_id`, arg)
	if err != nil {
		return nil, fmt.Errorf("db: list shared address book members: %w", err)
	}
	defer rows.Close()
	out := []SharedAddressBookMember{}
	for rows.Next() {
		var m SharedAddressBookMember
		if err := rows.Scan(&m.GUID, &m.UserID, &m.Rule); err != nil {
			return nil, fmt.Errorf("db: list shared address book members: %w", err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// ListSharedAddressBookMembers returns the members of a book.
func (pg *PostgresDB) ListSharedAddressBookMembers(guid string) ([]SharedAddressBookMember, error) {
	return pg.querySharedAddressBookMembers(`guid = $1`, guid)
}

// ListSharedAddressBookMemberships returns the books an account is a
// member of, with its rule on each.
func (pg *PostgresDB) ListSharedAddressBookMemberships(userID int64) ([]SharedAddressBookMember, error) {
	return pg.querySharedAddressBookMembers(`user_id = $1`, userID)
}

// SetSharedAddressBookMembers replaces the members of a book.
func (pg *PostgresDB) SetSharedAddressBookMembers(guid string, members []SharedAddressBookMember) error {
	ctx, cancel := pg.opCtx()
	defer cancel()
	tx, err := pg.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("db: set shared address book members: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `DELETE FROM shared_address_book_members WHERE guid = $1`, guid); err != nil {
		return fmt.Errorf("db: set shared address book members: %w", err)
	}
	for _, m := range members {
		if _, err := tx.Exec(ctx, `INSERT INTO shared_address_book_members (guid, user_id, rule) VALUES ($1, $2, $3)
			ON CONFLICT (guid, user_id) DO UPDATE SET rule = EXCLUDED.rule`, guid, m.UserID, m.Rule); err != nil {
			return fmt.Errorf("db: set shared address book members: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("db: set shared address book members: %w", err)
	}
	return nil
}
