package housekeeping_test

import (
	"context"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/auditlog"
	"github.com/neo-stk/neodesk/neodesk-server/console/housekeeping"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// The hourly clean-up with nothing old to delete, in any of its tables or
// in the chained audit log, leaves the console's write connection alone,
// so a lock another connection holds on the SQLite file doesn't park it
// (#1123). Old rows still go at the next run.
func TestIntegrationWithNothingOldLeavesTheWriterAlone(t *testing.T) {
	db := storetest.Migrated(t)
	ctx := context.Background()
	if err := auditlog.Ensure(ctx, db); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO alert_rules (id, name, condition_type) VALUES (7, 'offline', 'offline')`,
		`INSERT INTO alert_history (rule_id, message, triggered_at, created_at) VALUES (7, 'young', '2026-01-01 00:00:00', datetime('now', '-1 days'))`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	release := storetest.HoldFile(t, db)
	storetest.AtOnce(t, "the hourly clean-up", func() error { return housekeeping.Integration(ctx, db) })
	release()

	for _, q := range []string{
		`INSERT INTO audit_log (action, created_at) VALUES ('old', datetime('now', '-400 days'))`,
		`INSERT INTO audit_log (action, created_at) VALUES ('young', datetime('now', '-1 days'))`,
		`INSERT INTO alert_history (rule_id, message, triggered_at, created_at) VALUES (7, 'old', '2026-01-01 00:00:00', datetime('now', '-400 days'))`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := auditlog.Seal(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := housekeeping.Integration(ctx, db); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rows(t, db, `SELECT action FROM audit_log UNION ALL SELECT message FROM alert_history`), ","); got != "young,young" {
		t.Fatalf("rows after the clean-up: %s; want the old ones gone", got)
	}
}
