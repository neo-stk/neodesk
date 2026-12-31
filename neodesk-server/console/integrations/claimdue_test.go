package integrations

import (
	"context"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// With nothing due, a step leaves the console's write connection alone: a
// lock another connection holds on the SQLite file (the API server's
// commit on a slow disk) doesn't park it for five seconds, which held every
// other write of the console and ended in "database is locked" (#1123).
func TestNothingDueLeavesTheWriteConnectionAlone(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db := storetest.SQLite(t)
	if err := Ensure(ctx, db); err != nil {
		t.Fatal(err)
	}
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	s := newService(t, db, c, &audit{})
	now := c.now().UnixMilli()
	if _, err := db.Exec(ctx, `INSERT INTO integration_deliveries
		(id, sink, target_id, event_id, event_type, status, attempts, next_ms, created_ms, updated_ms)
		VALUES ('dlv_later', 'webhook', 't1', 'e1', 'device.online', 'pending', 0, ?, ?, ?)`,
		now+time.Hour.Milliseconds(), now, now); err != nil {
		t.Fatal(err)
	}

	release := storetest.HoldFile(t, db)
	start := time.Now()
	due, err := s.claimDue(ctx, 20)
	if took := time.Since(start); err != nil || len(due) != 0 || took > 2*time.Second {
		t.Fatalf("claimDue with nothing due under a held lock: %d deliveries, %v, after %s; want none at once", len(due), err, took)
	}

	release()
	c.add(2 * time.Hour)
	due, err = s.claimDue(ctx, 20)
	if err != nil || len(due) != 1 || due[0].ID != "dlv_later" {
		t.Fatalf("claimDue once the delivery is due: %v, %v; want dlv_later", due, err)
	}
}
