package wazuh_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
	core "github.com/neo-stk/neodesk/neodesk-server/console/wazuh"
)

// installFleet is the fleet as the route's tests need it: whether the
// device's client takes the task, and the jobs queued.
type installFleet struct {
	capable bool
	jobs    []json.RawMessage
}

func (f *installFleet) Capable(string) bool                { return f.capable }
func (f *installFleet) CapableOf(string, string) bool      { return f.capable }
func (f *installFleet) Restriction(string) string          { return "" }
func (f *installFleet) DeviceKey(id string) []byte         { return []byte("key-" + id) }
func (f *installFleet) Withdraw(int64, int64, string) bool { return true }
func (f *installFleet) Facts(ids []string) (map[string]core.FleetFacts, error) {
	out := map[string]core.FleetFacts{}
	for _, id := range ids {
		out[id] = core.FleetFacts{Capable: f.capable, Key: f.DeviceKey(id)}
	}
	return out, nil
}
func (f *installFleet) AccountScope(string) (func(string) bool, string, error) { return nil, "", nil }
func (f *installFleet) Queue(account, orgID, deviceID, name string, job json.RawMessage) (int64, int64, error) {
	f.jobs = append(f.jobs, job)
	return int64(len(f.jobs)), int64(100 + len(f.jobs)), nil
}

// Installing needs device.security_view and org.manage_devices and the
// device scope, and is refused before Wazuh is asked for a device that
// can't take the task: without a fleet, with a client that is too old, on
// a system NeoDesk doesn't install the agent on. A refused install writes
// no audit entry.
func TestInstallAgentRouteChecksBeforeRegistering(t *testing.T) {
	w, id := agentWorld(t, routetest.Overrides{"global_admin": {"org.manage_devices": false}})
	admin := w.As("super_admin")
	body := `{"connection_id":"` + id + `"}`
	path := "/api/devices/123456789/wazuh/agent"

	if res := admin.Do("POST", path, body); res.Status != http.StatusServiceUnavailable {
		t.Errorf("without a fleet: %d %s", res.Status, res.Body)
	}
	fleet := &installFleet{}
	w.Server.Deps().Wazuh.SetAgentFleet(fleet)
	// device.security_view without org.manage_devices, and the reverse
	data(t, w.As("global_admin").Do("GET", "/api/devices/123456789/wazuh", ""), nil)
	if res := w.As("global_admin").Do("POST", path, body); res.Status != http.StatusForbidden || !strings.Contains(res.Body, "org.manage_devices") {
		t.Errorf("without org.manage_devices: %d %s", res.Status, res.Body)
	}
	if res := w.As("operator").Do("POST", path, body); res.Status != http.StatusForbidden {
		t.Errorf("operator without device.security_view: %d %s", res.Status, res.Body)
	}
	if res := admin.Do("POST", "/api/devices/nope/wazuh/agent", body); res.Status != http.StatusNotFound {
		t.Errorf("unknown device: %d", res.Status)
	}
	if res := admin.Do("POST", path, `{"connection_id":"wzc_none"}`); res.Status != http.StatusNotFound {
		t.Errorf("unknown connection: %d %s", res.Status, res.Body)
	}
	exec := func(q string) {
		if _, err := w.Server.Deps().Store.Exec(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE peers SET os = 'FreeBSD 14' WHERE id = '123456789'`)
	if res := admin.Do("POST", path, body); res.Status != http.StatusConflict || !strings.Contains(res.Body, `"code":"os_unsupported"`) {
		t.Errorf("FreeBSD: %d %s", res.Status, res.Body)
	}
	// A Windows or macOS device whose client doesn't announce the job
	for _, os := range []string{"macOS 15", "Windows 11"} {
		exec(`UPDATE peers SET os = '` + os + `' WHERE id = '123456789'`)
		if res := admin.Do("POST", path, body); res.Status != http.StatusConflict || !strings.Contains(res.Body, `"code":"client_too_old"`) {
			t.Errorf("%s: %d %s", os, res.Status, res.Body)
		}
	}
	exec(`UPDATE peers SET os = 'Ubuntu 22.04' WHERE id = '123456789'`)
	if res := admin.Do("POST", path, body); res.Status != http.StatusConflict || !strings.Contains(res.Body, `"code":"client_too_old"`) {
		t.Errorf("old client: %d %s", res.Status, res.Body)
	}
	if res := admin.Do("POST", path, `{"connection_id":"`+id+`","manager_address":"bad host"}`); res.Status != http.StatusConflict && res.Status != http.StatusBadRequest {
		t.Errorf("bad address: %d %s", res.Status, res.Body)
	}
	if len(fleet.jobs) != 0 {
		t.Errorf("%d jobs queued", len(fleet.jobs))
	}
	if got := auditActions(w, "wazuh_agent_install"); len(got) != 0 {
		t.Errorf("refusals were audited: %q", got)
	}
	// The device's own route answers the states, also before any install
	var dev struct {
		AgentStates []struct {
			ConnectionID string `json:"connection_id"`
			State        string `json:"state"`
		} `json:"agent_states"`
	}
	data(t, admin.Do("GET", "/api/devices/123456789/wazuh", ""), &dev)
	if len(dev.AgentStates) != 1 || dev.AgentStates[0].ConnectionID != id || dev.AgentStates[0].State != "missing" {
		t.Errorf("states: %+v", dev.AgentStates)
	}
}
