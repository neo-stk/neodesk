package wazuh_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
)

// agentWorld is a console with organizations Acme and Globex: device
// 123456789 (pc-one) and PC4 in Acme, PC3 (pc-label-01) in Globex. The
// operator is an admin of Acme, the viewer a member of Globex; the device
// scope of the console comes from device groups and folders, which a test
// adds itself. A Wazuh
// replays 4.14.11's answers: agent 000 (the manager), 001 pc-label-01
// never connected, 002 pc-label-02 connected with the label
// neodesk.device_id=123456789.
func agentWorld(t *testing.T, roles routetest.Overrides) (*routetest.World, string) {
	t.Helper()
	return agentWorldWith(t, roles, nil)
}

// agentWorldWith is agentWorld with the console's configuration changed.
func agentWorldWith(t *testing.T, roles routetest.Overrides, cfg func(*config.Config)) (*routetest.World, string) {
	t.Helper()
	api := routetest.NewAPI()
	devices := map[string]string{"123456789": "pc-one", "PC3": "pc-label-01", "PC4": "pc-four"}
	api.Fallback = func(c routetest.Call) routetest.Reply {
		if c.Target == "/api/peers" || strings.HasPrefix(c.Target, "/api/peers?") {
			// The devices list, in a fixed order
			var peers []string
			for _, id := range []string{"123456789", "PC3", "PC4"} {
				peers = append(peers, `{"id":"`+id+`","hostname":"`+devices[id]+`"}`)
			}
			return routetest.Reply{Status: 200, Body: `{"peers":[` + strings.Join(peers, ",") + `]}`}
		}
		if id, ok := strings.CutPrefix(c.Target, "/api/peers/"); ok {
			if host, known := devices[id]; known {
				return routetest.Reply{Status: 200, Body: `{"id":"` + id + `","hostname":"` + host + `"}`}
			}
		}
		return routetest.Reply{Status: 404, Body: `{"error":"not found"}`}
	}
	db := storetest.Prepare(t, storetest.SQLite(t), storetest.GoServerFirst)
	w := routetest.New(t, routetest.Options{DB: db, API: api, Roles: roles, Config: cfg})
	w.Server.Deps().Integrations.UseGuard(&integrations.Guard{AllowLoopback: true})
	for _, q := range []string{
		`INSERT INTO organizations (id, name, slug) VALUES ('acme', 'Acme', 'acme'), ('globex', 'Globex', 'globex')`,
		`INSERT INTO peers (id, hostname, ip) VALUES ('123456789', 'pc-one', ''), ('PC3', 'pc-label-01', ''), ('PC4', 'pc-four', '')`,
		`INSERT INTO org_devices (org_id, device_id) VALUES ('acme', '123456789'), ('acme', 'PC4'), ('globex', 'PC3')`,
		`INSERT INTO org_users (id, org_id, username, password_hash, role, server_user_id) VALUES ('u1', 'acme', 'e2e_operator', 'x', 'admin', 5), ('u2', 'globex', 'e2e_viewer', 'x', 'user', 6)`,
	} {
		if _, err := db.Exec(context.Background(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	srv := recordedWazuh(t, map[string]string{"GET /agents": "agents_three", "GET /agents/002/config/agent/labels": "agent_labels"})
	body, _ := json.Marshal(map[string]any{"name": "Fernhill", "api_url": srv.URL, "ca_certs": caOf(srv), "api_user": "neodesk", "api_password": "Api-Passw0rd.", "sync": map[string]bool{"agents": true}})
	var made view
	data(t, w.As("super_admin").Do("POST", base, string(body)), &made)
	return w, made.ID
}

func auditActions(w *routetest.World, prefix string) []string {
	var out []string
	for _, row := range w.AuditRows() {
		if strings.HasPrefix(row, prefix) {
			out = append(out, row)
		}
	}
	return out
}

// The agent routes need server.config; a sync stores what Wazuh 4.14.11
// answered, links by the label, suggests by the host name, and each
// person's step writes its audit entry.
func TestAgentRoutes(t *testing.T) {
	w, id := agentWorld(t, nil)
	conn := base + "/" + id
	for _, role := range []string{"viewer", "operator"} {
		for _, req := range [][2]string{{"GET", conn + "/agents"}, {"GET", conn + "/agents/002"}, {"PUT", conn + "/agents/002/link"},
			{"DELETE", conn + "/agents/002/link"}, {"GET", conn + "/suggestions"}, {"POST", conn + "/suggestions/confirm"},
			{"POST", conn + "/suggestions/reject"}, {"POST", conn + "/sync"}, {"GET", conn + "/coverage"}} {
			if res := w.As(role).Do(req[0], req[1], "{}"); res.Status != http.StatusForbidden {
				t.Errorf("%s %s %s: %d", role, req[0], req[1], res.Status)
			}
		}
	}
	admin := w.As("super_admin")
	var res struct {
		Complete  bool `json:"complete"`
		Agents    int  `json:"agent_count"`
		Linked    int  `json:"linked_count"`
		Suggested int  `json:"suggested_count"`
		Requests  int  `json:"request_count"`
	}
	data(t, admin.Do("POST", conn+"/sync", "{}"), &res)
	// the sign-in, the API's root for the version, one page of agents and
	// the labels of the one connected agent; the label is a suggestion,
	// nothing is linked
	if !res.Complete || res.Agents != 3 || res.Linked != 0 || res.Suggested != 2 || res.Requests != 4 {
		t.Errorf("sync: %+v", res)
	}
	var list struct {
		Agents []struct {
			AgentID  string `json:"agent_id"`
			Status   string `json:"status"`
			DeviceID string `json:"device_id"`
			LinkKind string `json:"link_kind"`
			OrgID    string `json:"org_id"`
			Manager  bool   `json:"manager"`
		} `json:"agents"`
		Total int `json:"total_count"`
	}
	data(t, admin.Do("GET", conn+"/agents", ""), &list)
	if list.Total != 3 || !list.Agents[0].Manager || list.Agents[1].Status != "never_connected" || list.Agents[2].DeviceID != "" {
		t.Errorf("agents: %+v", list)
	}
	var initial core.Coverage
	data(t, admin.Do("GET", conn+"/coverage", ""), &initial)
	if initial.ManagerAgentID != "000" || initial.Agents != 3 || initial.AgentsWithoutDevice != 2 {
		t.Errorf("coverage before linking: %+v", initial)
	}
	data(t, admin.Do("GET", conn+"/agents?linked=no", ""), &list)
	if list.Total != 2 || len(list.Agents) != 2 || list.Agents[0].AgentID != "001" || list.Agents[1].AgentID != "002" {
		t.Errorf("agents without a device: %+v", list)
	}
	data(t, admin.Do("GET", conn+"/agents?linked=no&status=never_connected", ""), &list)
	if list.Total != 1 || list.Agents[0].AgentID != "001" {
		t.Errorf("filtered: %+v", list)
	}
	if got := admin.Do("GET", conn+"/agents?status=sleeping", ""); got.Status != http.StatusBadRequest || !strings.Contains(got.Body, "invalid_status") {
		t.Errorf("bad status filter: %d %s", got.Status, got.Body)
	}
	if got := admin.Do("GET", conn+"/agents/999", ""); got.Status != http.StatusNotFound || !strings.Contains(got.Body, "agent_not_found") {
		t.Errorf("unknown agent: %d %s", got.Status, got.Body)
	}
	var sugg struct {
		Suggestions []struct {
			AgentID  string   `json:"agent_id"`
			DeviceID string   `json:"device_id"`
			Reasons  []string `json:"reasons"`
		} `json:"suggestions"`
	}
	data(t, admin.Do("GET", conn+"/suggestions", ""), &sugg)
	// the label first, then the host name
	if len(sugg.Suggestions) != 2 || sugg.Suggestions[0].AgentID != "002" || sugg.Suggestions[0].DeviceID != "123456789" ||
		strings.Join(sugg.Suggestions[0].Reasons, ",") != "label" || sugg.Suggestions[1].AgentID != "001" || sugg.Suggestions[1].DeviceID != "PC3" || strings.Join(sugg.Suggestions[1].Reasons, ",") != "host_name" {
		t.Fatalf("suggestions: %+v", sugg)
	}
	var out struct {
		Outcomes []struct {
			AgentID string `json:"agent_id"`
			Outcome string `json:"outcome"`
		} `json:"outcomes"`
	}
	data(t, admin.Do("POST", conn+"/suggestions/confirm", `{"pairs":[{"agent_id":"001","device_id":"PC3"},{"agent_id":"002","device_id":"PC3"},{"agent_id":"002","device_id":"123456789"}]}`), &out)
	if len(out.Outcomes) != 3 || out.Outcomes[0].Outcome != "confirmed" || out.Outcomes[1].Outcome != "not_found" || out.Outcomes[2].Outcome != "confirmed" {
		t.Errorf("confirm: %+v", out)
	}
	if got := admin.Do("POST", conn+"/suggestions/confirm", `{"pairs":[]}`); got.Status != http.StatusBadRequest {
		t.Errorf("no pairs: %d", got.Status)
	}
	data(t, admin.Do("DELETE", conn+"/agents/001/link", "{}"), nil)
	if got := admin.Do("PUT", conn+"/agents/001/link", `{"device_id":"123456789"}`); got.Status != http.StatusConflict || !strings.Contains(got.Body, "link_conflict") {
		t.Errorf("link to a taken device: %d %s", got.Status, got.Body)
	}
	if got := admin.Do("PUT", conn+"/agents/001/link", `{"device_id":"nope"}`); got.Status != http.StatusBadRequest || !strings.Contains(got.Body, "invalid_device_id") {
		t.Errorf("link to an unknown device: %d %s", got.Status, got.Body)
	}
	// The manager's own agent links to no device, said in the reader's language
	if got := admin.Do("PUT", conn+"/agents/000/link", `{"device_id":"PC3"}`, "Accept-Language", "de"); got.Status != http.StatusConflict ||
		!strings.Contains(got.Body, `"code":"manager_agent"`) || !strings.Contains(got.Body, "Wazuh-Managers") {
		t.Errorf("link the manager's agent: %d %s", got.Status, got.Body)
	}
	data(t, admin.Do("PUT", conn+"/agents/001/link", `{"device_id":"PC3"}`), nil)
	data(t, admin.Do("POST", conn+"/suggestions/reject", `{"pairs":[{"agent_id":"001","device_id":"PC3"}]}`), &out)
	if out.Outcomes[0].Outcome != "not_found" {
		t.Errorf("reject after unlink (the unlink rejected it already): %+v", out)
	}
	var cov struct {
		Devices        int    `json:"device_count"`
		Without        int    `json:"devices_without_agent_count"`
		Agents         int    `json:"agent_count"`
		NeverConnected int    `json:"never_connected_count"`
		ManagerVersion string `json:"manager_version"`
	}
	data(t, admin.Do("GET", conn+"/coverage", ""), &cov)
	if cov.Devices != 3 || cov.Without != 1 || cov.Agents != 3 || cov.NeverConnected != 1 || cov.ManagerVersion != "4.14.11" {
		t.Errorf("coverage: %+v", cov)
	}
	// The bulk confirm wrote one entry per organization: globex's PC3
	// and acme's 123456789
	if rows := auditActions(w, "wazuh_suggestion_confirmed|"); len(rows) != 2 {
		t.Errorf("confirm entries: %v", rows)
	}
	for _, want := range []string{
		"wazuh_agents_synced|" + id + " (Fernhill, ",
		"wazuh_agent_unlinked|" + id + " (Fernhill, ",
		"wazuh_agent_linked|" + id + " (Fernhill, ",
	} {
		if len(auditActions(w, want)) != 1 {
			t.Errorf("audit entry %q: %v", want, w.AuditRows())
		}
	}
	if rows := auditActions(w, "wazuh_suggestion_rejected"); len(rows) != 0 {
		t.Errorf("a reject that rejected nothing wrote %v", rows)
	}
	if row := auditActions(w, "wazuh_agent_linked")[0]; !strings.Contains(row, "agent 001 linked to device PC3") {
		t.Errorf("link entry: %s", row)
	}
}

// The device's own route needs device.security_view and answers only for
// a device the account may see: someone who may not see the device gets
// the same refusal whether an agent is linked to it or not.
func TestDeviceWazuhRouteNeedsThePermissionAndTheDevice(t *testing.T) {
	w, id := agentWorld(t, routetest.Overrides{"viewer": {"device.security_view": true}})
	admin := w.As("super_admin")
	// Acme's two devices are in a folder only the operator may see
	data(t, admin.Do("POST", "/api/folders", `{"name":"Acme","allowed_users":["e2e_operator"]}`), nil)
	for _, dev := range []string{"123456789", "PC4"} {
		data(t, admin.Do("PATCH", "/api/devices/"+dev+"/folder", `{"folder_id":1}`), nil)
	}
	data(t, admin.Do("POST", base+"/"+id+"/sync", "{}"), nil)
	data(t, admin.Do("PUT", base+"/"+id+"/agents/001/link", `{"device_id":"PC3"}`), nil)
	data(t, admin.Do("PUT", base+"/"+id+"/agents/002/link", `{"device_id":"123456789"}`), nil)

	type deviceAgents struct {
		DeviceID string `json:"device_id"`
		Agents   []struct {
			AgentID        string `json:"agent_id"`
			ConnectionName string `json:"connection_name"`
			Status         string `json:"status"`
			Version        string `json:"version"`
			LinkKind       string `json:"link_kind"`
		} `json:"agents"`
	}
	var got deviceAgents
	linkedAnswer := admin.Do("GET", "/api/devices/123456789/wazuh", "")
	checkLinkedDeviceGolden(t, linkedAnswer, id)
	data(t, linkedAnswer, &got)
	if len(got.Agents) != 1 || got.Agents[0].AgentID != "002" || got.Agents[0].ConnectionName != "Fernhill" || got.Agents[0].Status != "active" ||
		got.Agents[0].Version != "4.14.11" || got.Agents[0].LinkKind != "manual" {
		t.Errorf("admin: %+v", got)
	}
	// The operator may see Acme's devices but lacks the permission
	if res := w.As("operator").Do("GET", "/api/devices/123456789/wazuh", ""); res.Status != http.StatusForbidden {
		t.Errorf("operator without the permission: %d %s", res.Status, res.Body)
	}
	viewer := w.As("viewer")
	data(t, viewer.Do("GET", "/api/devices/PC3/wazuh", ""), &got)
	if len(got.Agents) != 1 || got.Agents[0].AgentID != "001" {
		t.Errorf("viewer, own device: %+v", got)
	}
	// Acme's devices: one with an agent, one without; the same answer
	linked := viewer.Do("GET", "/api/devices/123456789/wazuh", "")
	bare := viewer.Do("GET", "/api/devices/PC4/wazuh", "")
	if linked.Status != http.StatusForbidden || linked.Status != bare.Status || linked.Body != bare.Body || strings.Contains(linked.Body, "002") {
		t.Errorf("another organization's devices: %d %s / %d %s", linked.Status, linked.Body, bare.Status, bare.Body)
	}
	if res := admin.Do("GET", "/api/devices/nope/wazuh", ""); res.Status != http.StatusNotFound {
		t.Errorf("unknown device: %d", res.Status)
	}
	if res := w.SignedOut().Do("GET", "/api/devices/PC3/wazuh", ""); res.Status != http.StatusUnauthorized && res.Status != http.StatusForbidden {
		t.Errorf("signed out: %d", res.Status)
	}
}

func checkLinkedDeviceGolden(t *testing.T, res routetest.Answer, connectionID string) {
	t.Helper()
	var got map[string]any
	data(t, res, &got)
	rows, ok := got["agents"].([]any)
	if !ok || len(rows) != 1 {
		t.Fatalf("wanted one linked agent: %+v", got)
	}
	agent := rows[0].(map[string]any)
	if agent["connection_id"] != connectionID || agent["agent_version"] == "" || agent["agent_version"] == nil {
		t.Fatalf("unexpected agent connection or version: %+v", agent)
	}
	agent["connection_id"] = "<connection>"
	agent["agent_version"] = "<agent version>"
	for _, key := range []string{"linked_at", "first_seen_at", "last_seen_at", "label_read_at"} {
		if value, ok := agent[key].(string); !ok || value == "" {
			t.Fatalf("missing timestamp %s: %+v", key, agent)
		}
		agent[key] = "<time>"
	}
	// The next read of the configuration checks is the scheduler's next slot
	if state, ok := agent["state"].(map[string]any); ok {
		if next, ok := state["sca_next_at"].(string); !ok || next == "" {
			t.Fatalf("an agent waiting for its configuration checks names no next read: %+v", state)
		}
		state["sca_next_at"] = "<time>"
	}
	states, ok := got["agent_states"].([]any)
	if !ok || len(states) != 1 || states[0].(map[string]any)["connection_id"] != connectionID {
		t.Fatalf("wanted the agent state of the connection: %+v", got["agent_states"])
	}
	states[0].(map[string]any)["connection_id"] = "<connection>"
	const file = "testdata/device-wazuh-linked.json"
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		raw, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("linked device response differs from %s: %+v", file, got)
	}
}

func TestDeviceWazuhAgentSyncAvailability(t *testing.T) {
	w, id := agentWorld(t, routetest.Overrides{"viewer": {"device.security_view": true}})
	admin := w.As("super_admin")
	data(t, admin.Do("DELETE", base+"/"+id, ""), nil)
	var got struct {
		Enabled bool `json:"agent_sync_enabled"`
	}
	viewer := w.As("viewer")
	data(t, viewer.Do("GET", "/api/devices/PC3/wazuh", ""), &got)
	if got.Enabled {
		t.Fatal("sync enabled without a connection")
	}
	var made view
	data(t, admin.Do("POST", base, `{"name":"Acme","scope":"organization","org_id":"acme","api_url":"https://manager.example","sync":{"agents":true}}`), &made)
	data(t, viewer.Do("GET", "/api/devices/PC3/wazuh", ""), &got)
	if got.Enabled {
		t.Fatal("sync enabled for a device outside the connection's scope")
	}
	data(t, admin.Do("GET", "/api/devices/PC4/wazuh", ""), &got)
	if !got.Enabled {
		t.Fatal("sync disabled for an unlinked device inside the connection's scope")
	}
	data(t, admin.Do("PATCH", base+"/"+made.ID, `{"sync":{"agents":false}}`), nil)
	data(t, admin.Do("GET", "/api/devices/PC4/wazuh", ""), &got)
	if got.Enabled {
		t.Fatal("sync enabled after switching it off")
	}
}

// The device's route is as strict as GET /api/devices/{id}: with an open
// device scope (no private folders) a member of another organization gets
// the same answer from both (the console's device scope doesn't look at
// organizations; a gap of the device routes, not of this one). A link
// shows only while the device stays in the organization the link was made
// for: a device moved with the sync switched off shows no agent at once.
func TestDeviceWazuhRouteFollowsTheDeviceRouteAndTheOrganization(t *testing.T) {
	w, id := agentWorld(t, routetest.Overrides{"viewer": {"device.security_view": true}})
	admin := w.As("super_admin")
	conn := base + "/" + id
	data(t, admin.Do("POST", conn+"/sync", "{}"), nil)
	data(t, admin.Do("PUT", conn+"/agents/002/link", `{"device_id":"123456789"}`), nil)
	data(t, admin.Do("PATCH", conn, `{"sync":{"agents":false}}`), nil)
	viewer := w.As("viewer")
	for _, dev := range []string{"123456789", "PC3", "PC4"} {
		device := viewer.Do("GET", "/api/devices/"+dev, "")
		wazuh := viewer.Do("GET", "/api/devices/"+dev+"/wazuh", "")
		if device.Status != wazuh.Status {
			t.Errorf("device %s: the device route answers %d, the Wazuh route %d", dev, device.Status, wazuh.Status)
		}
	}
	type answer struct {
		Agents []struct {
			AgentID string `json:"agent_id"`
		} `json:"agents"`
	}
	var got answer
	data(t, admin.Do("GET", "/api/devices/123456789/wazuh", ""), &got)
	if len(got.Agents) != 1 || got.Agents[0].AgentID != "002" {
		t.Fatalf("before the move: %+v", got)
	}
	// The device moves to Globex while the sync is off
	if _, err := w.DB.Exec(context.Background(), `UPDATE org_devices SET org_id = 'globex' WHERE device_id = '123456789'`); err != nil {
		t.Fatal(err)
	}
	data(t, admin.Do("GET", "/api/devices/123456789/wazuh", ""), &got)
	if len(got.Agents) != 0 {
		t.Errorf("after the move: %+v", got)
	}
	data(t, viewer.Do("GET", "/api/devices/123456789/wazuh", ""), &got)
	if len(got.Agents) != 0 {
		t.Errorf("Globex sees Acme's agent after the move: %+v", got)
	}
	// The link's audit entry is server-wide: the connection is the
	// server's, so neither the device's organization nor its event target
	// gets the server connection's name (W94)
	var refs int
	if err := w.DB.QueryRow(context.Background(), `SELECT COUNT(*) FROM audit_refs r JOIN audit_log l ON l.chain_seq = r.seq
		WHERE l.action = 'wazuh_agent_linked'`).Scan(&refs); err != nil || refs != 0 {
		t.Errorf("references of the server connection's link entry: %d %v", refs, err)
	}
}

// A connection keeps its device fields on request: the fields list marks
// them, people get 409 kept when they change, delete or write them, and
// releasing them makes them people's again. Each step writes its audit
// entry.
func TestKeptFieldRoutes(t *testing.T) {
	w, id := agentWorld(t, nil)
	conn := base + "/" + id
	admin := w.As("super_admin")
	data(t, admin.Do("POST", conn+"/sync", "{}"), nil)
	if res := w.As("operator").Do("POST", conn+"/fields", "{}"); res.Status != http.StatusForbidden {
		t.Errorf("operator keeps fields: %d", res.Status)
	}
	var kept struct {
		Kept   bool `json:"kept"`
		Fields []struct {
			ID     int64  `json:"id"`
			Key    string `json:"key"`
			KeptBy string `json:"kept_by"`
		} `json:"fields"`
	}
	data(t, admin.Do("POST", conn+"/fields", "{}"), &kept)
	if !kept.Kept || len(kept.Fields) != 3 || kept.Fields[0].Key != "wazuh_agent" || kept.Fields[0].KeptBy != "wazuh:"+id {
		t.Fatalf("kept: %+v", kept)
	}
	list := admin.Do("GET", "/api/device-fields", "")
	if !strings.Contains(list.Body, `"kept_by":"wazuh:`+id+`"`) {
		t.Errorf("the fields list doesn't mark them: %s", list.Body)
	}
	field := strconv.FormatInt(kept.Fields[0].ID, 10)
	for _, req := range [][3]string{
		{"PATCH", "/api/device-fields/" + field, `{"label":"Mine"}`},
		{"DELETE", "/api/device-fields/" + field, "{}"},
		{"PUT", "/api/devices/PC4/fields", `{"values":{"wazuh_agent":"Active"}}`},
	} {
		res := admin.Do(req[0], req[1], req[2])
		if res.Status != http.StatusConflict || !strings.Contains(res.Body, "device_field_kept") {
			t.Errorf("%s %s: %d %s", req[0], req[1], res.Status, res.Body)
		}
	}
	data(t, admin.Do("DELETE", conn+"/fields", "{}"), &kept)
	if kept.Kept || len(kept.Fields) != 0 {
		t.Errorf("after release: %+v", kept)
	}
	if res := admin.Do("PATCH", "/api/device-fields/"+field, `{"label":"Mine"}`); res.Status != http.StatusOK {
		t.Errorf("a released field can't be changed: %d %s", res.Status, res.Body)
	}
	if len(auditActions(w, "wazuh_fields_kept|"+id)) != 1 || len(auditActions(w, "wazuh_fields_released|"+id)) != 1 {
		t.Errorf("audit: %v", w.AuditRows())
	}
}

func TestSelectedWazuhFieldsDiscloseDeviceViewAccess(t *testing.T) {
	w, id := agentWorld(t, nil)
	path := base + "/" + id + "/fields"
	admin := w.As("super_admin")
	var before core.FieldsView
	data(t, admin.Do("GET", path, ""), &before)
	if len(before.Fields) != 0 || strings.Join(before.DeviceViewKeys, ",") != "wazuh_critical_vulnerabilities,wazuh_high_vulnerabilities,wazuh_sca_score,wazuh_serial_number" {
		t.Fatalf("the fields answer must name what a take-up shows to device viewers: %+v", before)
	}
	var defaults core.FieldsView
	data(t, admin.Do("POST", path, "{}"), &defaults)
	if len(defaults.Fields) != 3 || len(defaults.DeviceViewKeys) != 0 {
		t.Fatalf("default take-up: %+v", defaults)
	}
	var selected core.FieldsView
	data(t, admin.Do("POST", path, `{"keys":["wazuh_sca_score","wazuh_serial_number","wazuh_critical_vulnerabilities","wazuh_high_vulnerabilities"]}`), &selected)
	if len(selected.Fields) != 7 || strings.Join(selected.DeviceViewKeys, ",") != "wazuh_critical_vulnerabilities,wazuh_high_vulnerabilities,wazuh_sca_score,wazuh_serial_number" {
		t.Fatalf("selected fields disclosure: %+v", selected)
	}
}

func TestWazuhReviewVersions(t *testing.T) {
	w, id := agentWorld(t, nil)
	conn := base + "/" + id
	admin := w.As("super_admin")
	data(t, admin.Do("POST", conn+"/sync", "{}"), nil)
	version := func(agent string) string {
		t.Helper()
		var row struct {
			Version string `json:"agent_version"`
		}
		data(t, admin.Do("GET", conn+"/agents/"+agent, ""), &row)
		if row.Version == "" {
			t.Fatal("agent has no version")
		}
		return row.Version
	}
	stale := func(t *testing.T, res routetest.Answer) {
		t.Helper()
		if res.Status != http.StatusConflict || !strings.Contains(res.Body, `"code":"wazuh_review_changed"`) {
			t.Fatalf("wanted stale review conflict: %d %s", res.Status, res.Body)
		}
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := w.DB.Exec(t.Context(), statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("unlink after relink", func(t *testing.T) {
		path := conn + "/agents/002/link"
		data(t, admin.Do("PUT", path, `{"device_id":"123456789"}`), nil)
		opened := version("002")
		data(t, admin.Do("DELETE", path, ""), nil)
		data(t, admin.Do("PUT", path, `{"device_id":"PC4"}`), nil)
		stale(t, admin.Do("DELETE", path+"?agent_version="+url.QueryEscape(opened), ""))
		var row struct {
			Device string `json:"device_id"`
		}
		data(t, admin.Do("GET", conn+"/agents/002", ""), &row)
		if row.Device != "PC4" {
			t.Fatalf("new link was changed: %+v", row)
		}
	})
	t.Run("link after id reuse", func(t *testing.T) {
		opened := version("001")
		// A new registration at the same id has a new row key and starts at revision 1.
		exec(`UPDATE wazuh_agents SET row_key = 'new-registration', rev = 1 WHERE connection_id = ? AND agent_id = '001'`, id)
		body, _ := json.Marshal(map[string]string{"device_id": "PC3", "agent_version": opened})
		stale(t, admin.Do("PUT", conn+"/agents/001/link", string(body)))
	})
	t.Run("decide after suggestion rebuilt", func(t *testing.T) {
		var page struct {
			Suggestions []core.Pair `json:"suggestions"`
		}
		data(t, admin.Do("GET", conn+"/suggestions?device_id=PC3", ""), &page)
		if len(page.Suggestions) != 1 || page.Suggestions[0].SuggestionVersion == "" {
			t.Fatalf("suggestions: %+v", page)
		}
		// Remove and rebuild the same pair with the same evidence.
		exec(`DELETE FROM wazuh_link_suggestions WHERE connection_id = ? AND device_id = 'PC3'`, id)
		data(t, admin.Do("POST", conn+"/sync", "{}"), nil)
		var fresh struct {
			Suggestions []core.Pair `json:"suggestions"`
		}
		data(t, admin.Do("GET", conn+"/suggestions?device_id=PC3", ""), &fresh)
		if len(fresh.Suggestions) != 1 || fresh.Suggestions[0].AgentVersion != page.Suggestions[0].AgentVersion {
			t.Fatalf("rebuilt suggestion should have the same agent: %+v / %+v", page, fresh)
		}
		body, _ := json.Marshal(map[string][]core.Pair{"pairs": page.Suggestions})
		for _, verb := range []string{"confirm", "reject"} {
			stale(t, admin.Do("POST", conn+"/suggestions/"+verb, string(body)))
		}
		body, _ = json.Marshal(map[string][]core.Pair{"pairs": fresh.Suggestions})
		data(t, admin.Do("POST", conn+"/suggestions/confirm", string(body)), nil)
	})
}

func TestWazuhSuggestionsFollowCurrentScope(t *testing.T) {
	w, id := agentWorld(t, nil)
	conn := base + "/" + id
	admin := w.As("super_admin")
	data(t, admin.Do("POST", conn+"/sync", "{}"), nil)
	var page core.SuggestionList
	data(t, admin.Do("GET", conn+"/suggestions?device_id=123456789&limit=1", ""), &page)
	if page.Total != 1 || len(page.Suggestions) != 1 || page.Suggestions[0].DeviceID != "123456789" {
		t.Fatalf("device filter: %+v", page)
	}
	// A move outside Acme can leave a legacy suggestion. The two read
	// paths must apply the current scope even when that row is present.
	for _, q := range []string{
		`UPDATE wazuh_connections SET scope = 'organization', org_id = 'acme'`,
		`UPDATE org_devices SET org_id = 'globex' WHERE device_id = '123456789'`,
	} {
		if _, err := w.DB.Exec(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	data(t, admin.Do("GET", conn+"/suggestions", ""), &page)
	if page.Total != 0 || len(page.Suggestions) != 0 {
		t.Errorf("suggestion outside current scope: %+v", page)
	}
	var coverage core.Coverage
	data(t, admin.Do("GET", conn+"/coverage", ""), &coverage)
	if coverage.SuggestionsOpen != 0 {
		t.Errorf("coverage counted out-of-scope suggestions: %d", coverage.SuggestionsOpen)
	}
}

func TestWazuhKeepsFieldsAtomically(t *testing.T) {
	w, id := agentWorld(t, nil)
	admin := w.As("super_admin")
	conn := base + "/" + id
	if got := admin.Do("POST", "/api/device-fields", `{"key":"wazuh_agent_version","label":"Wrong type","type":"number"}`); got.Status != http.StatusCreated {
		t.Fatalf("creating field: %d %s", got.Status, got.Body)
	}
	got := admin.Do("POST", conn+"/fields", "{}")
	if got.Status != http.StatusConflict || !strings.Contains(got.Body, `"key":"wazuh_agent_version"`) ||
		!strings.Contains(got.Body, `"reason":"kept_misfit"`) {
		t.Errorf("wanted refusal for the incompatible version field: %d %s", got.Status, got.Body)
	}
	var fields core.FieldsView
	data(t, admin.Do("GET", conn+"/fields", ""), &fields)
	if fields.Kept || len(fields.Fields) != 0 {
		t.Errorf("the first field was kept after refusing the second: %+v", fields)
	}
}
