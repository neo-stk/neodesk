package neopbx

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/neopbx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// TestExtensionOfCachesNegativeLookups verifies #948:
// accounts without an extension cache FailNoExtension for missingExtensionFor,
// expire after the TTL, are cleared by forget(), and transient errors are not cached.
func TestExtensionOfCachesNegativeLookups(t *testing.T) {
	db := storetest.Migrated(t)
	ctx := context.Background()
	const accountID int64 = 42
	if _, err := db.Exec(ctx, `INSERT INTO users (id, username, password_hash, role, email) VALUES (?, 'noext', 'x', 'viewer', 'noext@example.test')`, accountID); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var hits int
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		st := status
		mu.Unlock()
		if st != http.StatusOK {
			w.WriteHeader(st)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/users":
			_, _ = w.Write([]byte(`{"success":true,"data":{"items":[{"id":"7","email":"noext@example.test"}],"total":1}}`))
		case "/api/extensions":
			_, _ = w.Write([]byte(`{"success":true,"data":{"items":[],"total":0}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	getHits := func() int {
		mu.Lock()
		defer mu.Unlock()
		return hits
	}
	setStatus := func(st int) {
		mu.Lock()
		defer mu.Unlock()
		status = st
	}

	h := &handlers{
		d:     &kit.Deps{Store: db},
		state: core.NewStateCache(2*time.Second, nil),
		exts:  map[int64]extensionEntry{},
	}
	c := &core.Client{Base: srv.URL, Token: "tok", HTTP: srv.Client()}
	s := core.Settings{Enabled: true, URL: srv.URL, MatchEmail: true}

	// Transient 500 error must NOT be cached.
	setStatus(http.StatusInternalServerError)
	if _, _, err := h.extensionOf(ctx, c, s, accountID); core.CodeOf(err) != core.FailServerFailed {
		t.Fatalf("first error = %v, want server_failed", err)
	}
	if _, _, err := h.extensionOf(ctx, c, s, accountID); core.CodeOf(err) != core.FailServerFailed {
		t.Fatalf("second error = %v, want server_failed", err)
	}
	if got := getHits(); got != 2 {
		t.Fatalf("hits after transient errors = %d, want 2", got)
	}

	// Negative lookup (FailNoExtension) MUST be cached.
	setStatus(http.StatusOK)
	_, _, err := h.extensionOf(ctx, c, s, accountID)
	if core.CodeOf(err) != core.FailNoExtension {
		t.Fatalf("lookup err = %v, want no_extension", err)
	}
	afterFirst := getHits()
	if afterFirst != 4 {
		t.Fatalf("hits after first missing lookup = %d, want 4", afterFirst)
	}
	var ce *core.Error
	_, _, err = h.extensionOf(ctx, c, s, accountID)
	if !errors.As(err, &ce) || ce.Code != core.FailNoExtension {
		t.Fatalf("cached lookup err = %v, want no_extension", err)
	}
	if got := getHits(); got != afterFirst {
		t.Fatalf("cached missing lookup hit NeoPBX again: %d -> %d", afterFirst, got)
	}

	// After missingExtensionFor expires, it asks NeoPBX again.
	h.mu.Lock()
	entry := h.exts[accountID]
	entry.at = time.Now().Add(-missingExtensionFor - time.Second)
	h.exts[accountID] = entry
	h.mu.Unlock()

	if _, _, err := h.extensionOf(ctx, c, s, accountID); core.CodeOf(err) != core.FailNoExtension {
		t.Fatalf("expired lookup err = %v, want no_extension", err)
	}
	if got := getHits(); got <= afterFirst {
		t.Fatalf("expired negative cache did not re-query NeoPBX: %d", got)
	}

	// forget() clears negative entries.
	beforeForget := getHits()
	h.forget()
	if _, _, err := h.extensionOf(ctx, c, s, accountID); core.CodeOf(err) != core.FailNoExtension {
		t.Fatalf("post-forget lookup err = %v, want no_extension", err)
	}
	if got := getHits(); got <= beforeForget {
		t.Fatalf("forget() did not clear negative cache: %d", got)
	}
}
