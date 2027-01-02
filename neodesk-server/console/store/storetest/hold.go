package storetest

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/internal/sqliteuri"
)

// HoldFile takes the write lock of a SQLite test database from a second
// connection, as the API server's commit does while it waits on a slow
// disk. The lock stays until release is called or the test ends. On
// PostgreSQL the test is skipped.
func HoldFile(t *testing.T, sdb *store.DB) (release func()) {
	t.Helper()
	if sdb.IsPostgres() {
		t.Skip("the file lock is SQLite's")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	other, err := sql.Open("sqlite", sqliteuri.File(DSN(t, sdb), "_pragma=busy_timeout(5000)"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := other.Conn(ctx)
	if err != nil {
		_ = other.Close()
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		_ = conn.Close()
		_ = other.Close()
		t.Fatalf("hold the sqlite file: %v", err)
	}
	held := true
	release = func() {
		if !held {
			return
		}
		held = false
		if _, err := conn.ExecContext(context.Background(), `ROLLBACK`); err != nil {
			t.Errorf("release the sqlite file: %v", err)
		}
		_ = conn.Close()
		_ = other.Close()
	}
	t.Cleanup(release)
	return release
}

// AtOnce runs a periodic job's step while the file is held (HoldFile) and
// fails the test when it errs or takes longer than a job with nothing to
// change may: well under the five seconds a write waits for the lock.
func AtOnce(t *testing.T, what string, step func() error) {
	t.Helper()
	start := time.Now()
	err := step()
	if took := time.Since(start); err != nil || took > 2*time.Second {
		t.Fatalf("%s under a held lock: %v after %s; want no error at once", what, err, took.Round(time.Millisecond))
	}
}
