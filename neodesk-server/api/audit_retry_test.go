package api

import (
	"context"
	"database/sql"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/peer"
)

// auditRetryServer is a server with the device 900100005 and a second
// connection to its SQLite file.
func auditRetryServer(t *testing.T) (*Server, *sql.DB) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	database, err := db.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	if err := database.Migrate(); err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertPeer(&db.Peer{ID: "900100005", UUID: "686f73742d75756964"}); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { raw.Close() })
	return New(config.DefaultConfig(), database, peer.NewMap(), nil, "1.0.0-test"), raw
}

func auditRows(t *testing.T, raw *sql.DB) int {
	t.Helper()
	var n int
	if err := raw.QueryRow(`SELECT COUNT(*) FROM audit_connections WHERE host_id = '900100005'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A retry that arrives while the first post of its report is still being
// written gets a retryable answer, never "stored" for a report that may
// yet fail (#914); once the first one gave up, the retry stores it.
func TestARetryDuringTheFirstWriteIsAskedToComeAgain(t *testing.T) {
	srv, raw := auditRetryServer(t)
	report := `{"action":"new","conn_id":7,"session_id":1,"id":"900100005","uuid":"aG9zdC11dWlk","nonce":"o1"}`
	first, _ := srv.auditNonces.Claim(context.Background(), "conn", "900100005", "o1")
	start := time.Now()
	status, body := asConsole(t, srv, http.MethodPost, "/api/audit/conn", report)
	if status != http.StatusServiceUnavailable {
		t.Fatalf("the retry during the first write: %d %s, want 503", status, body)
	}
	if waited := time.Since(start); waited < 4*time.Second {
		t.Errorf("the retry answered after %v, before the first write could end", waited)
	}
	if n := auditRows(t, raw); n != 0 {
		t.Fatalf("%d rows while the first write is pending", n)
	}
	first.Release()
	if status, body := asConsole(t, srv, http.MethodPost, "/api/audit/conn", report); status != http.StatusOK || body != "{}" {
		t.Fatalf("the retry after the first gave up: %d %s", status, body)
	}
	if status, _ := asConsole(t, srv, http.MethodPost, "/api/audit/conn", report); status != http.StatusOK {
		t.Fatal("a second retry")
	}
	if n := auditRows(t, raw); n != 1 {
		t.Fatalf("%d rows, want 1", n)
	}
}

// A connection report whose session update fails leaves no row behind and
// keeps its nonce free, so the retry stores the record and the session
// change together, once (#914).
func TestAConnectionReportIsStoredWholeOrNotAtAll(t *testing.T) {
	srv, raw := auditRetryServer(t)
	if _, err := raw.Exec(`ALTER TABLE peer_connection_sessions RENAME TO peer_connection_sessions_away`); err != nil {
		t.Fatal(err)
	}
	report := `{"action":"close","conn_id":7,"session_id":12,"id":"900100005","uuid":"aG9zdC11dWlk","nonce":"h1"}`
	if status, body := asConsole(t, srv, http.MethodPost, "/api/audit/conn", report); status != http.StatusInternalServerError {
		t.Fatalf("with the session update failing: %d %s, want 500", status, body)
	}
	if n := auditRows(t, raw); n != 0 {
		t.Fatalf("the failed report left %d rows", n)
	}
	if _, err := raw.Exec(`ALTER TABLE peer_connection_sessions_away RENAME TO peer_connection_sessions`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if status, body := asConsole(t, srv, http.MethodPost, "/api/audit/conn", report); status != http.StatusOK || body != "{}" {
			t.Fatalf("the retry: %d %s", status, body)
		}
	}
	if n := auditRows(t, raw); n != 1 {
		t.Fatalf("%d rows after the retries, want 1", n)
	}
}
