package integrations

import (
	"context"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// The hourly prune with nothing old leaves the console's write connection
// alone, so a lock another connection holds on the SQLite file doesn't
// park it (#1123). Old deliveries and their events still go.
func TestPruneWithNothingOldLeavesTheWriterAlone(t *testing.T) {
	db := storetest.Migrated(t)
	ctx := context.Background()
	if err := Ensure(ctx, db); err != nil {
		t.Fatal(err)
	}
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	s := newService(t, db, c, &audit{})
	now := c.now().UnixMilli()
	mustExec(t, db, `INSERT INTO integration_events (id, type, occurred_ms, body, state, created_ms) VALUES ('ev1', 'alert.raised', ?, '{}', 2, ?)`, now, now)
	mustExec(t, db, `INSERT INTO integration_deliveries
		(id, sink, target_id, event_id, event_type, status, attempts, next_ms, created_ms, updated_ms)
		VALUES ('dlv1', 'webhook', 't1', 'ev1', 'alert.raised', 'sent', 1, ?, ?, ?)`, now, now, now)

	release := storetest.HoldFile(t, db)
	storetest.AtOnce(t, "the prune", func() error {
		s.Prune(ctx)
		return nil
	})
	release()

	c.add(31 * 24 * time.Hour)
	s.Prune(ctx)
	var deliveries, evs int
	if err := db.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM integration_deliveries), (SELECT COUNT(*) FROM integration_events)`).Scan(&deliveries, &evs); err != nil {
		t.Fatal(err)
	}
	if deliveries != 0 || evs != 0 {
		t.Fatalf("%d deliveries, %d events left a month later; want none", deliveries, evs)
	}
}
