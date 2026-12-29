package alerts

import (
	"context"
	"sync"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// later moves everything the engine wrote back by a time, as if it had
// passed since.
func later(t *testing.T, db *store.DB, secs int) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.Exec(ctx, db.Pick(
		`UPDATE alert_history SET triggered_at = strftime('%Y-%m-%dT%H:%M:%fZ', triggered_at, '-' || ? || ' seconds')`,
		`UPDATE alert_history SET triggered_at = triggered_at - INTERVAL '1 second' * ?`), secs); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `UPDATE alert_over SET since_ms = since_ms - ?`, secs*1000); err != nil {
		t.Fatal(err)
	}
}

func of(v float64) *float64 { return &v }

type gateFunc func(Due) Decision

func (f gateFunc) Decide(_ context.Context, due Due) Decision { return f(due) }

// A heartbeat's values are checked against the rule for each, for the
// device the rule watches; what it doesn't have checks nothing.
func TestUsageIsCheckedAgainstItsRules(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		cpu := addRule(t, db, "cpu_usage", "gt", 80, nil)
		memory := addRule(t, db, "memory_usage", "gte", 90, nil)
		disk := addRule(t, db, "disk_usage", "gt", 90, map[string]any{"scope_device_id": "dev-2"})
		idle := addRule(t, db, "idle_duration", "gt", 600, nil)
		addRule(t, db, "disk_usage", "gt", 99, nil)
		engine := New(Options{DB: db, Logger: &logLines{}})
		send := func(device string, u Usage) {
			t.Helper()
			if err := engine.EvaluateUsage(context.Background(), device, u); err != nil {
				t.Fatal(err)
			}
		}
		send("dev-1", Usage{CPU: of(84.26), Memory: of(89.6), FullestDisk: of(95.04)})
		send("dev-2", Usage{CPU: of(12), FullestDisk: of(95.04), IdleSeconds: of(601)})
		want := []raised{
			{cpu, "dev-1", "Rule: cpu_usage = 84.3 (gt 80)"},
			{memory, "dev-1", "Rule: memory_usage = 90 (gte 90)"},
			{disk, "dev-2", "Rule: disk_usage = 95 (gt 90)"},
			{idle, "dev-2", "Rule: idle_duration = 601 (gt 600)"},
		}
		got := alertsIn(t, db)
		if len(got) != len(want) {
			t.Fatalf("alerts %+v, want %+v", got, want)
		}
		for _, w := range want {
			found := false
			for _, g := range got {
				found = found || g == w
			}
			if !found {
				t.Errorf("no alert %+v in %+v", w, got)
			}
		}
	})
}

// A device that stays over a limit raises one alert for the whole time,
// and the next one when it comes back over it after the cooldown.
func TestOneStretchOverALimitRaisesOneAlert(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		id := addRule(t, db, "memory_usage", "gt", 80, nil)
		engine := New(Options{DB: db, Logger: &logLines{}})
		step := func(when string, memory float64, want int) {
			t.Helper()
			if err := engine.EvaluateUsage(context.Background(), "dev-1", Usage{Memory: of(memory)}); err != nil {
				t.Fatal(err)
			}
			if got := len(alertsIn(t, db)); got != want {
				t.Fatalf("%s: %d alerts, want %d", when, got, want)
			}
		}
		step("first reading", 95, 1)
		for i := 0; i < 4; i++ {
			later(t, db, 1000)
			step("still over", 95, 1)
		}
		step("under", 50, 1)
		step("over again after the cooldown", 95, 2)
		later(t, db, 60)
		step("under", 50, 2)
		step("over again within the cooldown", 95, 2)
		later(t, db, 300)
		step("still over, after the cooldown", 95, 3)
		later(t, db, 1000)
		step("still over", 95, 3)
		// a changed condition is a new one
		if _, err := db.Exec(context.Background(), `UPDATE alert_rules SET condition_value = 90 WHERE id = ?`, id); err != nil {
			t.Fatal(err)
		}
		step("over a new limit", 95, 4)
		later(t, db, 1000)
		// and a rule that was off starts anew
		if err := ForgetStretches(context.Background(), db, id); err != nil {
			t.Fatal(err)
		}
		step("after the rule was off", 95, 5)
	})
}

// An alert that was dropped while the rule was muted comes once the mute
// is over, if the device is still over the limit.
func TestAStretchOutlastsAMute(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		addRule(t, db, "memory_usage", "gt", 80, nil)
		muted := true
		engine := New(Options{DB: db, Logger: &logLines{}, Gate: gateFunc(func(Due) Decision { return Decision{Drop: muted} })})
		for i, want := range []int{0, 0, 1, 1} {
			muted = i < 2
			if err := engine.EvaluateUsage(context.Background(), "dev-1", Usage{Memory: of(95)}); err != nil {
				t.Fatal(err)
			}
			if got := len(alertsIn(t, db)); got != want {
				t.Fatalf("reading %d: %d alerts, want %d", i+1, got, want)
			}
			later(t, db, 1000)
		}
	})
}

// Reports that reach several servers on one database at the same time
// raise one alert.
func TestUsageOnSeveralServersRaisesOneAlert(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		addRule(t, db, "cpu_usage", "gt", 80, nil)
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			engine := New(Options{DB: db, Logger: &logLines{}})
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := engine.EvaluateUsage(context.Background(), "dev-1", Usage{CPU: of(95)}); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		if got := alertsIn(t, db); len(got) != 1 {
			t.Fatalf("alerts %+v, want one", got)
		}
	})
}
