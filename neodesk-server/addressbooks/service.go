package addressbooks

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// The rules of a member, as the apps number them.
const (
	RuleNone        = 0
	RuleRead        = db.SharedAddressBookRuleRead
	RuleReadWrite   = db.SharedAddressBookRuleReadWrite
	RuleFullControl = db.SharedAddressBookRuleFullControl
)

// MaxNameLen and MaxNoteLen are the longest name and note of a shared
// book in characters.
const (
	MaxNameLen = 100
	MaxNoteLen = 500
)

var (
	// ErrNotFound is a shared book that does not exist or that the
	// account may not see.
	ErrNotFound = db.ErrSharedAddressBookNotFound
	// ErrNameTaken is a name another shared book has.
	ErrNameTaken = db.ErrSharedAddressBookNameTaken
	// ErrInvalidName is a name that is empty, too long, has control
	// characters or is one the apps use for their own books.
	ErrInvalidName = errors.New("invalid address book name")
	// ErrInvalidNote is a note that is too long.
	ErrInvalidNote = errors.New("invalid address book note")
	// ErrInvalidRule is a member rule other than read, read/write and
	// full control.
	ErrInvalidRule = errors.New("invalid address book rule")
	// ErrBusy is a book that other writes kept changing while this one
	// tried to land.
	ErrBusy = errors.New("the address book is busy, try again")
)

// reservedNames are the names the apps give the account's own book; the
// apps tell books apart by name, so no shared book may have them.
var reservedNames = []string{"My address book", "Legacy address book"}

// CheckName trims a shared book's name and checks it.
func CheckName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > MaxNameLen {
		return "", ErrInvalidName
	}
	for _, r := range name {
		if unicode.IsControl(r) {
			return "", ErrInvalidName
		}
	}
	for _, reserved := range reservedNames {
		if strings.EqualFold(name, reserved) {
			return "", ErrInvalidName
		}
	}
	return name, nil
}

// CheckNote trims a shared book's note and checks it.
func CheckNote(note string) (string, error) {
	note = strings.TrimSpace(note)
	if utf8.RuneCountInString(note) > MaxNoteLen {
		return "", ErrInvalidNote
	}
	return note, nil
}

// ValidRule reports a rule a member may have.
func ValidRule(rule int) bool {
	return rule == RuleRead || rule == RuleReadWrite || rule == RuleFullControl
}

var personalLocks sync.Map // username -> *sync.Mutex

// LockPersonal holds an account's own book until unlock: it is stored whole
// and has no revision, so a change locks it from its read to its write. The
// server's API and the console's client port share these locks.
func LockPersonal(username string) (unlock func()) {
	m, _ := personalLocks.LoadOrStore(username, &sync.Mutex{})
	lock := m.(*sync.Mutex)
	lock.Lock()
	return lock.Unlock
}

// PersonalGUID is the GUID the apps get for an account's own book. It is
// derived from the account name, so it stays the same without being
// stored, and no shared book has it (those are random UUIDs).
func PersonalGUID(username string) string {
	sum := sha256.Sum256([]byte("neodesk-personal-address-book\x00" + username))
	b := sum[:16]
	b[6] = (b[6] & 0x0f) | 0x80 // version 8: made by this server
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// Service reads and changes shared books.
type Service struct {
	db    db.Database
	vault Vault
}

// New returns the service on the server's database; nil for none.
func New(database db.Database) *Service {
	if database == nil {
		return nil
	}
	return &Service{db: database}
}

// DB is the server's database.
func (s *Service) DB() db.Database { return s.db }

// Shared is a shared book with an account's rule on it.
type Shared struct {
	db.SharedAddressBook
	Rule int
}

// ManagesAll reports a role that sees and manages every shared book: the
// server-level roles.
func ManagesAll(role string) bool { return auth.IsServerLevel(role) }

// RuleOf is an account's rule on a book: full control for the owner, the
// member's rule for a member, none otherwise. Accounts of the server-level
// roles manage every book in the console, but in the apps they use the
// books they own or are members of, like everybody.
func (s *Service) RuleOf(book *db.SharedAddressBook, userID int64) (int, error) {
	if book == nil || userID <= 0 {
		return RuleNone, nil
	}
	if book.OwnerID == userID {
		return RuleFullControl, nil
	}
	members, err := s.db.ListSharedAddressBookMembers(book.GUID)
	if err != nil {
		return RuleNone, err
	}
	for _, m := range members {
		if m.UserID == userID && ValidRule(m.Rule) {
			return m.Rule, nil
		}
	}
	return RuleNone, nil
}

// BooksOf lists the shared books an account owns or is a member of, by
// name, with its rule on each.
func (s *Service) BooksOf(userID int64) ([]Shared, error) {
	if userID <= 0 {
		return []Shared{}, nil
	}
	books, err := s.db.ListSharedAddressBooks()
	if err != nil {
		return nil, err
	}
	memberships, err := s.db.ListSharedAddressBookMemberships(userID)
	if err != nil {
		return nil, err
	}
	rules := map[string]int{}
	for _, m := range memberships {
		if ValidRule(m.Rule) {
			rules[m.GUID] = m.Rule
		}
	}
	out := []Shared{}
	for _, b := range books {
		rule := rules[b.GUID]
		if b.OwnerID == userID {
			rule = RuleFullControl
		}
		if rule != RuleNone {
			out = append(out, Shared{SharedAddressBook: b, Rule: rule})
		}
	}
	return out, nil
}

// Book reads a shared book with an account's rule on it; ErrNotFound when
// there is none or the account has no rule on it.
func (s *Service) Book(guid string, userID int64) (*Shared, error) {
	book, err := s.db.GetSharedAddressBook(guid)
	if err != nil {
		return nil, err
	}
	if book == nil {
		return nil, ErrNotFound
	}
	rule, err := s.RuleOf(book, userID)
	if err != nil {
		return nil, err
	}
	if rule == RuleNone {
		return nil, ErrNotFound
	}
	return &Shared{SharedAddressBook: *book, Rule: rule}, nil
}

// writeAttempts is how often Change reads and writes a book that other
// writes change meanwhile.
const writeAttempts = 5

// Change reads a shared book's data, lets change edit it and writes it
// back over the revision it read, again from the start when another
// write came first.
func (s *Service) Change(guid string, change func(*Doc) error) error {
	for range writeAttempts {
		book, err := s.db.GetSharedAddressBook(guid)
		if err != nil {
			return err
		}
		if book == nil {
			return ErrNotFound
		}
		doc := Parse(book.Data)
		if err := change(doc); err != nil {
			return err
		}
		data, err := doc.String()
		if err != nil {
			return err
		}
		err = s.db.SaveSharedAddressBookData(guid, data, book.Rev)
		if !errors.Is(err, db.ErrSharedAddressBookChanged) {
			return err
		}
	}
	return ErrBusy
}
