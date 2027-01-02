package securityalerts

import (
	"context"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// The digests are looked at every minute for every kind. While items
// wait but no digest is due, the console's write connection is left
// alone, so a lock another connection holds on the SQLite file doesn't
// park it (#1123). The digest still goes once it is due.
func TestFlushBeforeTheDigestIsDueLeavesTheWriterAlone(t *testing.T) {
	db := storetest.Migrated(t)
	prepare(t, db)
	ctx := context.Background()
	c := &clock{t: start}
	s := newService(db, c, &fakeMail{ready: true}, &logLines{}, nil)
	if err := s.Note(ctx, KindFailedSignIn, Item{Key: "ann", Label: "ann", Detail: "5 failed sign-ins"}); err != nil {
		t.Fatal(err)
	}

	release := storetest.HoldFile(t, db)
	storetest.AtOnce(t, "the digests before they are due", func() error {
		for _, kind := range Kinds {
			if d, err := s.flush(ctx, kind, start.Add(time.Minute)); err != nil || d != nil {
				return err
			}
		}
		return nil
	})
	release()

	d, err := s.flush(ctx, KindFailedSignIn, start.Add(FirstDelay))
	if err != nil || d == nil || len(d.items) != 1 {
		t.Fatalf("flush once the digest is due: %+v, %v; want the item", d, err)
	}
}

// A whole sweep with nothing new, nothing due and nothing old, its hourly
// clean-up included, leaves the write connection alone (#1123). Items
// sent more than 30 days ago still go at the next hourly clean-up.
func TestIdleSweepLeavesTheWriterAlone(t *testing.T) {
	db := storetest.Migrated(t)
	prepare(t, db)
	ctx := context.Background()
	c := &clock{t: start}
	s := newService(db, c, &fakeMail{ready: true}, &logLines{}, nil)

	release := storetest.HoldFile(t, db)
	storetest.AtOnce(t, "an idle sweep", func() error {
		s.Sweep(ctx)
		return nil
	})
	release()

	if _, err := db.Exec(ctx, `INSERT INTO security_alert_items (kind, item_key, label, detail, created_ms, sent_ms) VALUES (?, 'old', 'old', '', ?, ?)`,
		KindFailedSignIn, start.Add(-40*24*time.Hour).UnixMilli(), start.Add(-40*24*time.Hour).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	c.set(start.Add(time.Hour))
	s.Sweep(ctx)
	var left int
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM security_alert_items`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Fatalf("%d items left after the hourly clean-up, want the old one gone", left)
	}
}
