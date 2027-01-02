package wazuh_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
)

// agentActions are the device actions on an agent the routes take.
var agentActions = []string{"upgrade", "remove", "manage"}

// Each action on a device's agent needs device.security_view,
// org.manage_devices and access to the device, and each guard refuses on
// its own: an account that holds the two permissions but can't reach the
// device is refused, and the same account gets past the guards on its own
// organization's device.
func TestAgentActionRoutesCheckEachGuard(t *testing.T) {
	w, id := agentWorld(t, routetest.Overrides{
		"global_admin": {"org.manage_devices": false},
		"operator":     {"device.security_view": true, "org.manage_devices": true},
	})
	// PC3 is in a device group only the admin account may reach
	for _, q := range []string{
		`INSERT INTO device_groups (guid, name) VALUES ('locked', 'Locked')`,
		`INSERT INTO device_group_members (device_group_id, peer_id) SELECT id, 'PC3' FROM device_groups WHERE guid = 'locked'`,
		`INSERT INTO device_group_user_access (device_group_id, user_id) SELECT id, 1 FROM device_groups WHERE guid = 'locked'`,
	} {
		if _, err := w.DB.Exec(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	body := `{"connection_id":"` + id + `"}`
	for _, action := range agentActions {
		own := "/api/devices/123456789/wazuh/agent/" + action
		other := "/api/devices/PC3/wazuh/agent/" + action
		if res := w.As("viewer").Do("POST", own, body); res.Status != http.StatusForbidden {
			t.Errorf("%s without device.security_view: %d %s", action, res.Status, res.Body)
		}
		if res := w.As("global_admin").Do("POST", own, body); res.Status != http.StatusForbidden || !strings.Contains(res.Body, "org.manage_devices") {
			t.Errorf("%s without org.manage_devices: %d %s", action, res.Status, res.Body)
		}
		if res := w.As("operator").Do("POST", other, body); res.Status != http.StatusForbidden || strings.Contains(res.Body, "org.manage_devices") {
			t.Errorf("%s on a device outside the account's access: %d %s", action, res.Status, res.Body)
		}
		if res := w.As("operator").Do("POST", own, body); res.Status == http.StatusForbidden {
			t.Errorf("%s on the account's own device: %d %s", action, res.Status, res.Body)
		}
	}
	if got := auditActions(w, "wazuh_agent_"); len(got) != 0 {
		t.Errorf("refusals were audited: %q", got)
	}
}
