package api

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/internal/sqliteuri"
	"github.com/neo-stk/neodesk/neodesk-server/peer"
	"github.com/neo-stk/neodesk/neodesk-server/security"
)

// fileServer is an API server on a SQLite file the test knows, for tests
// that lock the file from another connection.
func fileServer(t *testing.T) (*Server, db.Database, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "api.db")
	database, err := db.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	if err := database.Migrate(); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.APIPort = freePort(t)
	srv := New(cfg, database, peer.NewMap(), nil, "1.0.0-test")
	srv.SetBlocklist(security.NewBlocklist())
	return srv, database, path
}

// holdFile takes the write lock of the SQLite file from a second
// connection, as the console's commit does while it waits on a slow disk.
// The lock stays until release is called or the test ends.
func holdFile(t *testing.T, path string) (release func()) {
	t.Helper()
	ctx := context.Background()
	other, err := sql.Open("sqlite", sqliteuri.File(path, "_pragma=busy_timeout(5000)"))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := other.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	held := true
	release = func() {
		if held {
			held = false
			_, _ = conn.ExecContext(ctx, `ROLLBACK`)
			_ = conn.Close()
			_ = other.Close()
		}
	}
	t.Cleanup(release)
	return release
}

// atOnce fails the test when step takes longer than a job with nothing to
// change may: well under the five seconds a write waits for the lock.
func atOnce(t *testing.T, what string, step func()) {
	t.Helper()
	start := time.Now()
	step()
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("%s under a held lock took %s; want it at once", what, took.Round(time.Millisecond))
	}
}

// The fleet scheduler's round every 30 seconds, on a server with nothing
// scheduled and no address to forget, doesn't wait for the file's write
// lock: on SQLite every API request waits behind it on the server's one
// connection (#1123). An address a device left more than a day ago is
// still forgotten.
func TestFleetTickWithNothingToDoDoesNotWaitForTheFile(t *testing.T) {
	srv, database, path := fileServer(t)
	if err := database.UpsertPeer(&db.Peer{ID: "DEVMOVE1", UUID: "dXVpZA"}); err != nil {
		t.Fatal(err)
	}
	for _, ip := range []string{"198.51.100.60", "198.51.100.61"} {
		if err := database.UpdatePeerStatus("DEVMOVE1", "ONLINE", ip, "signal"); err != nil {
			t.Fatal(err)
		}
	}
	srv.fleetTick(time.Now())
	if devices, _, err := database.Response().RecentAddressUse("198.51.100.60", time.Time{}); err != nil || devices != 1 {
		t.Fatalf("the address the device left: %d devices, %v; want 1", devices, err)
	}

	release := holdFile(t, path)
	atOnce(t, "the fleet round", func() { srv.fleetTick(time.Now()) })
	release()

	srv.fleetTick(time.Now().Add(25 * time.Hour))
	if devices, _, err := database.Response().RecentAddressUse("198.51.100.60", time.Time{}); err != nil || devices != 0 {
		t.Fatalf("the address a day after the device left: %d devices, %v; want it forgotten", devices, err)
	}
}
