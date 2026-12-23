package wazuh_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
)

// The counts by level band, on the device's answer and for the dashboard,
// count what the lists show: rows of linked devices the account may see,
// by the time of their last alert. The device's list narrows to one
// connection, and the status answer says when a connection imports.
func TestAlertCountsByLevelFollowTheDeviceScope(t *testing.T) {
	w, id := agentWorldWith(t, routetest.Overrides{"viewer": {"device.security_view": true}}, func(cfg *config.Config) {
		cfg.APIURL = "http://127.0.0.1:21114/api"
	})
	admin := w.As("super_admin")
	viewer := w.As("viewer")
	// Acme's two devices are in a folder only the operator may see
	data(t, admin.Do("POST", "/api/folders", `{"name":"Acme","allowed_users":["e2e_operator"]}`), nil)
	for _, dev := range []string{"123456789", "PC4"} {
		data(t, admin.Do("PATCH", "/api/devices/"+dev+"/folder", `{"folder_id":1}`), nil)
	}
	data(t, admin.Do("POST", base+"/"+id+"/sync", "{}"), nil)
	data(t, admin.Do("PUT", base+"/"+id+"/agents/001/link", `{"device_id":"PC3"}`), nil)
	data(t, admin.Do("PUT", base+"/"+id+"/agents/002/link", `{"device_id":"123456789"}`), nil)

	var status struct {
		AlertImport bool `json:"wazuh_alert_import"`
	}
	data(t, viewer.Do("GET", "/api/server/status", ""), &status)
	if status.AlertImport {
		t.Fatal("no connection imports alerts yet, the status says one does")
	}
	var device struct {
		Agents []struct {
			Alerts *core.DeviceAlerts `json:"alerts"`
		} `json:"agents"`
	}
	data(t, viewer.Do("GET", "/api/devices/PC3/wazuh", ""), &device)
	if len(device.Agents) != 1 || device.Agents[0].Alerts != nil {
		t.Fatalf("an agent without imported alerts: %+v", device)
	}

	now := time.Now()
	ago := func(d time.Duration) int64 { return now.Add(-d).UnixMilli() }
	// The low row is nine failed logins: the counts are alerts, not rows
	for i, row := range []struct {
		device string
		level  int
		last   int64
		count  int
	}{
		{"PC3", 5, ago(time.Hour), 9},
		{"PC3", 12, ago(2 * time.Hour), 1},
		{"PC3", 15, ago(3 * 24 * time.Hour), 1},
		{"PC3", 8, ago(10 * 24 * time.Hour), 1},
		{"123456789", 10, ago(time.Hour), 1},
		{"", 13, ago(time.Hour), 1},
	} {
		if _, err := w.DB.Exec(context.Background(), `INSERT INTO wazuh_alerts (connection_id, manager, alert_id, time_ms, first_ms, last_ms,
			imported_ms, agent_id, device_id, level, rule_id, alert_count) VALUES (?, 'wazuh-manager', ?, ?, ?, ?, ?, '001', ?, ?, '5710', ?)`,
			id, "1765000000."+string(rune('0'+i)), row.last, row.last, row.last, row.last, row.device, row.level, row.count); err != nil {
			t.Fatal(err)
		}
	}
	// The import's switch alone doesn't read: without an indexer login
	// the status says what the reader does, nothing
	if _, err := w.DB.Exec(context.Background(), `UPDATE wazuh_connections SET sync_alerts = 1 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	data(t, viewer.Do("GET", "/api/server/status", ""), &status)
	if status.AlertImport {
		t.Error("a connection without an indexer login can't import, the status says one does")
	}
	if _, err := w.DB.Exec(context.Background(), `UPDATE wazuh_connections SET indexer_url = 'https://wazuh.example.org:9200',
		indexer_user = 'neodesk', indexer_password_sealed = 'sealed' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	data(t, viewer.Do("GET", "/api/server/status", ""), &status)
	if !status.AlertImport {
		t.Error("a connection imports alerts, the status doesn't say so")
	}

	data(t, viewer.Do("GET", "/api/devices/PC3/wazuh", ""), &device)
	want := core.DeviceAlerts{Importing: true, Total: 4, AlertLevels: core.AlertLevels{
		LastDay:  core.LevelBands{Low: 9, High: 1},
		LastWeek: core.LevelBands{Low: 9, High: 1, Critical: 1},
	}}
	if len(device.Agents) != 1 || device.Agents[0].Alerts == nil || *device.Agents[0].Alerts != want {
		t.Errorf("device summary: %+v, want %+v", device.Agents, want)
	}

	// Recorded, so the schema test covers the device answer with imported
	// alerts and the counts route
	recordAnswer(t, "device-wazuh-alerts", "GET", "/api/devices/PC3/wazuh", admin.Do("GET", "/api/devices/PC3/wazuh", "").Body)
	// The viewer reads the agent of its organization's device, but the
	// connection is the server's: it isn't named to the viewer
	var named struct {
		Agents []struct {
			ConnectionName string `json:"connection_name"`
			DashboardURL   string `json:"dashboard_url"`
		} `json:"agents"`
	}
	data(t, viewer.Do("GET", "/api/devices/PC3/wazuh", ""), &named)
	if len(named.Agents) != 1 || named.Agents[0].ConnectionName != "" || named.Agents[0].DashboardURL != "" {
		t.Errorf("the server's connection named to an organization's account: %+v", named.Agents)
	}
	recordAnswer(t, "alert-levels", "GET", "/api/integrations/wazuh/alert-levels", viewer.Do("GET", "/api/integrations/wazuh/alert-levels", "").Body)

	var levels core.AlertLevels
	data(t, viewer.Do("GET", "/api/integrations/wazuh/alert-levels", ""), &levels)
	if levels != want.AlertLevels {
		t.Errorf("viewer counts another organization's device or an unlinked agent: %+v", levels)
	}
	data(t, admin.Do("GET", "/api/integrations/wazuh/alert-levels", ""), &levels)
	if levels.LastDay != (core.LevelBands{Low: 9, Medium: 1, High: 1}) || levels.LastWeek != (core.LevelBands{Low: 9, Medium: 1, High: 1, Critical: 1}) {
		t.Errorf("admin counts: %+v", levels)
	}
	if res := w.As("operator").Do("GET", "/api/integrations/wazuh/alert-levels", ""); res.Status != http.StatusForbidden {
		t.Errorf("operator without device.security_view: %d %s", res.Status, res.Body)
	}

	if _, err := w.DB.Exec(context.Background(), `UPDATE wazuh_connections SET dashboard_url = 'https://wazuh.example.org' WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	var list core.AlertList
	data(t, viewer.Do("GET", "/api/devices/PC3/wazuh/alerts?connection_id="+id, ""), &list)
	if list.Total != 4 {
		t.Errorf("the device's alerts of its connection: %d", list.Total)
	}
	for _, a := range list.Alerts {
		if a.ConnectionID != "" || a.ConnectionName != "" || a.DashboardURL != "" {
			t.Fatalf("an alert names the server's connection to an organization's account: %+v", a)
		}
	}
	data(t, admin.Do("GET", "/api/devices/PC3/wazuh/alerts", ""), &list)
	if len(list.Alerts) == 0 || list.Alerts[0].DashboardURL != "https://wazuh.example.org" {
		t.Errorf("the server admin's alerts carry no dashboard address: %+v", list.Alerts)
	}
	data(t, viewer.Do("GET", "/api/devices/PC3/wazuh/alerts?connection_id=other", ""), &list)
	if list.Total != 0 {
		t.Errorf("another connection's alerts of the device: %d", list.Total)
	}
}
