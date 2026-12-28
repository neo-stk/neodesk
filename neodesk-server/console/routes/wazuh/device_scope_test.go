package wazuh_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	core "github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
)

// TestConnectionListsKeepToTheDeviceScope: an account that manages its
// organization's connection and sees only some of its devices gets the
// agents, suggestions and alerts of those devices and of no device, and
// links, unlinks, confirms and rejects for those devices alone.
func TestConnectionListsKeepToTheDeviceScope(t *testing.T) {
	o := newOrgWorld(t, false)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := o.w.DB.Exec(context.Background(), q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		o.w.Server.Deps().Access.InvalidateDeviceScopeDefault()
	}
	conn := base + "/" + o.a
	alerts := "/api/integrations/wazuh/alerts?connection_id=" + o.a
	type counts struct {
		Total int `json:"total_count"`
	}
	total := func(path string) int {
		t.Helper()
		var c counts
		data(t, o.adminA.Do("GET", path, ""), &c)
		return c.Total
	}
	want := func(when string, agents, suggestions, rows int) {
		t.Helper()
		if a, s, l := total(conn+"/agents"), total(conn+"/suggestions"), total(alerts); a != agents || s != suggestions || l != rows {
			t.Errorf("%s: %d agents, %d suggestions, %d alerts; want %d, %d, %d", when, a, s, l, agents, suggestions, rows)
		}
	}
	pair := `{"pairs":[{"agent_id":"001","device_id":"` + acmeDevice + `"}]}`
	device := `{"device_id":"` + acmeDevice + `"}`
	exec(`INSERT INTO wazuh_link_suggestions (connection_id, agent_id, device_id, org_id, score, reasons, state, created_ms, updated_ms)
		VALUES (?, '001', ?, 'acme', 90, 'hostname', 'open', 1, 1)`, o.a, acmeDevice)
	rollout := func(when string, want int) {
		t.Helper()
		var list core.RolloutDeviceList
		data(t, o.adminA.Do("GET", conn+"/rollout/devices", ""), &list)
		if len(list.Devices) != want || list.Total != want || len(list.Counts) != want {
			t.Errorf("%s: the rollout's devices %+v, want %d", when, list, want)
		}
	}
	rollout("without a limit", 1)
	want("without a limit", 1, 1, 2)

	exec(`INSERT INTO settings (key, value) VALUES ('device_scope_default', 'restricted')`)
	want("without the device", 0, 0, 1)
	rollout("without the device", 0)
	for _, c := range []struct{ method, path, body string }{
		{"GET", conn + "/agents/001", ""}, {"PUT", conn + "/agents/001/link", device}, {"DELETE", conn + "/agents/001/link", ""},
	} {
		if got := o.adminA.Do(c.method, c.path, c.body); got.Status != http.StatusNotFound {
			t.Errorf("%s %s without the device: %d %s, want 404", c.method, c.path, got.Status, got.Body)
		}
	}
	for _, action := range []string{"/suggestions/confirm", "/suggestions/reject"} {
		if got := o.adminA.Do("POST", conn+action, pair); got.Status != http.StatusOK || !strings.Contains(got.Body, `"outcome":"not_visible"`) {
			t.Errorf("%s without the device: %d %s", action, got.Status, got.Body)
		}
	}

	exec(`INSERT INTO user_peer_grants (user_id, peer_id) VALUES (5, ?)`, acmeDevice)
	want("with the device", 1, 1, 2)
	rollout("with the device", 1)
	data(t, o.adminA.Do("DELETE", conn+"/agents/001/link", ""), nil)

	exec(`DELETE FROM user_peer_grants WHERE user_id = 5`)
	if got := total(conn + "/agents"); got != 1 {
		t.Errorf("%d agents linked to no device, want 1", got)
	}
	if got := o.adminA.Do("PUT", conn+"/agents/001/link", device); got.Status != http.StatusBadRequest || !strings.Contains(got.Body, "invalid_device_id") {
		t.Errorf("a link to a device the account doesn't see: %d %s", got.Status, got.Body)
	}
	exec(`INSERT INTO user_peer_grants (user_id, peer_id) VALUES (5, ?)`, acmeDevice)
	data(t, o.adminA.Do("PUT", conn+"/agents/001/link", device), nil)
}
