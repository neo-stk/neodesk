package auditlog

import (
	"context"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// The hourly prune with no entry old enough leaves the console's write
// connection alone, chained or not, so a lock another connection holds on
// the SQLite file doesn't park it (#1123). Old entries still go.
func TestPruneWithNothingOldLeavesTheWriterAlone(t *testing.T) {
	for _, chained := range []bool{true, false} {
		name := map[bool]string{true: "chained", false: "plain"}[chained]
		t.Run(name, func(t *testing.T) {
			db := storetest.Migrated(t)
			ctx := context.Background()
			if chained {
				mustExec(t, db, `CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT DEFAULT '')`)
				if err := Ensure(ctx, db); err != nil {
					t.Fatal(err)
				}
			}
			if isChained(ctx, db) != chained {
				t.Fatalf("chained %v, want %v", !chained, chained)
			}
			write := func(when string) {
				mustExec(t, db, `INSERT INTO audit_log (action, created_at) VALUES ('test_action', datetime('now', ?))`, when)
				if _, err := Seal(ctx, db); err != nil {
					t.Fatal(err)
				}
			}
			write("-1 days")

			release := storetest.HoldFile(t, db)
			storetest.AtOnce(t, "the prune", func() error {
				n, err := Prune(ctx, db, 30)
				if err == nil && n != 0 {
					t.Errorf("deleted %d young entries", n)
				}
				return err
			})
			release()

			mustExec(t, db, `DELETE FROM audit_log`)
			write("-40 days")
			write("-1 days")
			if n, err := Prune(ctx, db, 30); err != nil || n != 1 {
				t.Fatalf("prune with an old entry: %d, %v; want 1", n, err)
			}
		})
	}
}
