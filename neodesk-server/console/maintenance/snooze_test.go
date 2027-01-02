package maintenance

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// A paused rule raises nothing until its time; then it alerts again and
// the sweep writes that it turned itself back on, once, also when the
// console was restarted in between (a new service on the same database).
func TestAPausedRuleResumesAtItsTimeAfterARestart(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		rule := addOfflineRule(t, db)
		now := time.Now().Truncate(time.Second)
		c := &clock{t: now}
		f := &fleet{}
		f.set(offlineSince("PC000001", now.Add(-time.Hour)))
		r := newRig(t, db, c, f)
		if err := SetSnooze(context.Background(), db, &Snooze{RuleID: rule, UntilMS: httpx.MilliTime(now.Add(time.Hour).UnixMilli()), CreatedBy: "ops", CreatedMS: httpx.MilliTime(now.UnixMilli())}); err != nil {
			t.Fatal(err)
		}
		r.sweep(t)
		if got := alertRows(t, db); len(got) != 0 {
			t.Fatalf("a paused rule wrote %+v", got)
		}

		// The console restarts; when it comes back the pause is over
		c.set(now.Add(2 * time.Hour))
		var mu sync.Mutex
		var entries []string
		audit := func(_ context.Context, action, details string) {
			mu.Lock()
			entries = append(entries, action+" "+details)
			mu.Unlock()
		}
		restarted := newRig(t, db, c, f)
		restarted.svc.o.Audit = audit
		restarted.sweep(t)
		if got := alertRows(t, db); len(got) != 1 || got[0].device != "PC000001" {
			t.Fatalf("after the pause: %+v, want one alert", got)
		}
		restarted.svc.Sweep(context.Background())
		restarted.svc.Sweep(context.Background())
		if len(entries) != 1 || !strings.HasPrefix(entries[0], "alert_rule_resumed_automatically Rule #") || !strings.Contains(entries[0], "paused by ops") {
			t.Fatalf("audit %v, want one automatic resume", entries)
		}
		var left int
		_ = db.QueryRow(context.Background(), `SELECT COUNT(*) FROM maintenance_snoozes`).Scan(&left)
		if left != 0 {
			t.Fatalf("%d pauses left", left)
		}
	})
}

// A rule muted for one device raises nothing for it and alerts for the
// others.
func TestARuleMutedForOneDevice(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		rule := addOfflineRule(t, db)
		now := time.Now().Truncate(time.Second)
		c := &clock{t: now}
		f := &fleet{}
		f.set(offlineSince("NOISY001", now.Add(-time.Hour)), offlineSince("OTHER001", now.Add(-time.Hour)))
		r := newRig(t, db, c, f)
		if err := SetSnooze(context.Background(), db, &Snooze{RuleID: rule, DeviceID: "NOISY001", UntilMS: httpx.MilliTime(now.Add(4 * time.Hour).UnixMilli())}); err != nil {
			t.Fatal(err)
		}
		r.sweep(t)
		if got := alertRows(t, db); len(got) != 1 || got[0].device != "OTHER001" {
			t.Fatalf("alerts %+v, want OTHER001 alone", got)
		}
	})
}

// A pause with no end (until 0: the brake of a Wazuh alert rule) holds
// the rule however long it lasts, is listed last with no end and never
// resumes by itself; a person ends it.
func TestAPauseWithoutEndLastsUntilAPersonEndsIt(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		rule := addOfflineRule(t, db)
		now := time.Now().Truncate(time.Second)
		c := &clock{t: now}
		f := &fleet{}
		f.set(offlineSince("PC000001", now.Add(-time.Hour)))
		r := newRig(t, db, c, f)
		if err := SetSnooze(ctx, db, &Snooze{RuleID: rule, UntilMS: 0, CreatedBy: "brake", CreatedMS: httpx.MilliTime(now.UnixMilli())}); err != nil {
			t.Fatal(err)
		}
		var entries []string
		r.svc.o.Audit = func(_ context.Context, action, details string) { entries = append(entries, action) }
		c.set(now.Add(400 * 24 * time.Hour))
		r.sweep(t)
		r.svc.Sweep(ctx)
		if got := alertRows(t, db); len(got) != 0 || len(entries) != 0 {
			t.Fatalf("a rule paused with no end wrote %+v, audit %v", got, entries)
		}
		list, err := ActiveSnoozes(ctx, db, c.t)
		if err != nil || len(list) != 1 || list[0].UntilMS != 0 || list[0].CreatedBy != "brake" {
			t.Fatalf("listed %+v, %v", list, err)
		}
		if ended, err := ClearSnooze(ctx, db, rule, "", c.t); err != nil || !ended {
			t.Fatalf("ended %v, %v", ended, err)
		}
		r.sweep(t)
		if got := alertRows(t, db); len(got) != 1 {
			t.Fatalf("after a person ended the pause: %+v", got)
		}
	})
}
