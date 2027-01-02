package devices_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// TestDeviceUsageHistoryHasNetworkRates: the server writes NeoDesk
// clients' telemetry into peer_metrics with the network rates and with
// NULL for a CPU value the client did not measure (L480). The device
// answers both: the rates in bits per second as received_bps and transmitted_bps, the unknown CPU as null.
// A database whose peer_metrics has no rate columns yet (a console that
// runs before the server added them) answers the history without them.
func TestDeviceUsageHistoryHasNetworkRates(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		insert := `INSERT INTO peer_metrics (peer_id, cpu_usage, memory_usage, disk_usage, created_at) VALUES (?, ?, ?, ?, ?)`
		if _, err := db.Exec(ctx, insert, "A", 37.5, 41.25, 22.5, "2026-11-24 22:00:00"); err != nil {
			t.Fatal(err)
		}
		w, _ := world(t, db, nil, nil)
		admin := w.As("admin")
		got := admin.Do("GET", "/api/devices/A", "")
		if got.Status != http.StatusOK || !strings.Contains(got.Body, `"metrics_history":[{"cpu_percent":37.5,"memory_percent":41.25,"disk_percent":22.5,"at":`) {
			t.Fatalf("without the rate columns: %d %s", got.Status, got.Body)
		}

		for _, column := range []string{"received_bps", "transmitted_bps"} {
			if _, err := db.Exec(ctx, `ALTER TABLE peer_metrics ADD COLUMN `+column+` REAL DEFAULT NULL`); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Exec(ctx, `UPDATE peer_metrics SET received_bps = 1100, transmitted_bps = 30 WHERE peer_id = 'A'`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, `INSERT INTO peer_metrics (peer_id, cpu_usage, memory_usage, disk_usage, created_at) VALUES (?, NULL, ?, ?, ?)`,
			"A", 30.0, 22.5, "2026-11-24 22:01:30"); err != nil {
			t.Fatal(err)
		}
		got = admin.Do("GET", "/api/devices/A", "")
		body := got.Body
		for _, want := range []string{
			`{"cpu_percent":null,"memory_percent":30,"disk_percent":22.5,"at":`,
			`{"cpu_percent":37.5,"memory_percent":41.25,"disk_percent":22.5,"at":`,
			`"received_bps":1100,"transmitted_bps":30}`,
			`"metrics":{"cpu_percent":null,"memory_percent":30,`,
		} {
			if !strings.Contains(body, want) {
				t.Errorf("device %s\nwant it to hold %s", body, want)
			}
		}
	})
}
