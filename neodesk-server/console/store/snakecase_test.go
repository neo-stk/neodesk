package store_test

import (
	"context"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// The settings a version before 4.0.0 stored as JSON with camelCase
// members get the snake_case names at start; a second start changes
// nothing, and a setting with the new names stays as it is.
func TestMigrationNamesStoredSettingsInSnakeCase(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		for key, c := range map[string]struct{ old, want string }{
			"scheduled_backup_config": {
				`{"enabled":true,"intervalHours":24,"retentionCount":7,"destinationType":"path","destinationPath":"/srv/b","timeOfDay":"03:00","changedAt":"2026-12-01T10:00:00.000Z"}`,
				`{"enabled":true,"interval_hours":24,"retention_count":7,"destination_type":"path","destination_path":"/srv/b","time_of_day":"03:00","changed_at":"2026-12-01T10:00:00.000Z"}`,
			},
			"scheduled_backup_status": {
				`{"lastAttemptAt":"a","lastSuccessAt":"b","lastFile":"f","lastSha256":"s","lastValidation":"ok","lastError":null,"lastPruned":["p"],"sizeBytes":5}`,
				`{"last_attempt_at":"a","last_success_at":"b","last_file":"f","last_sha256":"s","last_validation":"ok","last_error":null,"last_pruned":["p"],"size_bytes":5}`,
			},
			"server_attestation_result": {
				`{"tier":"iron","maxConnections":500,"testedAt":"t","rampSteps":[{"connections":100,"cpuPercent":20,"errorPercent":0}],"finalMetrics":{"cpuPercent":61.5,"goStats":null},"wsResolved":true}`,
				`{"tier":"iron","max_connections":500,"tested_at":"t","ramp_steps":[{"connections":100,"cpu_percent":20,"error_percent":0}],"final_metrics":{"cpu_percent":61.5,"go_stats":null},"ws_resolved":true}`,
			},
			"server_attestation_badge_config": {
				`{"enabled":true,"badgeTitle":"Tested","tierLabel":"500","tierLabels":{"iron":"Starter"}}`,
				`{"enabled":true,"badge_title":"Tested","tier_label":"500","tier_labels":{"iron":"Starter"}}`,
			},
		} {
			if _, err := db.Exec(ctx, "DELETE FROM settings WHERE key = ?", key); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(ctx, "INSERT INTO settings (key, value) VALUES (?, ?)", key, c.old); err != nil {
				t.Fatal(err)
			}
			for start := 1; start <= 2; start++ {
				writes := migrateWrites(t, ctx, db)
				if start == 1 && len(writes) == 0 || start == 2 && len(writes) != 0 {
					t.Errorf("%s, start %d: renames logged %q", key, start, writes)
				}
				var value string
				if err := db.QueryRow(ctx, "SELECT value FROM settings WHERE key = ?", key).Scan(&value); err != nil {
					t.Fatal(err)
				}
				if value != c.want {
					t.Errorf("%s after start %d:\n got  %s\n want %s", key, start, value, c.want)
				}
			}
		}
	})
}

// TestMigrationKeepsTheNewNameOfASettingStoredUnderBoth: a setting that an
// older version edited after the conversion can hold a member under both
// names; the start keeps the new one and drops the old, so the value read
// back is the one 4.0.0 stored.
func TestMigrationKeepsTheNewNameOfASettingStoredUnderBoth(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		if _, err := db.Exec(ctx, "DELETE FROM settings WHERE key = 'scheduled_backup_config'"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, "INSERT INTO settings (key, value) VALUES ('scheduled_backup_config', ?)",
			`{"enabled":true,"interval_hours":12,"intervalHours":6,"retentionCount":3}`); err != nil {
			t.Fatal(err)
		}
		if err := db.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		var value string
		if err := db.QueryRow(ctx, "SELECT value FROM settings WHERE key = 'scheduled_backup_config'").Scan(&value); err != nil {
			t.Fatal(err)
		}
		if want := `{"enabled":true,"interval_hours":12,"retention_count":3}`; value != want {
			t.Errorf("stored:\n got  %s\n want %s", value, want)
		}
	})
}

// An account's accessibility settings saved before 4.0.0 get the
// snake_case names at start; a second start changes nothing.
func TestMigrationNamesTheAccessibilitySettingsInSnakeCase(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		if _, err := db.Exec(ctx, "INSERT INTO users (id, username, password_hash, role) VALUES (41, 'old', 'h', 'admin')"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, `INSERT INTO user_preferences (user_id, accessibility) VALUES (41, '{"reduceMotion":"on","moreContrast":"system","underlineLinks":true,"readableFont":false,"noSingleKeyShortcuts":true,"pauseLiveUpdates":false}')`); err != nil {
			t.Fatal(err)
		}
		want := `{"reduce_motion":"on","more_contrast":"system","underline_links":true,"readable_font":false,"no_single_key_shortcuts":true,"pause_live_updates":false}`
		for start := 1; start <= 2; start++ {
			writes := migrateWrites(t, ctx, db)
			if start == 1 && len(writes) != 1 || start == 2 && len(writes) != 0 {
				t.Errorf("start %d: renames logged %q", start, writes)
			}
			var value string
			if err := db.QueryRow(ctx, "SELECT accessibility FROM user_preferences WHERE user_id = 41").Scan(&value); err != nil {
				t.Fatal(err)
			}
			if value != want {
				t.Errorf("after start %d:\n got  %s\n want %s", start, value, want)
			}
		}
	})
}

// migrateWrites runs the start-up migration and returns the renames it
// logged: each snake_case step logs a line only when it wrote a row.
func migrateWrites(t *testing.T, ctx context.Context, db *store.DB) []string {
	t.Helper()
	logged := captureLog(t, func() { mustMigrate(t, db) })
	var out []string
	for _, line := range strings.Split(logged, "\n") {
		if strings.Contains(line, "in snake_case") {
			out = append(out, line)
		}
	}
	return out
}

// A CDAP Studio flow saved before 4.0.0 gets the snake_case names of its
// wires and settings at start; a second start writes nothing.
func TestMigrationNamesTheStudioFlowsInSnakeCase(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		old := `{"nodes":[{"id":"n1","type":"modbus-tcp","config":{"unitId":1,"dataType":"uint16"}},{"id":"n2","type":"widget-update","config":{"widgetId":"w1","valueField":"value"}}],"wires":[{"from":"n1","fromPort":"out","to":"n2","toPort":"in"}]}`
		if _, err := db.Exec(ctx, "INSERT INTO studio_flows (id, name, flow_json, created_at, updated_at) VALUES ('flow-old', 'Old', ?, '2026-12-01T10:00:00.000Z', '2026-12-01T10:00:00.000Z')", old); err != nil {
			t.Fatal(err)
		}
		want := `{"nodes":[{"id":"n1","type":"modbus-tcp","config":{"unit_id":1,"data_type":"uint16"}},{"id":"n2","type":"widget-update","config":{"widget_id":"w1","value_field":"value"}}],"wires":[{"from":"n1","from_port":"out","to":"n2","to_port":"in"}]}`
		for start := 1; start <= 2; start++ {
			writes := migrateWrites(t, ctx, db)
			if start == 1 && len(writes) != 1 || start == 2 && len(writes) != 0 {
				t.Errorf("start %d: renames logged %q", start, writes)
			}
			var value string
			if err := db.QueryRow(ctx, "SELECT flow_json FROM studio_flows WHERE id = 'flow-old'").Scan(&value); err != nil {
				t.Fatal(err)
			}
			if value != want {
				t.Errorf("after start %d:\n got  %s\n want %s", start, value, want)
			}
		}
	})
}
