package automation_test

import (
	"context"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/rolegrant"
)

// A rule paused for a while shows who paused it until when in the rules
// list; resuming ends the pause. A rule muted for one device counts the
// device. Each step writes its audit entry.
func TestPauseResumeAndMute(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newWorld(t, db)
		w.Exec("INSERT INTO alert_rules (id, name, condition_type) VALUES (7, 'CPU', 'cpu_usage')", nil)
		do := func(method, path, body string) replay.Answer {
			req := replay.Request{Role: "admin", Method: method, Path: path}
			if body != "" {
				req.Body = replay.Text(body)
			}
			return w.Do(req)
		}
		if got := do("POST", "/api/automation/rules/7/pause", `{"minutes":60}`); got.Status != 200 {
			t.Fatalf("pause: %d %s", got.Status, got.Body)
		}
		if got := do("GET", "/api/automation/rules", ""); !strings.Contains(got.Body, `"pause_ends_at":"`) || !strings.Contains(got.Body, `"paused_by":"e2e_admin"`) {
			t.Errorf("rules after the pause: %s", got.Body)
		}
		if got := do("POST", "/api/automation/rules/7/pause", `{"minutes":0}`); got.Status != 400 {
			t.Errorf("a pause that ends now: %d %s", got.Status, got.Body)
		}
		if got := do("POST", "/api/automation/rules/8/pause", `{"minutes":60}`); got.Status != 404 {
			t.Errorf("no such rule: %d %s", got.Status, got.Body)
		}
		if got := do("DELETE", "/api/automation/rules/7/pause", ""); got.Status != 200 {
			t.Fatalf("resume: %d %s", got.Status, got.Body)
		}
		if got := do("DELETE", "/api/automation/rules/7/pause", ""); got.Status != 409 {
			t.Errorf("resume again: %d %s", got.Status, got.Body)
		}
		if got := do("GET", "/api/automation/rules", ""); strings.Contains(got.Body, `pause_ends_at`) {
			t.Errorf("rules after the resume: %s", got.Body)
		}
		// A device the server doesn't know is no device to mute (#635)
		if got := do("POST", "/api/automation/rules/7/mute", `{"device_id":"999999999","minutes":240}`); got.Status != 400 || !strings.Contains(got.Body, "Unknown device") {
			t.Errorf("mute an unknown device: %d %s", got.Status, got.Body)
		}
		if got := do("POST", "/api/automation/rules/7/mute", `{"device_id":"D1","minutes":240}`); got.Status != 200 {
			t.Fatalf("mute: %d %s", got.Status, got.Body)
		}
		if got := do("GET", "/api/automation/rules", ""); !strings.Contains(got.Body, `"muted_devices":1`) {
			t.Errorf("rules after the mute: %s", got.Body)
		}
		if got := do("GET", "/api/automation/snoozes", ""); !strings.Contains(got.Body, `"device_id":"D1"`) || !strings.Contains(got.Body, `"rule_name":"CPU"`) {
			t.Errorf("snoozes: %s", got.Body)
		}
		if got := do("DELETE", "/api/automation/rules/7/mute?device_id=D1", ""); got.Status != 200 {
			t.Fatalf("unmute: %d %s", got.Status, got.Body)
		}
		actions := w.Rows("SELECT action FROM audit_log WHERE action LIKE 'alert_rule_%' ORDER BY id", nil)
		want := `[{"action":"alert_rule_paused"},{"action":"alert_rule_resumed"},{"action":"alert_rule_muted_for_device"},{"action":"alert_rule_unmuted_for_device"}]`
		if actions != want {
			t.Errorf("audit %s, want %s", actions, want)
		}
	})
}

// An account with a limited device scope sees and ends the mutes of its
// devices only, and sees and acknowledges the alerts about them and about
// no device.
func TestMutesAndAlertsFollowTheDeviceScope(t *testing.T) {
	rolegrant.Grant(t, "operator", "server.config")
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := replay.NewWorldWithAPI(t, db, func(cfg *config.Config) { cfg.DeviceScopeDefault = "restricted" }, nil, knownDevices)
		w.Exec("INSERT INTO alert_rules (id, name, condition_type) VALUES (7, 'CPU', 'cpu_usage')", nil)
		if _, err := db.Exec(context.Background(), "INSERT INTO user_peer_grants (user_id, peer_id) VALUES (?, 'D1')", replay.Users["operator"].ID); err != nil {
			t.Fatal(err)
		}
		do := func(role, method, path, body string) replay.Answer {
			req := replay.Request{Role: role, Method: method, Path: path}
			if body != "" {
				req.Body = replay.Text(body)
			}
			return w.Do(req)
		}
		for _, device := range []string{"D1", "D2"} {
			if got := do("admin", "POST", "/api/automation/rules/7/mute", `{"device_id":"`+device+`","minutes":240}`); got.Status != 200 {
				t.Fatalf("mute %s: %d %s", device, got.Status, got.Body)
			}
		}
		if got := do("operator", "GET", "/api/automation/snoozes", ""); got.Status != 200 || !strings.Contains(got.Body, `"D1"`) || strings.Contains(got.Body, `"D2"`) || !strings.Contains(got.Body, `"total":1`) {
			t.Errorf("the operator's mutes: %d %s, want D1 only", got.Status, got.Body)
		}
		if got := do("operator", "GET", "/api/automation/rules", ""); !strings.Contains(got.Body, `"muted_devices":1`) {
			t.Errorf("the operator's rules: %d %s, want one muted device", got.Status, got.Body)
		}
		if got := do("operator", "DELETE", "/api/automation/rules/7/mute?device_id=D2", ""); got.Status != 403 {
			t.Errorf("the operator unmutes D2: %d %s, want 403", got.Status, got.Body)
		}
		if got := do("operator", "DELETE", "/api/automation/rules/7/mute?device_id=D1", ""); got.Status != 200 {
			t.Errorf("the operator unmutes D1: %d %s", got.Status, got.Body)
		}
		w.Exec(`INSERT INTO alert_history (id, rule_id, device_id, severity, message, triggered_at) VALUES
			(1, 7, 'D1', 'warning', 'one', '2026-12-01 10:00:00'), (2, 7, 'D2', 'warning', 'two', '2026-12-01 10:00:00'), (3, 7, '', 'warning', 'three', '2026-12-01 10:00:00')`, nil)
		if got := do("operator", "GET", "/api/automation/alerts", ""); got.Status != 200 || !strings.Contains(got.Body, `"one"`) || strings.Contains(got.Body, `"two"`) || !strings.Contains(got.Body, `"three"`) {
			t.Errorf("the operator's alerts: %d %s, want those of D1 and of no device", got.Status, got.Body)
		}
		for alert, status := range map[string]int{"1": 200, "2": 404, "3": 200} {
			if got := do("operator", "POST", "/api/automation/alerts/"+alert+"/ack", "{}"); got.Status != status {
				t.Errorf("the operator acknowledges alert %s: %d %s, want %d", alert, got.Status, got.Body, status)
			}
		}
		if got := do("admin", "GET", "/api/automation/alerts", ""); !strings.Contains(got.Body, `"two"`) {
			t.Errorf("the admin's alerts: %s, want every one", got.Body)
		}
		if got := do("admin", "GET", "/api/automation/snoozes", ""); !strings.Contains(got.Body, `"D2"`) {
			t.Errorf("the admin's mutes: %s, want D2", got.Body)
		}
	})
}
