package mailintake

import (
	"context"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// The hourly prune runs also without a mailbox. With no old mail to
// forget it leaves the console's write connection alone, so a lock
// another connection holds on the SQLite file doesn't park it (#1123). Old
// mails that reached no ticket still go.
func TestPruneWithNothingOldLeavesTheWriterAlone(t *testing.T) {
	db := storetest.Migrated(t)
	ctx := context.Background()
	if err := Ensure(ctx, db); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0)
	s := New(Options{DB: db, Now: func() time.Time { return now }})
	insert := func(id string, at time.Time) {
		t.Helper()
		if _, err := db.Exec(ctx, `INSERT INTO mailintake_messages (id, mailbox_id, direction, message_id, outcome, created_ms)
			VALUES (?, 'mb1', 'in', ?, 'ignored', ?)`, id, "<"+id+"@example.com>", at.UnixMilli()); err != nil {
			t.Fatal(err)
		}
	}
	insert("young", now.Add(-time.Hour))

	release := storetest.HoldFile(t, db)
	storetest.AtOnce(t, "the prune", func() error {
		s.Prune(ctx)
		return nil
	})
	release()

	insert("old", now.Add(-31*24*time.Hour))
	s.Prune(ctx)
	var left []string
	rows, err := db.Query(ctx, `SELECT id FROM mailintake_messages`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		left = append(left, id)
	}
	if len(left) != 1 || left[0] != "young" {
		t.Fatalf("mails left %v, want the young one", left)
	}
}
