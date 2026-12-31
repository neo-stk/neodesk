package backup

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// openWith opens the PostgreSQL database again with settings of its own.
func (in *install) openWith(t *testing.T, options string) *store.DB {
	t.Helper()
	u, err := url.Parse(in.dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("options", options)
	u.RawQuery = q.Encode()
	pool, err := pgxpool.New(t.Context(), u.String())
	if err != nil {
		t.Fatal(err)
	}
	db := store.OpenPostgres(pool)
	t.Cleanup(func() { _ = db.Close(); pool.Close() })
	return db
}

// waitForLock waits until a connection waits for a lock, for at least the
// given time, and returns its process.
func waitForLock(t *testing.T, db *store.DB, atLeast string) int {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		pids, err := store.ReadStrings(t.Context(), db, `SELECT pid::text FROM pg_stat_activity WHERE datname = current_database()
			AND wait_event_type = 'Lock' AND clock_timestamp() - query_start > '`+atLeast+`'::interval`)
		if err != nil {
			t.Fatal(err)
		}
		if len(pids) > 0 {
			var pid int
			_, _ = fmt.Sscan(pids[0], &pid)
			return pid
		}
	}
	t.Fatal("the backup does not wait for the lock")
	return 0
}

// The time limits of the role don't end a backup. A connection that is
// lost, or a caller that goes away, does, and there is no archive.
func TestBackupWhileATableIsLocked(t *testing.T) {
	needPostgres(t)
	in := newInstall(t, "postgres")
	limited := in.service(t, "x")
	limited.o.Store = in.openWith(t, "-c statement_timeout=300ms -c idle_in_transaction_session_timeout=300ms -c lock_timeout=300ms")

	type made struct {
		archive []byte
		err     error
	}
	// run makes a backup and calls meanwhile once it waits for peers
	run := func(ctx context.Context, atLeast string, meanwhile func(pid int)) made {
		out := make(chan made, 1)
		err := in.db.InTx(t.Context(), func(tx *store.Tx) error {
			if _, err := tx.Exec(t.Context(), `LOCK TABLE peers IN ACCESS EXCLUSIVE MODE`); err != nil {
				return err
			}
			go func() {
				archive, _, err := limited.CreateFullBackup(ctx)
				out <- made{archive, err}
			}()
			meanwhile(waitForLock(t, in.db, atLeast))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return <-out
	}

	if m := run(t.Context(), "1 second", func(int) {}); m.err != nil || !limited.ValidateFullBackup(m.archive).Valid {
		t.Errorf("a table that takes longer than the time limits: %v", m.err)
	}
	if m := run(t.Context(), "0", func(pid int) { mustExec(t, in.db, `SELECT pg_terminate_backend(?)`, pid) }); m.err == nil || m.archive != nil ||
		!strings.Contains(m.err.Error(), "read table peers: ") {
		t.Errorf("the connection is lost: %d bytes, %v", len(m.archive), m.err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	if m := run(ctx, "0", func(int) { cancel() }); !errors.Is(m.err, context.Canceled) || m.archive != nil {
		t.Errorf("the caller went away: %d bytes, %v", len(m.archive), m.err)
	}
}
