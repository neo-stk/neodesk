package automation_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// The rows the security alerts are written under (package securityalerts)
// are no rules: the rules list leaves them out, and their alerts are on the
// alerts list with the rows' names as the rule.
func TestSecurityAlertRowsAreNoRules(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := replay.NewWorld(t, db, nil)
		w.Exec("INSERT INTO alert_rules (name, condition_type, condition_op, condition_value, created_by) VALUES ('CPU high', 'cpu_usage', 'gt', 80, 'admin')", nil)
		w.Exec("INSERT INTO alert_rules (name, condition_type, condition_op, condition_value, enabled, created_by) VALUES ('New devices', 'security_new_device', 'gt', 0, "+db.Pick("0", "FALSE")+", 'system')", nil)
		w.Exec("INSERT INTO alert_history (rule_id, severity, message, triggered_at) VALUES (2, 'info', 'New devices (1): PC-1 (123456789)', '2026-11-29T10:00:00.000Z')", nil)

		got := w.Do(replay.Request{Role: "admin", Path: "/api/automation/rules"})
		var rules struct {
			Rules []map[string]any `json:"rules"`
		}
		if got.Status != 200 || json.Unmarshal([]byte(got.Body), &rules) != nil {
			t.Fatalf("rules: %d %.300s", got.Status, got.Body)
		}
		if len(rules.Rules) != 1 || rules.Rules[0]["name"] != "CPU high" {
			t.Errorf("rules list: %.400s", got.Body)
		}
		got = w.Do(replay.Request{Role: "admin", Path: "/api/automation/alerts"})
		if got.Status != 200 || !strings.Contains(got.Body, `"rule_name":"New devices"`) || !strings.Contains(got.Body, "PC-1 (123456789)") {
			t.Errorf("alerts list: %d %.400s", got.Status, got.Body)
		}
		// The rule's type and the device's name are what the page needs to
		// show both in the reader's words (#985)
		w.Exec("CREATE TABLE IF NOT EXISTS peers (id TEXT PRIMARY KEY, hostname TEXT, display_name TEXT)", nil)
		w.Exec("INSERT INTO peers (id, hostname, display_name) VALUES ('523280558', 'ndlab-linux', '')", nil)
		w.Exec("INSERT INTO alert_history (rule_id, device_id, severity, message, triggered_at) VALUES (1, '523280558', 'info', 'x', '2026-11-29T11:00:00.000Z')", nil)
		w.Exec("INSERT INTO alert_history (rule_id, device_id, severity, message, triggered_at) VALUES (1, '999999999', 'info', 'x', '2026-11-29T12:00:00.000Z')", nil)
		got = w.Do(replay.Request{Role: "admin", Path: "/api/automation/alerts"})
		if !strings.Contains(got.Body, `"rule_type":"security_new_device"`) || strings.Count(got.Body, `"device_name":`) != 1 ||
			!strings.Contains(got.Body, `"device_name":"ndlab-linux"`) {
			t.Errorf("alerts list with devices: %.900s", got.Body)
		}
	})
}
