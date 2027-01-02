package automation_test

import (
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// The alerts a maintenance window held are left out of the alerts list
// unless it asks for them; then they carry the window's name. An alert of
// a rule's quiet hours is listed with quiet: true.
func TestHeldAlertsAreHiddenUnlessAskedFor(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newWorld(t, db)
		w.Exec("INSERT INTO alert_rules (id, name, condition_type) VALUES (7, 'Offline', 'offline_duration')", nil)
		for _, a := range []struct{ id, device string }{{"1", "D1"}, {"2", "D2"}, {"3", "D3"}} {
			w.Exec("INSERT INTO alert_history (id, rule_id, device_id, message, triggered_at) VALUES (?, 7, ?, 'x', '2026-11-30T10:00:0"+a.id+"Z')", []any{a.id, a.device})
		}
		w.Exec("INSERT INTO maintenance_alert_marks (alert_id, kind, rule_id, device_id, window_id, window_name) VALUES (2, 'window', 7, 'D2', 'mw_1', 'Patch night')", nil)
		w.Exec("INSERT INTO maintenance_alert_marks (alert_id, kind, rule_id, device_id) VALUES (3, 'quiet', 7, 'D3')", nil)
		get := func(query string) replay.Answer {
			return w.Do(replay.Request{Role: "admin", Method: "GET", Path: "/api/automation/alerts" + query})
		}
		devices := func(body string) string {
			var ids []string
			for _, part := range strings.Split(body, `"device_id":"`)[1:] {
				id, _, _ := strings.Cut(part, `"`)
				ids = append(ids, id)
			}
			return strings.Join(ids, ",")
		}
		if got := get(""); got.Status != 200 || devices(got.Body) != "D3,D1" || !strings.Contains(got.Body, `"quiet":true`) {
			t.Errorf("default list: %d %s, want D3 (quiet) and D1", got.Status, got.Body)
		}
		got := get("?held=include")
		if devices(got.Body) != "D3,D2,D1" || !strings.Contains(got.Body, `"held_by":"Patch night","held_window_id":"mw_1"`) {
			t.Errorf("held=include: %s", got.Body)
		}
		if got := get("?held=only"); devices(got.Body) != "D2" {
			t.Errorf("held=only: %s", got.Body)
		}
		if got := get("?held=maybe"); got.Status != 400 {
			t.Errorf("held=maybe: %d %s", got.Status, got.Body)
		}
	})
}
