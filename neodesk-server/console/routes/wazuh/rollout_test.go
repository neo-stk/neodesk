package wazuh_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
)

// The rollout's routes: reading needs server.config, changing and
// resuming also org.manage_devices; a change writes its audit entry with
// what it changed; a rollout needs the agent sync; the device's route
// shows no rollout while it is off.
func TestRolloutRoutes(t *testing.T) {
	w, id := agentWorld(t, routetest.Overrides{"server_admin": {"org.manage_devices": false, "server.config": true}})
	rollout := base + "/" + id + "/rollout"
	for _, role := range []string{"viewer", "operator"} {
		for _, req := range [][2]string{{"GET", rollout}, {"PATCH", rollout}, {"POST", rollout + "/resume"}, {"POST", rollout + "/dry-run"},
			{"GET", rollout + "/devices"}} {
			if res := w.As(role).Do(req[0], req[1], "{}"); res.Status != http.StatusForbidden {
				t.Errorf("%s %s %s: %d", role, req[0], req[1], res.Status)
			}
		}
	}
	global := w.As("server_admin")
	var r struct {
		State   string         `json:"state"`
		Scope   string         `json:"scope"`
		RunAs   string         `json:"run_as"`
		Groups  []string       `json:"groups"`
		Counts  map[string]int `json:"counts"`
		Version string         `json:"version"`
	}
	data(t, global.Do("GET", rollout, ""), &r)
	if r.State != "off" || r.Scope != "all" || r.Groups == nil || r.Counts == nil {
		t.Errorf("default %+v", r)
	}
	if res := global.Do("PATCH", rollout, `{"enabled":true}`); res.Status != http.StatusForbidden || !strings.Contains(res.Body, "org.manage_devices") {
		t.Errorf("without org.manage_devices: %d %s", res.Status, res.Body)
	}
	if res := global.Do("POST", rollout+"/resume", "{}"); res.Status != http.StatusForbidden {
		t.Errorf("resume without org.manage_devices: %d %s", res.Status, res.Body)
	}
	admin := w.As("super_admin")
	if res := admin.Do("PATCH", rollout, `{"scope":"everything"}`); res.Status != http.StatusBadRequest || !strings.Contains(res.Body, `"invalid_scope"`) {
		t.Errorf("bad scope: %d %s", res.Status, res.Body)
	}
	if res := admin.Do("PATCH", rollout, `{"scope":"organization","scope_org_id":"nope"}`); res.Status != http.StatusBadRequest ||
		!strings.Contains(res.Body, `"invalid_scope_org_id"`) {
		t.Errorf("unknown organization: %d %s", res.Status, res.Body)
	}
	data(t, admin.Do("PATCH", rollout, `{"enabled":true,"scope":"organization","scope_org_id":"acme","version":"4.10.5"}`), &r)
	if r.State != "running" || r.Scope != "organization" || r.RunAs == "" || r.Version != "4.10.5" {
		t.Errorf("switched on: %+v", r)
	}
	if got := auditActions(w, "wazuh_rollout_changed"); len(got) != 1 || !strings.Contains(got[0], "state off → running") ||
		!strings.Contains(got[0], "scope all → organization acme") || !strings.Contains(got[0], "runs as none → e2e_super_admin") {
		t.Errorf("audit %q", got)
	}
	if res := admin.Do("POST", rollout+"/resume", "{}"); res.Status != http.StatusConflict || !strings.Contains(res.Body, `"not_stopped"`) {
		t.Errorf("resume a running rollout: %d %s", res.Status, res.Body)
	}
	if res := admin.Do("GET", rollout+"/devices?state=bogus", ""); res.Status != http.StatusBadRequest {
		t.Errorf("bad state: %d %s", res.Status, res.Body)
	}
	var list struct {
		Devices []any `json:"devices"`
		Total   int   `json:"total"`
	}
	data(t, admin.Do("GET", rollout+"/devices?state=missing", ""), &list)
	if list.Devices == nil || list.Total != 0 {
		t.Errorf("devices %+v", list)
	}
	// No fleet in this world: the dry run says why it would queue nothing
	var plan struct {
		DryRun bool   `json:"dry_run"`
		Error  string `json:"error"`
	}
	data(t, admin.Do("POST", rollout+"/dry-run", "{}"), &plan)
	if !plan.DryRun || plan.Error != "no_fleet" {
		t.Errorf("dry run %+v", plan)
	}
	var device struct {
		AgentStates []struct {
			Rollout any `json:"rollout"`
		} `json:"agent_states"`
	}
	data(t, admin.Do("GET", "/api/devices/123456789/wazuh", ""), &device)
	if len(device.AgentStates) != 1 || device.AgentStates[0].Rollout != nil {
		t.Errorf("device %+v", device)
	}

	// Upgrading a device's agent: device.security_view and
	// org.manage_devices, and only an agent NeoDesk manages (this one was
	// linked by a person)
	upgrade := "/api/devices/123456789/wazuh/agent/upgrade"
	if res := w.As("operator").Do("POST", upgrade, `{"connection_id":"`+id+`"}`); res.Status != http.StatusForbidden {
		t.Errorf("operator upgrade: %d", res.Status)
	}
	if res := global.Do("POST", upgrade, `{"connection_id":"`+id+`"}`); res.Status != http.StatusForbidden {
		t.Errorf("upgrade without org.manage_devices: %d", res.Status)
	}
	if res := admin.Do("POST", upgrade, `{"connection_id":"wzc_none"}`); res.Status != http.StatusNotFound {
		t.Errorf("unknown connection: %d %s", res.Status, res.Body)
	}
	if res := admin.Do("POST", upgrade, `{"connection_id":"`+id+`"}`); res.Status != http.StatusConflict || !strings.Contains(res.Body, `"agent_not_managed"`) {
		t.Errorf("an agent NeoDesk doesn't manage: %d %s", res.Status, res.Body)
	}
	if got := auditActions(w, "wazuh_agent_upgrade"); len(got) != 0 {
		t.Errorf("a refused upgrade wrote %q", got)
	}
	// Removing and managing: the same permissions; removal only of an
	// agent NeoDesk manages, manage only of a linked one (the device's
	// report is the service's test)
	w.Server.Deps().Wazuh.SetAgentFleet(&installFleet{capable: true})
	if _, err := w.Server.Deps().Store.Exec(t.Context(), `UPDATE peers SET os = 'Linux' WHERE id = '123456789'`); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"remove", "manage"} {
		path := "/api/devices/123456789/wazuh/agent/" + action
		if res := w.As("operator").Do("POST", path, `{"connection_id":"`+id+`"}`); res.Status != http.StatusForbidden {
			t.Errorf("operator %s: %d", action, res.Status)
		}
		if res := global.Do("POST", path, `{"connection_id":"`+id+`"}`); res.Status != http.StatusForbidden {
			t.Errorf("%s without org.manage_devices: %d", action, res.Status)
		}
	}
	if res := admin.Do("POST", "/api/devices/123456789/wazuh/agent/remove", `{"connection_id":"`+id+`"}`); res.Status != http.StatusConflict ||
		!strings.Contains(res.Body, `"agent_not_managed"`) {
		t.Errorf("remove someone else's agent: %d %s", res.Status, res.Body)
	}
	if res := admin.Do("POST", "/api/devices/123456789/wazuh/agent/manage", `{"connection_id":"`+id+`"}`); res.Status != http.StatusConflict ||
		!strings.Contains(res.Body, `"no_linked_agent"`) {
		t.Errorf("manage without a linked agent: %d %s", res.Status, res.Body)
	}
	if got := append(auditActions(w, "wazuh_agent_remove"), auditActions(w, "wazuh_agent_manage")...); len(got) != 0 {
		t.Errorf("refusals wrote %q", got)
	}

	// A connection without the agent sync can't roll out
	var other view
	data(t, admin.Do("POST", base, `{"name":"Other","api_url":"https://wazuh.example.org:55000"}`), &other)
	if res := admin.Do("PATCH", base+"/"+other.ID+"/rollout", `{"enabled":true}`); res.Status != http.StatusConflict ||
		!strings.Contains(res.Body, `"agents_sync_off"`) {
		t.Errorf("without the sync: %d %s", res.Status, res.Body)
	}
}
