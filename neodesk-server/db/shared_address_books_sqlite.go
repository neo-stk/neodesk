package db

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/sqliteuri"
)

const sqliteSharedAddressBookColumns = `guid, name, note, owner_id, data, rev, self_join, created_at, updated_at`

func scanSQLiteSharedAddressBook(row interface{ Scan(...any) error }) (*SharedAddressBook, error) {
	b := &SharedAddressBook{}
	var created, updated string
	if err := row.Scan(&b.GUID, &b.Name, &b.Note, &b.OwnerID, &b.Data, &b.Rev, &b.SelfJoin, &created, &updated); err != nil {
		return nil, err
	}
	b.CreatedAt = httpx.TimeOf(parseSQLiteDateTime(created))
	b.UpdatedAt = httpx.TimeOf(parseSQLiteDateTime(updated))
	return b, nil
}

// ListSharedAddressBooks returns every shared address book by name.
func (s *SQLiteDB) ListSharedAddressBooks() ([]SharedAddressBook, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.db.Query(`SELECT ` + sqliteSharedAddressBookColumns + ` FROM shared_address_books ORDER BY LOWER(name), guid`)
	if err != nil {
		return nil, fmt.Errorf("db: list shared address books: %w", err)
	}
	defer rows.Close()
	out := []SharedAddressBook{}
	for rows.Next() {
		b, err := scanSQLiteSharedAddressBook(rows)
		if err != nil {
			return nil, fmt.Errorf("db: list shared address books: %w", err)
		}
		out = append(out, *b)
	}
	return out, rows.Err()
}

// GetSharedAddressBook returns the book, or nil when there is none.
func (s *SQLiteDB) GetSharedAddressBook(guid string) (*SharedAddressBook, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, err := scanSQLiteSharedAddressBook(s.db.QueryRow(`SELECT `+sqliteSharedAddressBookColumns+` FROM shared_address_books WHERE guid = ?`, guid))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("db: get shared address book: %w", err)
	}
	return b, nil
}

// sqliteSharedAddressBookNameTaken reports whether a book other than guid
// has name, in any letter case. A name guid has already stays its own, also
// beside a book that differs from it in letter case only.
func sqliteSharedAddressBookNameTaken(tx *sql.Tx, name, guid string) (bool, error) {
	var n int
	err := tx.QueryRow(`SELECT COUNT(*) FROM shared_address_books WHERE `+sqliteuri.FoldCase+`(name) = `+sqliteuri.FoldCase+`(?) AND guid <> ?
		AND NOT EXISTS (SELECT 1 FROM shared_address_books WHERE guid = ? AND name = ?)`, name, guid, guid, name).Scan(&n)
	return n > 0, err
}

// CreateSharedAddressBook stores a new book; an empty GUID gets a new
// UUID, an empty Data "{}". ErrSharedAddressBookNameTaken when another
// book has the name.
func (s *SQLiteDB) CreateSharedAddressBook(b *SharedAddressBook) error {
	if b.GUID == "" {
		b.GUID = uuid.NewString()
	}
	if strings.TrimSpace(b.Data) == "" {
		b.Data = "{}"
	}
	b.CreatedAt = httpx.TimeOf(orNow(b.CreatedAt.Time))
	b.UpdatedAt = b.CreatedAt
	b.Rev = 0
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("db: create shared address book: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if taken, err := sqliteSharedAddressBookNameTaken(tx, b.Name, b.GUID); err != nil {
		return fmt.Errorf("db: create shared address book: %w", err)
	} else if taken {
		return ErrSharedAddressBookNameTaken
	}
	if _, err := tx.Exec(`INSERT INTO shared_address_books (guid, name, note, owner_id, data, rev, created_at, updated_at) VALUES (?, ?, ?, ?, ?, 0, ?, ?)`,
		b.GUID, b.Name, b.Note, b.OwnerID, b.Data, sqliteSiteTime(b.CreatedAt.Time), sqliteSiteTime(b.UpdatedAt.Time)); err != nil {
		return fmt.Errorf("db: create shared address book: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: create shared address book: %w", err)
	}
	return nil
}

