package guestaccess

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "guest.db")
	database, err := db.OpenSQLite(path)
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	if err := database.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	return &Store{DB: database}
}

func TestCreateValidateRevoke(t *testing.T) {
	store := newStore(t)
	token, grant, err := store.Create([]string{"DEV111", "DEV222"}, "alice", 0, 30, true, "vendor", 0, "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if len(token) != 48 || grant == nil || len(grant.ID) != 16 {
		t.Fatalf("a token of %d characters with the grant %+v, want 24 random bytes and an id of 8", len(token), grant)
	}
	if len(grant.PeerIDs) != 2 {
		t.Fatalf("peer ids: %v", grant.PeerIDs)
	}

	g, err := store.Validate(token, "DEV111")
	if err != nil {
		t.Fatalf("Validate DEV111: %v", err)
	}
	if !g.ViewOnly {
		t.Fatal("expected view_only")
	}

	if _, err := store.Validate(token, "OTHER"); err == nil {
		t.Fatal("expected reject for peer outside allowlist")
	}

	ok, err := store.RevokeByID(grant.ID, "alice", false)
	if err != nil || !ok {
		t.Fatalf("Revoke: ok=%v err=%v", ok, err)
	}
	if _, err := store.Validate(token, "DEV111"); err == nil {
		t.Fatal("expected reject after revoke")
	}
}

// TestLabelHasALimit: a label longer than the console's form takes is
// refused and no link is made; one at the limit, counted in characters,
// is kept.
func TestLabelHasALimit(t *testing.T) {
	store := newStore(t)
	if _, _, err := store.Create([]string{"PEER01"}, "alice", 0, 30, false, strings.Repeat("é", MaxLabelLength+1), 0, ""); err == nil {
		t.Error("a label over the limit was taken")
	}
	_, grant, err := store.Create([]string{"PEER01"}, "alice", 0, 30, false, strings.Repeat("é", MaxLabelLength), 0, "")
	if err != nil || grant.Label != strings.Repeat("é", MaxLabelLength) {
		t.Errorf("a label at the limit: %v %+v", err, grant)
	}
	if list, err := store.ListActive("", true); err != nil || len(list) != 1 {
		t.Errorf("links after the refused one: %d, %v; want 1", len(list), err)
	}
}

func TestExpiry(t *testing.T) {
	store := newStore(t)
	token, grant, err := store.Create([]string{"PEER01"}, "bob", 0, 1, false, "", 0, "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	grant.ExpiresAt = httpx.TimeOf(time.Now().UTC().Add(-time.Minute))
	b, err := json.Marshal(grant)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DB.SetConfig(configPrefix+hashToken(token), string(b)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Validate(token, "PEER01"); err == nil {
		t.Fatal("expected expired")
	}
}

func TestConsumeEnforcesPeerAndMaxUsesAtomically(t *testing.T) {
	store := newStore(t)
	token, grant, err := store.Create([]string{"PEER01"}, "alice", 0, 30, false, "", 2, "")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	const attempts = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	successes := 0
	for i := 0; i < attempts; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := store.Consume(token, "PEER01"); err == nil {
				mu.Lock()
				successes++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if successes != grant.MaxUses {
		t.Fatalf("successful consumes = %d, want %d", successes, grant.MaxUses)
	}
	if _, err := store.Consume(token, "OTHER"); err == nil {
		t.Fatal("expected peer outside grant to be rejected")
	}
}
