package alerts

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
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

// A rule on idle time runs with "greater than" and ten minutes or more only:
// nobody can tell from the alerts when somebody comes and goes. When a
// device stops sharing, its stretch ends, and idle again after that raises
// the next alert. The stretches of other rules stay.
func TestIdleRulesTellNoWorkingHours(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		rule := addRule(t, db, "idle_duration", "gt", 600, nil)
		cpu := addRule(t, db, "cpu_usage", "gt", 80, nil)
		for op, value := range map[string]float64{"lt": 1200, "lte": 1200, "gte": 600, "eq": 1200, "neq": 0, "gt": 599} {
			addRule(t, db, "idle_duration", op, value, nil)
		}
		engine := New(Options{DB: db, Logger: &logLines{}})
		send := func(u Usage) (rules []int64) {
			t.Helper()
			if err := engine.EvaluateUsage(context.Background(), "dev-1", u); err != nil {
				t.Fatal(err)
			}
			rows, err := db.Query(context.Background(), `SELECT rule_id FROM alert_over ORDER BY rule_id`)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			for rows.Next() {
				var id int64
				if err := rows.Scan(&id); err != nil {
					t.Fatal(err)
				}
				rules = append(rules, id)
			}
			return rules
		}
		if held := send(Usage{CPU: of(90), IdleSeconds: of(1200)}); !slices.Equal(held, []int64{rule, cpu}) {
			t.Errorf("idle for 20 minutes holds for the rules %v, want %d and %d", held, rule, cpu)
		}
		if held := send(Usage{IdleEnded: true}); !slices.Equal(held, []int64{cpu}) {
			t.Errorf("after the device stopped sharing rules %v hold, want %d", held, cpu)
		}
		if got := alertsIn(t, db); len(got) != 2 {
			t.Errorf("alerts %+v, want one for idle time and one for the CPU", got)
		}
		// The other way to the rules, which a route can take, has the limit too
		if err := engine.EvaluateRules(context.Background(), jsbind.String("dev-2"), RuleTypeIdle, jsbind.Number(599.5), EvalOptions{}); err != nil {
			t.Fatal(err)
		}
		if got := alertsIn(t, db); len(got) != 2 {
			t.Errorf("alerts %+v, a rule that is refused ran", got)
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

// The value of all disks together stands in for the fullest disk only
// where it can't be wrong, "greater than" and "greater or equal", and the
// alert says what was measured. Beside the exact value it doesn't count.
func TestAllDisksStandInForTheFullestOne(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		gt := addRule(t, db, "disk_usage", "gt", 80, nil)
		gte := addRule(t, db, "disk_usage", "gte", 87, nil)
		for _, op := range []string{"lt", "lte", "neq"} {
			addRule(t, db, "disk_usage", op, 88, nil)
		}
		addRule(t, db, "disk_usage", "eq", 87, nil)
		engine := New(Options{DB: db, Logger: &logLines{}})
		send := func(device string, u Usage) {
			t.Helper()
			if err := engine.EvaluateUsage(context.Background(), device, u); err != nil {
				t.Fatal(err)
			}
		}
		send("exact", Usage{FullestDisk: of(88), AllDisks: of(99)})
		exact := alertsIn(t, db)
		send("dev-1", Usage{AllDisks: of(87)})
		got := alertsIn(t, db)[len(exact):]
		if len(got) != 2 || got[0].ruleID+got[1].ruleID != gt+gte {
			t.Fatalf("alerts %+v, want one of rule %d and one of rule %d", got, gt, gte)
		}
		if want := "Rule: disk_usage = 87 (gt 80), all disks together"; got[0].message != want && got[1].message != want {
			t.Errorf("alerts %+v, want one with %q", got, want)
		}
		for _, a := range exact {
			if !strings.Contains(a.message, "disk_usage = 88 ") || strings.Contains(a.message, "together") {
				t.Errorf("alert %q, want the exact value", a.message)
			}
		}
		var readings int
		if err := db.QueryRow(context.Background(), `SELECT COUNT(*) FROM alert_history WHERE device_id = 'dev-1' AND reading LIKE '%disk_usage_all%'`).Scan(&readings); err != nil || readings != 2 {
			t.Errorf("%d readings name all disks (%v), want 2", readings, err)
		}
	})
}
