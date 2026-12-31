package automation_test

import (
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// A rule's quiet hours are set, shown with the rule and removed, with an
// audit entry each; days, times and the summary are checked.
func TestQuietHoursRoutes(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newWorld(t, db)
		w.Exec("INSERT INTO alert_rules (id, name, condition_type) VALUES (7, 'CPU', 'cpu_usage')", nil)
		do := asAdmin(w)
		for _, bad := range []string{
			`{"days":[],"start_time":"22:00","end_time":"07:00"}`,
			`{"days":["mon"],"start_time":"22:00","end_time":"22:00"}`,
			`{"days":["mon"],"start_time":"22:00","end_time":"07:00","summary":"later"}`,
			`{"days":["mon"],"start_time":"22:00","end_time":"07:00","bypass_severity":"loud"}`,
			`{"days":["mon"],"start_time":"22:00","end_time":"07:00","time_zone":"Mars/Olympus"}`,
		} {
			if got := do("PUT", "/api/automation/rules/7/quiet-hours", bad); got.Status != 400 {
				t.Errorf("%s: %d %s", bad, got.Status, got.Body)
			}
		}
		got := do("PUT", "/api/automation/rules/7/quiet-hours", `{"days":["fri","sat"],"start_time":"20:00","end_time":"07:00","bypass_severity":"critical"}`)
		if got.Status != 200 || !strings.Contains(got.Body, `"days":["fri","sat"]`) || !strings.Contains(got.Body, `"summary":"send"`) {
			t.Fatalf("set: %d %s", got.Status, got.Body)
		}
		if got := do("GET", "/api/automation/rules", ""); !strings.Contains(got.Body, `"quiet_hours":{"rule_id":7`) {
			t.Errorf("rules: %s", got.Body)
		}
		if got := do("DELETE", "/api/automation/rules/7/quiet-hours", ""); got.Status != 200 {
			t.Fatalf("remove: %d %s", got.Status, got.Body)
		}
		if got := do("DELETE", "/api/automation/rules/7/quiet-hours", ""); got.Status != 404 {
			t.Errorf("remove again: %d %s", got.Status, got.Body)
		}
		actions := w.Rows("SELECT action FROM audit_log WHERE action LIKE 'alert_rule_quiet%' ORDER BY id", nil)
		if actions != `[{"action":"alert_rule_quiet_hours_set"},{"action":"alert_rule_quiet_hours_removed"}]` {
			t.Errorf("audit %s", actions)
		}
	})
}
