package db

import (
	"errors"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
)

// SharedAddressBook is an address book that several accounts use: its
// owner and its members, each with a rule (SharedAddressBookRule*). Data
// is the book's entries and tags as JSON, in the shape of an account's own
// address book ({"peers":[...],"tags":[...],"tag_colors":"{...}"}). Rev
// counts the writes of Data; SaveSharedAddressBookData writes only over
// the revision it read.
type SharedAddressBook struct {
	GUID    string `json:"guid"`
	Name    string `json:"name"`
	Note    string `json:"note"`
	OwnerID int64  `json:"owner_id"`
	// SelfJoin lets a device add itself to the book with RustDesk's preset
	// address book options; off unless the owner turns it on.
	SelfJoin  bool       `json:"self_join"`
	Data      string     `json:"-"`
	Rev       int64      `json:"-"`
	CreatedAt httpx.Time `json:"created_at"`
	UpdatedAt httpx.Time `json:"updated_at"`
}

// The rules of a member of a shared address book, as the apps number
// them (RustDesk's ShareRule).
const (
	SharedAddressBookRuleRead        = 1
	SharedAddressBookRuleReadWrite   = 2
	SharedAddressBookRuleFullControl = 3
)

// SharedAddressBookMember gives an account a rule on a shared address
// book.
type SharedAddressBookMember struct {
	GUID   string `json:"guid"`
	UserID int64  `json:"user_id"`
	Rule   int    `json:"rule"`
}

// ErrSharedAddressBookNotFound is a shared address book that does not
// exist.
var ErrSharedAddressBookNotFound = errors.New("shared address book not found")

// ErrSharedAddressBookNameTaken is a name another shared address book has
// already, in any letter case.
var ErrSharedAddressBookNameTaken = errors.New("shared address book name is taken")

// ErrSharedAddressBookChanged is a write of a book's data over a revision
// that another write replaced meanwhile.
var ErrSharedAddressBookChanged = errors.New("shared address book changed meanwhile")

// The tables of shared address books. They have no foreign keys:
// DeleteSharedAddressBook removes the members itself, the same way on
// both databases.
var (
	sqliteSharedAddressBookSchema   = sharedAddressBookSchema("INTEGER", "TEXT", "(datetime('now'))", "INTEGER NOT NULL DEFAULT 0")
	postgresSharedAddressBookSchema = sharedAddressBookSchema("BIGINT", "TIMESTAMPTZ", "NOW()", "BOOLEAN NOT NULL DEFAULT FALSE")
)

// sharedAddressBookSchema is the tables with one database's types of a
// number, a time and a switch, and its time of now.
func sharedAddressBookSchema(number, stamp, now, flag string) []string {
	return []string{
		`CREATE TABLE IF NOT EXISTS shared_address_books (
		guid TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		note TEXT NOT NULL DEFAULT '',
		owner_id ` + number + ` NOT NULL DEFAULT 0,
		data TEXT NOT NULL DEFAULT '{}',
		rev ` + number + ` NOT NULL DEFAULT 0,
		created_at ` + stamp + ` NOT NULL DEFAULT ` + now + `,
		updated_at ` + stamp + ` NOT NULL DEFAULT ` + now + `,
		self_join ` + flag + `
	)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_shared_address_books_name ON shared_address_books(LOWER(name))`,
		`CREATE TABLE IF NOT EXISTS shared_address_book_members (
		guid TEXT NOT NULL,
		user_id ` + number + ` NOT NULL,
		rule INTEGER NOT NULL,
		PRIMARY KEY (guid, user_id)
	)`,
		`CREATE INDEX IF NOT EXISTS idx_shared_address_book_members_user ON shared_address_book_members(user_id)`,
	}
}
