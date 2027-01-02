package automation_test

import (
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// The alerts list gives what the rule saw as an object, so the Alerts tab
// writes it in the reader's language (#583); an alert without a reading
// (older, or written by the Node console) has no reading member, and text
// that is no JSON is left out.
func TestTheAlertsListGivesTheReading(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newWorld(t, db)
		w.Exec("INSERT INTO alert_rules (id, name, condition_type) VALUES (7, 'CPU', 'cpu_usage')", nil)
		w.Exec(`INSERT INTO alert_history (id, rule_id, device_id, message, triggered_at, reading) VALUES
			(1, 7, 'D1', 'CPU: cpu_usage = 92.5 (gt 90)', '2026-11-30T10:00:03Z', '{"kind":"metric","metric":"cpu_usage","op":"gt","value":92.5,"threshold":90}'),
			(2, 7, 'D2', 'old', '2026-11-30T10:00:02Z', NULL),
			(3, 7, 'D3', 'odd', '2026-11-30T10:00:01Z', 'not json')`, nil)
		got := w.Do(replay.Request{Role: "admin", Method: "GET", Path: "/api/automation/alerts"})
		if got.Status != 200 {
			t.Fatalf("list: %d %s", got.Status, got.Body)
		}
		parts := strings.Split(got.Body, `"device_id":`)
		if len(parts) != 4 {
			t.Fatalf("list: %s", got.Body)
		}
		if !strings.Contains(got.Body, `"reading":{"kind":"metric","metric":"cpu_usage","op":"gt","value":92.5,"threshold":90}`) {
			t.Errorf("D1 has no reading object: %s", got.Body)
		}
		if n := strings.Count(got.Body, `"reading"`); n != 1 {
			t.Errorf("%d reading members, want D1's only: %s", n, got.Body)
		}
	})
}
