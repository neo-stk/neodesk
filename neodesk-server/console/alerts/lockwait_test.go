package alerts

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// An offline device stays over its rule's limit for every sweep, once a
// minute. While its alert is in the cooldown the sweep leaves the
// console's write connection alone, so a lock another connection holds on
// the SQLite file doesn't park it (#1123). A device that newly goes over
// still raises its alert.
func TestSweepInTheCooldownLeavesTheWriterAlone(t *testing.T) {
	db := storetest.Migrated(t)
	ctx := context.Background()
	addRule(t, db, "offline_duration", "gte", 60, nil)
	var mu sync.Mutex
	devices := []*goapi.Object{device("id", "off-2h", "online", false, "last_online", "2026-11-09T10:00:00Z")}
	list := func(context.Context) ([]*goapi.Object, error) { mu.Lock(); defer mu.Unlock(); return devices, nil }
	engine := New(Options{DB: db, Logger: &logLines{}, Devices: list})
	if err := engine.PeriodicCheckAt(ctx, sweepNow); err != nil {
		t.Fatal(err)
	}
	engine.Wait()
	if got := alertsIn(t, db); len(got) != 1 {
		t.Fatalf("alerts of the first sweep %+v, want one", got)
	}

	release := storetest.HoldFile(t, db)
	storetest.AtOnce(t, "a sweep in the cooldown", func() error { return engine.PeriodicCheckAt(ctx, sweepNow) })
	release()
	engine.Wait()

	mu.Lock()
	devices = append(devices, device("id", "off-1h", "online", false, "last_online", "2026-11-09T11:00:00Z"))
	mu.Unlock()
	if err := engine.PeriodicCheckAt(ctx, sweepNow); err != nil {
		t.Fatal(err)
	}
	engine.Wait()
	if got := alertsIn(t, db); len(got) != 2 || got[1].deviceID != "off-1h" {
		t.Fatalf("alerts %+v, want one more for off-1h", got)
	}
}

// A device's report is evaluated as before: its cooldown is checked in the
// cooldown step only, which waits for the writer. A reading just before
// the cooldown ends then counts after it instead of being dropped on an
// earlier read; only the periodic offline sweep looks first.
func TestAReportInTheCooldownWaitsForTheWriter(t *testing.T) {
	db := storetest.Migrated(t)
	ctx := context.Background()
	addRule(t, db, "cpu_usage", "gt", 80, map[string]any{"cooldown_secs": 600})
	engine := New(Options{DB: db, Logger: &logLines{}})
	if err := engine.EvaluateRules(ctx, jsbind.String("dev-1"), "cpu_usage", jsbind.Number(95), EvalOptions{}); err != nil {
		t.Fatal(err)
	}
	if got := alertsIn(t, db); len(got) != 1 {
		t.Fatalf("alerts of the first report %+v, want one", got)
	}

	release := storetest.HoldFile(t, db)
	const held = 1500 * time.Millisecond
	go func() { time.Sleep(held); release() }()
	start := time.Now()
	if err := engine.EvaluateRules(ctx, jsbind.String("dev-1"), "cpu_usage", jsbind.Number(95), EvalOptions{}); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took < held-200*time.Millisecond {
		t.Fatalf("a report in the cooldown was done after %s under a held file; want it to wait for the writer as before", took)
	}
	if got := alertsIn(t, db); len(got) != 1 {
		t.Fatalf("alerts %+v, want still one: the report is in the cooldown", got)
	}
}
