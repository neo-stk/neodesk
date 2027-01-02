package addressbooks

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/crypto/devicevault"
	"github.com/neo-stk/neodesk/neodesk-server/db"
)

func presetWorld(t *testing.T) (*Service, db.Database) {
	t.Helper()
	data, err := db.OpenSQLite(filepath.Join(t.TempDir(), "server.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { data.Close() })
	if err := data.Migrate(); err != nil {
		t.Fatal(err)
	}
	vault, err := devicevault.Load(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return New(data).WithVault(vault), data
}

// A device joins the book its preset names only while the book lets
// devices add themselves; its entry gets the preset's tag, alias, note
// and sealed password, and sending the same preset again writes nothing
// (#487).
func TestJoinPresetNeedsTheBooksSetting(t *testing.T) {
	svc, data := presetWorld(t)
	book := &db.SharedAddressBook{Name: "Branch PCs", OwnerID: 1}
	if err := data.CreateSharedAddressBook(book); err != nil {
		t.Fatal(err)
	}
	preset := Preset{Book: "branch pcs", Tag: "Branch", Alias: "Till 1", Password: "pw-1", Note: "front"}

	if _, _, err := svc.JoinPreset("123456789", preset); !errors.Is(err, ErrSelfJoinOff) {
		t.Fatalf("join while the setting is off: %v, want ErrSelfJoinOff", err)
	}
	if _, _, err := svc.JoinPreset("123456789", Preset{Book: "No such book"}); !errors.Is(err, ErrSelfJoinOff) {
		t.Errorf("join of a missing book: %v", err)
	}
	if b, _ := data.GetSharedAddressBook(book.GUID); len(Parse(b.Data).Peers()) != 0 {
		t.Fatalf("the book took a device while the setting is off: %s", b.Data)
	}

	if err := data.SetSharedAddressBookSelfJoin(book.GUID, true); err != nil {
		t.Fatal(err)
	}
	name, changed, err := svc.JoinPreset("123456789", preset)
	if err != nil || !changed || name != "Branch PCs" {
		t.Fatalf("join: %q %v %v", name, changed, err)
	}
	b, _ := data.GetSharedAddressBook(book.GUID)
	if strings.Contains(b.Data, "pw-1") {
		t.Errorf("the password is stored in the clear: %s", b.Data)
	}
	shared := &Shared{SharedAddressBook: *b}
	entries := svc.EntriesFor(shared, true, nil)
	if len(entries) != 1 || entries[0]["alias"] != "Till 1" || entries[0]["note"] != "front" || entries[0]["password"] != "pw-1" {
		t.Fatalf("entry %+v", entries)
	}
	if tags, _ := entries[0]["tags"].([]any); len(tags) != 1 || tags[0] != "Branch" {
		t.Errorf("tags of the entry %+v", entries[0]["tags"])
	}
	if tags := Parse(b.Data).Tags(); len(tags) != 1 || tags[0].Name != "Branch" || tags[0].Color == 0 {
		t.Errorf("tags of the book %+v", tags)
	}
	if _, changed, err := svc.JoinPreset("123456789", preset); err != nil || changed {
		t.Errorf("the same preset again: changed %v %v, want no write", changed, err)
	}
	if after, _ := data.GetSharedAddressBook(book.GUID); after.Rev != b.Rev {
		t.Errorf("revision %d after the same preset, want %d", after.Rev, b.Rev)
	}
	preset.Alias = "Till 2"
	if _, changed, err := svc.JoinPreset("123456789", preset); err != nil || !changed {
		t.Errorf("a new alias: changed %v %v", changed, err)
	}
	if e := svc.EntriesFor(&Shared{SharedAddressBook: *mustBook(t, data, book.GUID)}, true, nil); len(e) != 1 || e[0]["alias"] != "Till 2" || e[0]["password"] != "pw-1" {
		t.Errorf("entry after the new alias %+v", e)
	}
}

func mustBook(t *testing.T, data db.Database, guid string) *db.SharedAddressBook {
	t.Helper()
	b, err := data.GetSharedAddressBook(guid)
	if err != nil || b == nil {
		t.Fatal(err)
	}
	return b
}
