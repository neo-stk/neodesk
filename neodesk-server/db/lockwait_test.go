package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/internal/sqliteuri"
)

// The hourly clean-ups of availability events, connection sessions and
// server events with nothing old don't wait for the SQLite file another
// connection holds; on the server's one connection every API request
// would wait behind them (#1123). Old rows still go.
func TestHourlyCleanupsWithNothingOldDoNotWaitForTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "api.db")
	s, err := OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.Migrate(); err != nil {
		t.Fatal(err)
	}
	cleanups := map[string]func() (int64, error){
		"availability events": func() (int64, error) { return s.CleanupOldAvailabilityEvents(24 * time.Hour) },
		"connection sessions": func() (int64, error) { return s.CleanupOldPeerConnectionSessions(24 * time.Hour) },
		"server events":       func() (int64, error) { return s.PruneServerEvents(time.Now().Add(-24 * time.Hour)) },
	}

	ctx := context.Background()
	other, err := sql.Open("sqlite", sqliteuri.File(path, "_pragma=busy_timeout(5000)"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	hold, err := other.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hold.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	for name, cleanup := range cleanups {
		start := time.Now()
		n, err := cleanup()
		if took := time.Since(start); err != nil || n != 0 || took > 2*time.Second {
			t.Errorf("%s under a held lock: %d, %v after %s; want nothing at once", name, n, err, took.Round(time.Millisecond))
		}
	}
	if _, err := hold.ExecContext(ctx, `ROLLBACK`); err != nil {
		t.Fatal(err)
	}
	_ = hold.Close()

	old := time.Now().UTC().Add(-48 * time.Hour).Format("2006-01-02 15:04:05")
	for _, q := range []string{
		`INSERT INTO peer_availability_events (peer_id, to_status, created_at) VALUES ('P1', 'ONLINE', '` + old + `')`,
		`INSERT INTO peer_connection_sessions (host_id, started_at, ended_at, reported) VALUES ('H1', '` + old + `', '` + old + `', 2)`,
		`INSERT INTO server_events (created_at, action) VALUES ('` + old + `.000000', 'test')`,
	} {
		if _, err := s.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for name, cleanup := range cleanups {
		if n, err := cleanup(); err != nil || n != 1 {
			t.Errorf("%s with an old row: %d, %v; want it gone", name, n, err)
		}
	}
}
