package maintenance

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// The quiet hours' summaries are looked at every minute. Without a stale
// claim to free and nothing to send, the console's write connection is
// left alone, so a lock another connection holds on the SQLite file
// doesn't park it (#1123). A stale claim is still freed and its summary
// sent.
func TestQuietSummariesWithNothingToDoLeaveTheWriterAlone(t *testing.T) {
	db := storetest.Migrated(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 2, 7, 5, 0, 0, time.UTC)
	s := New(Options{DB: db, Logger: quiet{}})
	rule := addOfflineRule(t, db)
	// claimed by another instance a minute ago
	claim := fmt.Sprintf("%013d-other", now.Add(-time.Minute).UnixMilli())
	if _, err := db.Exec(ctx, `INSERT INTO maintenance_alert_marks (alert_id, kind, rule_id, device_id, created_ms, summary_claim)
		VALUES (1, 'quiet', ?, 'PC000001', ?, ?)`, rule, now.Add(-time.Hour).UnixMilli(), claim); err != nil {
		t.Fatal(err)
	}

	release := storetest.HoldFile(t, db)
	storetest.AtOnce(t, "the quiet summaries", func() error {
		s.sendSummaries(ctx, now)
		return nil
	})
	release()

	s.sendSummaries(ctx, now.Add(claimStale+time.Minute))
	var got string
	var summarized int64
	if err := db.QueryRow(ctx, `SELECT summary_claim, summarized_ms FROM maintenance_alert_marks WHERE alert_id = 1`).Scan(&got, &summarized); err != nil {
		t.Fatal(err)
	}
	if got == claim || summarized == 0 {
		t.Fatalf("after the claim went stale: claim %q, summarized at %d; want a new claim, summarized", got, summarized)
	}
}

// The sweep looks at every run of the last two days every minute. Runs it
// announced already, started or ended, leave the console's write
// connection alone (#1123). An end that moved is still written.
func TestSweepOfAnnouncedRunsLeavesTheWriterAlone(t *testing.T) {
	db := storetest.Migrated(t)
	ctx := context.Background()
	now := time.Now().Truncate(time.Second)
	c := &clock{t: now}
	var entries []string
	s := New(Options{DB: db, Now: c.now, Logger: quiet{},
		Audit: func(_ context.Context, action, _ string) { entries = append(entries, action) }})
	addWindow(t, db, &Window{ID: "mw_over", Name: "Over", Scope: "D1", Schedule: Once,
		StartMS: httpx.MilliTime(now.Add(-3 * time.Hour).UnixMilli()), EndMS: httpx.MilliTime(now.Add(-2 * time.Hour).UnixMilli()), CreatedMS: 1})
	addWindow(t, db, &Window{ID: "mw_now", Name: "Now", Scope: "D1", Schedule: Once,
		StartMS: httpx.MilliTime(now.Add(-time.Minute).UnixMilli()), EndMS: httpx.MilliTime(now.Add(time.Hour).UnixMilli()), CreatedMS: 1})
	s.Sweep(ctx)
	if len(entries) != 2 {
		t.Fatalf("audit entries of the first sweep %v, want a start and an end", entries)
	}

	release := storetest.HoldFile(t, db)
	storetest.AtOnce(t, "the sweep of announced runs", func() error {
		s.Sweep(ctx)
		return nil
	})
	release()

	later := now.Add(2 * time.Hour).UnixMilli()
	if _, err := db.Exec(ctx, `UPDATE maintenance_windows SET end_ms = ? WHERE id = 'mw_now'`, later); err != nil {
		t.Fatal(err)
	}
	s.Invalidate()
	s.Sweep(ctx)
	var end int64
	if err := db.QueryRow(ctx, `SELECT end_ms FROM maintenance_occurrences WHERE window_id = 'mw_now'`).Scan(&end); err != nil {
		t.Fatal(err)
	}
	if end != later {
		t.Fatalf("the moved end: %d recorded, want %d", end, later)
	}
	if len(entries) != 2 {
		t.Fatalf("audit entries %v, want no more than the first sweep's", entries)
	}
}
