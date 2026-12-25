package security

import (
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// TestABlockOnOneInstanceReachesAnother: a change reports itself, and the
// other instance's Reload picks the entries up from the shared store, and
// drops what was removed.
func TestABlockOnOneInstanceReachesAnother(t *testing.T) {
	store := &memStore{rows: map[[2]string]db.BlocklistEntry{}}
	a, b := NewBlocklist(), NewBlocklist()
	if err := a.UseStore(store); err != nil {
		t.Fatal(err)
	}
	if err := b.UseStore(store); err != nil {
		t.Fatal(err)
	}
	changes := 0
	a.OnChange(func() {
		changes++
		if err := b.Reload(); err != nil {
			t.Fatal(err)
		}
	})

	if err := a.BlockID("123456789", "test"); err != nil {
		t.Fatal(err)
	}
	if err := a.BlockCIDR("10.9.0.0/16", "test"); err != nil {
		t.Fatal(err)
	}
	if !b.IsIDBlocked("123456789") || !b.IsIPBlocked("10.9.1.2") {
		t.Fatal("the other instance does not block what this one blocked")
	}
	a.UnblockID("123456789")
	if b.IsIDBlocked("123456789") {
		t.Fatal("the other instance still blocks what this one unblocked")
	}
	if changes != 3 {
		t.Fatalf("%d changes reported, want 3", changes)
	}
	// Reload itself is no change: no loop between instances
	b.OnChange(func() { t.Fatal("Reload reported a change") })
	if err := b.Reload(); err != nil {
		t.Fatal(err)
	}
}

// slowStore is a store in which something happens right after the entries
// were read.
type slowStore struct {
	*memStore
	read func()
}

func (s *slowStore) ListBlocklistEntries() ([]*db.BlocklistEntry, error) {
	entries, err := s.memStore.ListBlocklistEntries()
	if then := s.read; then != nil {
		s.read = nil
		then()
	}
	return entries, err
}

// TestAnEntryAddedDuringAReloadStays: Reload reads the list, and an entry is
// added or removed here before it puts the read one in place.
func TestAnEntryAddedDuringAReloadStays(t *testing.T) {
	store := &slowStore{memStore: &memStore{rows: map[[2]string]db.BlocklistEntry{}}}
	b := NewBlocklist()
	if err := b.UseStore(store); err != nil {
		t.Fatal(err)
	}
	if err := b.BlockID("111111111", "test"); err != nil {
		t.Fatal(err)
	}
	store.read = func() {
		if err := b.BlockID("123456789", "test"); err != nil {
			t.Error(err)
		}
		b.UnblockID("111111111")
	}
	if err := b.Reload(); err != nil {
		t.Fatal(err)
	}
	if !b.IsIDBlocked("123456789") || b.IsIDBlocked("111111111") {
		t.Errorf("after the reload: %+v, want the changes made meanwhile", b.List())
	}
}
