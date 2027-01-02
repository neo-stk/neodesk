package store_test

import (
	"context"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// A report saved before the formats standard names its seconds *_secs:
// the migration renames them, so the console reads only the names of now.
func TestMigrationNamesTheUnitsInSavedReports(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		old := `{"total_active_secs": 5, "total_idle_secs": 2, "top_applications": [{"name": "Mail", "total_secs": 3}]}`
		if _, err := db.Exec(ctx, "INSERT INTO saved_reports (title, report_type, payload) VALUES ('old', 'activity', ?)", old); err != nil {
			t.Fatal(err)
		}
		if err := db.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		var payload string
		if err := db.QueryRow(ctx, "SELECT "+map[bool]string{true: "payload::text", false: "payload"}[db.IsPostgres()]+" FROM saved_reports WHERE title = 'old'").Scan(&payload); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{`"total_active_seconds"`, `"total_idle_seconds"`, `"total_seconds"`} {
			if !strings.Contains(payload, name) {
				t.Errorf("payload %s has no %s", payload, name)
			}
		}
		if strings.Contains(payload, "_secs") {
			t.Errorf("payload %s still has a name with _secs", payload)
		}
	})
}

// The scaling relays stored their bandwidth in megabits per second as
// *_mbps and their load as cpu and memory: the migration names the units
// and gives the bandwidth in bits per second.
func TestMigrationNamesTheUnitsOfTheScalingRelays(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		old := `[{"id":"r1","max_sessions":50,"max_bandwidth_mbps":100,"connected_devices":0,"bandwidth_mbps":2.5,"cpu":0,"memory":0}]`
		if _, err := db.Exec(ctx, "DELETE FROM settings WHERE key = 'scaling_relay_nodes'"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, "INSERT INTO settings (key, value) VALUES ('scaling_relay_nodes', ?)", old); err != nil {
			t.Fatal(err)
		}
		if err := db.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		var value string
		if err := db.QueryRow(ctx, "SELECT value FROM settings WHERE key = 'scaling_relay_nodes'").Scan(&value); err != nil {
			t.Fatal(err)
		}
		want := `[{"id":"r1","max_sessions":50,"max_bandwidth_bps":100000000,"connected_devices":0,"bandwidth_bps":2500000,"cpu_percent":0,"memory_percent":0}]`
		if value != want {
			t.Errorf("relays after the migration:\n got  %s\n want %s", value, want)
		}
	})
}

// The attestation's last result held its error share as a fraction: the
// migration gives it in percent and names the units.
func TestMigrationNamesTheUnitsOfTheAttestationResult(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		old := `{"valid":true,"threshold":80,"errorRate":0.25,"finalMetrics":{"cpu":12.5,"mem":40,"disk":null},"baseline":{"cpu":3,"memTotal":8589934592}}`
		if _, err := db.Exec(ctx, "DELETE FROM settings WHERE key = 'server_attestation_result'"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, "INSERT INTO settings (key, value) VALUES ('server_attestation_result', ?)", old); err != nil {
			t.Fatal(err)
		}
		if err := db.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		var value string
		if err := db.QueryRow(ctx, "SELECT value FROM settings WHERE key = 'server_attestation_result'").Scan(&value); err != nil {
			t.Fatal(err)
		}
		// the units' names, then the snake_case of 4.0.0
		want := `{"valid":true,"threshold_percent":80,"error_percent":25,"final_metrics":{"cpu_percent":12.5,"mem_percent":40,"disk_percent":null},"baseline":{"cpu_percent":3,"mem_total_bytes":8589934592}}`
		if value != want {
			t.Errorf("result after the migration:\n got  %s\n want %s", value, want)
		}
	})
}

// A saved inventory report holds its average memory in megabytes as
// avg_ram_mb: the migration gives it in bytes.
func TestMigrationGivesSavedReportMemoryInBytes(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		if _, err := db.Exec(ctx, "INSERT INTO saved_reports (title, report_type, payload) VALUES ('memory', 'inventory', ?)", `{"total_inventoried":2,"avg_ram_mb":8194}`); err != nil {
			t.Fatal(err)
		}
		if err := db.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		var payload string
		if err := db.QueryRow(ctx, "SELECT "+map[bool]string{true: "payload::text", false: "payload"}[db.IsPostgres()]+" FROM saved_reports WHERE title = 'memory'").Scan(&payload); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.ReplaceAll(payload, " ", ""), `"avg_ram_bytes":8592031744`) || strings.Contains(payload, "avg_ram_mb") {
			t.Errorf("payload after the migration: %s", payload)
		}
	})
}

// TestMigrationReadsStoredJSONHoweverSpaced: stored JSON is converted by
// its members, not by text: a member written with spaces around its colon
// gets its new name and unit, and a string that holds an old name stays.
func TestMigrationReadsStoredJSONHoweverSpaced(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		if _, err := db.Exec(ctx, "INSERT INTO saved_reports (title, report_type, payload) VALUES ('spaced', 'inventory', ?)",
			`{"note" : "total_secs", "total_secs" : 3, "avg_ram_mb" : 1}`); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, "DELETE FROM settings WHERE key = 'scaling_relay_nodes'"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, "INSERT INTO settings (key, value) VALUES ('scaling_relay_nodes', ?)",
			`[{"id": "r1", "max_bandwidth_mbps": 500, "cpu" : 7}]`); err != nil {
			t.Fatal(err)
		}
		if err := db.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		var payload, relays string
		if err := db.QueryRow(ctx, "SELECT "+map[bool]string{true: "payload::text", false: "payload"}[db.IsPostgres()]+" FROM saved_reports WHERE title = 'spaced'").Scan(&payload); err != nil {
			t.Fatal(err)
		}
		payload = strings.ReplaceAll(payload, " ", "")
		for _, want := range []string{`"note":"total_secs"`, `"total_seconds":3`, `"avg_ram_bytes":1048576`} {
			if !strings.Contains(payload, want) {
				t.Errorf("saved report %s, want it to hold %s", payload, want)
			}
		}
		if err := db.QueryRow(ctx, "SELECT value FROM settings WHERE key = 'scaling_relay_nodes'").Scan(&relays); err != nil {
			t.Fatal(err)
		}
		if want := `[{"id":"r1","max_bandwidth_bps":500000000,"cpu_percent":7}]`; relays != want {
			t.Errorf("relays %s, want %s", relays, want)
		}
	})
}
