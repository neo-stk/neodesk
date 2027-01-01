package backup

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// A backup carries the maintenance windows, the paused and muted rules,
// the rules' quiet hours and the marks of the alerts that were held.
func TestBackupCarriesMaintenance(t *testing.T) {
	for _, dialect := range []string{"sqlite", "postgres"} {
		t.Run(dialect, func(t *testing.T) {
			if dialect == "postgres" {
				needPostgres(t)
			}
			ctx := context.Background()
			in := newInstall(t, dialect)
			mustExec(t, in.db, `INSERT INTO maintenance_windows (id, name, scope, schedule, days, start_time, duration_min, grace_min, created_ms, updated_ms)
				VALUES ('mw_1', 'Patch night', 'tag:servers', 'weekly', 'sat', '22:00', 480, 20, 1, 1)`)
			mustExec(t, in.db, `INSERT INTO maintenance_snoozes (id, rule_id, device_id, until_ms) VALUES ('sz_1', 7, 'PC1', 99)`)
			mustExec(t, in.db, `INSERT INTO maintenance_quiet_hours (rule_id, days, start_time, end_time, summary) VALUES (7, 'mon', '20:00', '07:00', 'drop')`)
			mustExec(t, in.db, `INSERT INTO maintenance_alert_marks (alert_id, kind, window_id, window_name) VALUES (5, 'window', 'mw_1', 'Patch night')`)
			dump, err := DumpAllTables(ctx, in.db)
			if err != nil {
				t.Fatal(err)
			}
			for _, table := range []string{"maintenance_windows", "maintenance_snoozes", "maintenance_quiet_hours", "maintenance_alert_marks"} {
				mustExec(t, in.db, `DELETE FROM `+table)
			}
			if _, err := importAllTables(ctx, in.db, parsedJSON(t, string(dump.JSON)), time.Now, nil, 0); err != nil {
				t.Fatal(err)
			}
			for query, want := range map[string]string{
				`SELECT name || ':' || scope || ':' || days || ':' || start_time || ':' || CAST(grace_min AS TEXT) FROM maintenance_windows`: "Patch night:tag:servers:sat:22:00:20",
				`SELECT device_id || ':' || CAST(until_ms AS TEXT) FROM maintenance_snoozes`:                                                 "PC1:99",
				`SELECT days || ':' || start_time || '-' || end_time || ':' || summary FROM maintenance_quiet_hours`:                         "mon:20:00-07:00:drop",
				`SELECT window_name FROM maintenance_alert_marks`:                                                                            "Patch night",
			} {
				got, err := store.ReadStrings(ctx, in.db, query)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Join(got, ",") != want {
					t.Errorf("%s: %v, want %s", query, got, want)
				}
			}
		})
	}
}
