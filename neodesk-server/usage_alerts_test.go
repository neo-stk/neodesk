package main

import (
	"context"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/console/alerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// Each value of a heartbeat reaches the rule that watches it.
func TestHeartbeatUsageRaisesAlerts(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		for _, rule := range []struct {
			kind, op string
			value    int
		}{{"cpu_usage", "eq", 10}, {"memory_usage", "eq", 20}, {"disk_usage", "eq", 30}, {"idle_duration", "gt", 600}} {
			if _, err := db.Exec(ctx, `INSERT INTO alert_rules (name, enabled, condition_type, condition_op, condition_value, cooldown_secs)
				VALUES (?, `+db.Pick("1", "TRUE")+`, ?, ?, ?, 300)`, rule.kind, rule.kind, rule.op, rule.value); err != nil {
				t.Fatal(err)
			}
		}
		engine := alerts.New(alerts.Options{DB: db})
		v := func(f float64) *float64 { return &f }
		usageToAlerts(engine)(api.UsageReport{DeviceID: "dev-1", CPU: v(10), Memory: v(20), FullestDisk: v(30), IdleSeconds: v(660)})
		engine.Wait()
		var n int
		if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM alert_history WHERE device_id = 'dev-1'`).Scan(&n); err != nil || n != 4 {
			t.Fatalf("%d alerts, %v, want 4", n, err)
		}
	})
}