// UpdateSharedAddressBook changes the name and note of a book.
// ErrSharedAddressBookNotFound when there is no such book,
// ErrSharedAddressBookNameTaken when another book has the name.
func (s *SQLiteDB) UpdateSharedAddressBook(guid, name, note string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("db: update shared address book: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if taken, err := sqliteSharedAddressBookNameTaken(tx, name, guid); err != nil {
		return fmt.Errorf("db: update shared address book: %w", err)
	} else if taken {
		return ErrSharedAddressBookNameTaken
	}
	res, err := tx.Exec(`UPDATE shared_address_books SET name = ?, note = ?, updated_at = ? WHERE guid = ?`,
		name, note, sqliteSiteTime(time.Now()), guid)
	if err != nil {
		return fmt.Errorf("db: update shared address book: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrSharedAddressBookNotFound
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: update shared address book: %w", err)
	}
	return nil
}

// SetSharedAddressBookSelfJoin turns on or off that devices may add
// themselves to a book.
func (s *SQLiteDB) SetSharedAddressBookSelfJoin(guid string, on bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`UPDATE shared_address_books SET self_join = ?, updated_at = ? WHERE guid = ?`, on, sqliteSiteTime(time.Now()), guid)
	if err != nil {
		return fmt.Errorf("db: set shared address book self join: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrSharedAddressBookNotFound
	}
	return nil
}

// GetSharedAddressBookByName returns the book with the name in any letter
// case, the one in the same case first, or nil when there is none.
func (s *SQLiteDB) GetSharedAddressBookByName(name string) (*SharedAddressBook, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	b, err := scanSQLiteSharedAddressBook(s.db.QueryRow(`SELECT `+sqliteSharedAddressBookColumns+` FROM shared_address_books WHERE `+sqliteuri.FoldCase+`(name) = `+sqliteuri.FoldCase+`(?) ORDER BY name = ? DESC, guid LIMIT 1`, name, name))
	if errors.Is(err, sql.ErrNoRows) {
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
func (s *SQLiteDB) SetSharedAddressBookOwner(guid string, ownerID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("db: set shared address book owner: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.Exec(`UPDATE shared_address_books SET owner_id = ?, updated_at = ? WHERE guid = ?`, ownerID, sqliteSiteTime(time.Now()), guid)
	if err != nil {
		return fmt.Errorf("db: set shared address book owner: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrSharedAddressBookNotFound
	}
	if _, err := tx.Exec(`DELETE FROM shared_address_book_members WHERE guid = ? AND user_id = ?`, guid, ownerID); err != nil {
		return fmt.Errorf("db: set shared address book owner: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: set shared address book owner: %w", err)
	}
	return nil
}

// SaveSharedAddressBookData replaces the data of a book whose revision is
// still rev and counts the revision up. ErrSharedAddressBookChanged when
// another write came first, ErrSharedAddressBookNotFound when the book is
// gone.
func (s *SQLiteDB) SaveSharedAddressBookData(guid, data string, rev int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`UPDATE shared_address_books SET data = ?, rev = rev + 1, updated_at = ? WHERE guid = ? AND rev = ?`,
		data, sqliteSiteTime(time.Now()), guid, rev)
	if err != nil {
		return fmt.Errorf("db: save shared address book: %w", err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM shared_address_books WHERE guid = ?`, guid).Scan(&n); err != nil {
		return fmt.Errorf("db: save shared address book: %w", err)
	}
	if n == 0 {
		return ErrSharedAddressBookNotFound
	}
	return ErrSharedAddressBookChanged
}

// DeleteSharedAddressBook removes a book with its members.
func (s *SQLiteDB) DeleteSharedAddressBook(guid string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("db: delete shared address book: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, stmt := range []string{
		`DELETE FROM shared_address_book_members WHERE guid = ?`,
		`DELETE FROM shared_address_books WHERE guid = ?`,
	} {
		if _, err := tx.Exec(stmt, guid); err != nil {
			return fmt.Errorf("db: delete shared address book: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: delete shared address book: %w", err)
	}
	return nil
}

func (s *SQLiteDB) querySharedAddressBookMembers(where string, arg any) ([]SharedAddressBookMember, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.db.Query(`SELECT guid, user_id, rule FROM shared_address_book_members WHERE `+where+` ORDER BY guid, user_id`, arg)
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
func (s *SQLiteDB) ListSharedAddressBookMembers(guid string) ([]SharedAddressBookMember, error) {
	return s.querySharedAddressBookMembers(`guid = ?`, guid)
}

// ListSharedAddressBookMemberships returns the books an account is a
// member of, with its rule on each.
func (s *SQLiteDB) ListSharedAddressBookMemberships(userID int64) ([]SharedAddressBookMember, error) {
	return s.querySharedAddressBookMembers(`user_id = ?`, userID)
}

// SetSharedAddressBookMembers replaces the members of a book.
func (s *SQLiteDB) SetSharedAddressBookMembers(guid string, members []SharedAddressBookMember) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("db: set shared address book members: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`DELETE FROM shared_address_book_members WHERE guid = ?`, guid); err != nil {
		return fmt.Errorf("db: set shared address book members: %w", err)
	}
	for _, m := range members {
		if _, err := tx.Exec(`INSERT INTO shared_address_book_members (guid, user_id, rule) VALUES (?, ?, ?)
			ON CONFLICT(guid, user_id) DO UPDATE SET rule = excluded.rule`, guid, m.UserID, m.Rule); err != nil {
			return fmt.Errorf("db: set shared address book members: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: set shared address book members: %w", err)
	}
	return nil
}

// DeleteSharedAddressBookMemberships removes an account from every
// shared address book, for an account that is deleted.
func (s *SQLiteDB) DeleteSharedAddressBookMemberships(userID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.db.Exec(`DELETE FROM shared_address_book_members WHERE user_id = ?`, userID); err != nil {
		return fmt.Errorf("db: delete shared address book memberships: %w", err)
	}
	return nil
}
