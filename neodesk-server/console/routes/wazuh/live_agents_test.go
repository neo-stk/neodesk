package wazuh_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
)

// The agent sync against a real manager (.github/test-wazuh/up.sh start
// <version> <dir> --agent): the manager's own agent 000, a real agent
// that carries the label neodesk.device_id, and an agent registered
// through the API that never connected (an agent's labels come from the
// agent itself, so a registered agent can't carry one). The sync stores
// them with their fields and links nothing by itself: the label is the
// strongest suggestion (W60), a person confirms it through the route and
// the link is made. The device's route then answers the agent to an
// account with device.security_view and refuses one without. A second
// connection narrowed to a Wazuh group reads only that group's agent. The
// requests one sync costs are logged and checked.
func TestLiveAgents(t *testing.T) {
	env := liveWazuh(t)
	version, ok := core.ParseVersion(env["WAZUH_VERSION"])
	if !ok {
		t.Fatalf("WAZUH_VERSION %q", env["WAZUH_VERSION"])
	}
	if env["WAZUH_AGENT_NAME"] == "" {
		t.Fatal("the fixture has no agent: start it with up.sh start <version> <dir> --agent")
	}
	labelled, never := env["WAZUH_AGENT_DEVICE_ID"], "990000002"
	db := storetest.Prepare(t, storetest.SQLite(t), storetest.GoServerFirst)
	if _, err := db.Exec(context.Background(), `INSERT INTO peers (id, hostname, ip) VALUES ('`+labelled+`', 'pc-labelled', ''), ('`+never+`', 'nd-never-01', '')`); err != nil {
		t.Fatal(err)
	}
	// The console reads devices from the API server: it knows these two
	api := routetest.NewAPI()
	api.Fallback = func(c routetest.Call) routetest.Reply {
		if id, ok := strings.CutPrefix(c.Target, "/api/peers/"); ok && (id == labelled || id == never) {
			return routetest.Reply{Status: 200, Body: `{"id":"` + id + `","hostname":"h"}`}
		}
		return routetest.Reply{Status: 404, Body: `{"error":"not found"}`}
	}
	w := routetest.New(t, routetest.Options{DB: db, API: api})
	a := w.As("admin")
	wz := newAdmin(t, env)
	// An agent registered through the API that never connects
	wz.api("POST", "/agents", map[string]string{"name": "nd-never-01"})

	connect := func(name, group string) string {
		t.Helper()
		body, _ := json.Marshal(map[string]any{"name": name, "api_url": env["WAZUH_API_URL"], "indexer_url": env["WAZUH_INDEXER_URL"],
			"ca_certs": env["CA"], "agent_group": group, "sync": map[string]bool{"agents": true}})
		var made struct {
			ID string `json:"id"`
		}
		data(t, a.Do("POST", base, string(body)), &made)
		login, _ := json.Marshal(map[string]string{
			"api_user": env["WAZUH_API_ADMIN_USER"], "api_password": env["WAZUH_API_ADMIN_PASSWORD"],
			"indexer_user": env["WAZUH_INDEXER_ADMIN_USER"], "indexer_password": env["WAZUH_INDEXER_ADMIN_PASSWORD"],
		})
		var setup core.SetupResult
		data(t, a.Do("POST", base+"/"+made.ID+"/setup", string(login)), &setup)
		if !setup.OK {
			t.Fatalf("setup: %s", setup.Error)
		}
		return base + "/" + made.ID
	}
	// Right after the setup Wazuh can answer with the old permissions for
	// a moment (seen in CI): sync until the list and the label read work,
	// for at most a minute
	syncUntil := func(conn string, done func(core.SyncResult) bool) core.SyncResult {
		t.Helper()
		var res core.SyncResult
		deadline := time.Now().Add(time.Minute)
		for {
			res = core.SyncResult{}
			data(t, a.Do("POST", conn+"/sync", "{}"), &res)
			if (res.Error == "" && done(res)) || time.Now().After(deadline) {
				return res
			}
			time.Sleep(3 * time.Second)
		}
	}

	// The agent registered above makes the manager read its keys again, which
	// can cut the live agent's connection for a moment. NeoDesk asks an agent
	// that didn't answer in time again after an hour only, and a new
	// connection asks at once
	var conn string
	var res core.SyncResult
	for try := 1; ; try++ {
		waitForAgentAnswer(t, env)
		conn = connect("Agents "+version.String(), "")
		res = syncUntil(conn, func(r core.SyncResult) bool { return r.Complete && r.LabelsRead+r.LabelsLeft == 1 })
		if res.LabelsLeft == 0 || try == 3 {
			break
		}
		t.Logf("connecting again: %v", res.Notes)
		data(t, a.Do("DELETE", conn, "{}"), nil)
	}
	t.Logf("Wazuh %s: one sync read %d agents and %d labels with %d HTTP requests in %d ms", version, res.Agents, res.LabelsRead, res.Requests, res.DurationMS)
	if res.Error != "" || !res.Complete || res.Agents != 3 || res.Total != 3 || res.LabelsRead != 1 || res.Hidden != 0 || res.Linked != 0 {
		t.Fatalf("sync: %+v", res)
	}
	// The sign-in (unless an earlier try left a token), the API's root
	// for the version, one page of agents, two manager identity requests
	// and one label read. Wazuh ends the tokens of a user whose roles
	// changed, and does so some time after the setup changed them (4.10.5):
	// a request it then answers with 401 goes out again after a new
	// sign-in, two requests more, once for each request at most
	const reads = 5
	if res.Requests < reads || res.Requests > 1+reads+2*reads {
		t.Errorf("the sync sent %d requests, want %d for what it reads, a sign-in and at most one renewed sign-in each", res.Requests, reads)
	}

	var list struct {
		Agents []core.AgentView `json:"agents"`
	}
	data(t, a.Do("GET", conn+"/agents", ""), &list)
	byName := map[string]core.AgentView{}
	for _, ag := range list.Agents {
		byName[ag.Name] = ag
		if ag.Manager {
			byName["manager"] = ag
		}
	}
	m := byName["manager"]
	if m.AgentID != "000" || m.Status != "active" || m.Version != version.String() || m.LastKeepAliveAt != 0 || m.OS.Platform == "" {
		t.Errorf("manager's agent: %+v", m)
	}
	live := byName[env["WAZUH_AGENT_NAME"]]
	if live.Status != "active" || live.Version != version.String() || live.IP != env["WAZUH_AGENT_IP"] || live.OS.Platform == "" ||
		live.LastKeepAliveAt == 0 || live.RegisteredAt == 0 || live.Node == "" || strings.Join(live.Groups, ",") != "default" ||
		live.LabelDeviceID != labelled || live.DeviceID != "" || live.HiddenCount != 0 || live.Outdated {
		t.Errorf("the labelled agent: %+v", live)
	}
	nc := byName["nd-never-01"]
	if nc.Status != "never_connected" || nc.IP != "any" || nc.Version != "" || nc.LastKeepAliveAt != 0 || nc.DeviceID != "" || nc.HiddenCount != 0 {
		t.Errorf("the never-connected agent: %+v", nc)
	}

	// The label is a suggestion, the strongest one; the never-connected
	// agent's name suggests the other device
	var sugg struct {
		Suggestions []core.SuggestionView `json:"suggestions"`
	}
	data(t, a.Do("GET", conn+"/suggestions", ""), &sugg)
	if len(sugg.Suggestions) != 2 || sugg.Suggestions[0].AgentID != live.AgentID || sugg.Suggestions[0].DeviceID != labelled ||
		strings.Join(sugg.Suggestions[0].Reasons, ",") != core.ReasonLabel || sugg.Suggestions[1].AgentID != nc.AgentID ||
		sugg.Suggestions[1].DeviceID != never || strings.Join(sugg.Suggestions[1].Reasons, ",") != core.ReasonHostName {
		t.Fatalf("suggestions: %+v", sugg.Suggestions)
	}
	var out struct {
		Outcomes []core.Outcome `json:"outcomes"`
	}
	data(t, a.Do("POST", conn+"/suggestions/confirm", `{"pairs":[{"agent_id":"`+live.AgentID+`","device_id":"`+labelled+`"}]}`), &out)
	if len(out.Outcomes) != 1 || out.Outcomes[0].Outcome != "confirmed" {
		t.Fatalf("confirm: %+v", out)
	}
	var one core.AgentView
	data(t, a.Do("GET", conn+"/agents/"+live.AgentID, ""), &one)
	if one.DeviceID != labelled || one.LinkKind != core.LinkConfirmed {
		t.Errorf("the confirmed agent: %+v", one)
	}

	// The device's route: the agent for an account with
	// device.security_view (the admin), nothing for one without (the
	// operator holds device.view only)
	var dev struct {
		DeviceID string `json:"device_id"`
		Agents   []struct {
			AgentID string `json:"agent_id"`
			Name    string `json:"name"`
			Status  string `json:"status"`
			Version string `json:"version"`
		} `json:"agents"`
	}
	data(t, a.Do("GET", "/api/devices/"+labelled+"/wazuh", ""), &dev)
	if len(dev.Agents) != 1 || dev.Agents[0].AgentID != live.AgentID || dev.Agents[0].Name != env["WAZUH_AGENT_NAME"] ||
		dev.Agents[0].Status != "active" || dev.Agents[0].Version != version.String() {
		t.Errorf("the device's agent: %+v", dev)
	}
	if got := w.As("operator").Do("GET", "/api/devices/"+labelled+"/wazuh", ""); got.Status != http.StatusForbidden || strings.Contains(got.Body, live.AgentID) {
		t.Errorf("without device.security_view: %d %s", got.Status, got.Body)
	}

	liveActiveResponse(t, w, labelled, version)

	var cov core.Coverage
	data(t, a.Do("GET", conn+"/coverage", ""), &cov)
	if cov.Devices != 2 || cov.DevicesWithoutAgent != 1 || cov.Agents != 3 || cov.AgentsWithoutDevice != 1 || cov.Active != 2 ||
		cov.NeverConnected != 1 || cov.Disconnected != 0 || cov.Outdated != 0 || cov.ManagerVersion != version.String() || !cov.LastSyncComplete {
		t.Errorf("coverage: %+v", cov)
	}

	// The second sync reads no labels: nothing changed, the token is kept
	// (the API's root, the agents and the two identity requests). A token
	// Wazuh ended just then costs a sign-in and a repeated request, so the
	// count is that of a sync that kept its token: one of three does
	for range 3 {
		res = core.SyncResult{}
		data(t, a.Do("POST", conn+"/sync", "{}"), &res)
		if res.Requests <= 4 {
			break
		}
		t.Logf("Wazuh %s: a second sync sent %d HTTP requests, syncing again", version, res.Requests)
	}
	t.Logf("Wazuh %s: a second sync sent %d HTTP requests", version, res.Requests)
	if res.Requests != 4 || res.LabelsRead != 0 || !res.Complete || res.Linked != 0 {
		t.Errorf("second sync: %+v", res)
	}

	// A connection narrowed to a group reads that group's agents only:
	// the live agent goes into the group, the never-connected one stays out
	wz.api("POST", "/groups", map[string]string{"group_id": "nd-live-group"})
	wz.api("PUT", "/agents/"+live.AgentID+"/group/nd-live-group", nil)
	grouped := connect("Group "+version.String(), "nd-live-group")
	res = syncUntil(grouped, func(r core.SyncResult) bool { return r.Complete && r.Agents == 1 })
	t.Logf("Wazuh %s: a sync of the group read %d agents with %d HTTP requests", version, res.Agents, res.Requests)
	if res.Error != "" || !res.Complete || res.Agents != 1 || res.Total != 1 {
		t.Fatalf("group sync: %+v", res)
	}
	data(t, a.Do("GET", grouped+"/agents", ""), &list)
	if len(list.Agents) != 1 || list.Agents[0].AgentID != live.AgentID {
		t.Errorf("the group's agents: %+v", list.Agents)
	}

	// An organization's connection: its setup makes a user whose role
	// acts on the agents of its group (neodesk-acme) only, the test
	// passes against that user, and the sync reads that group. The
	// server's connections leave the manager first: an organization's
	// connection doesn't share one with them.
	for _, c := range []string{conn, grouped} {
		data(t, a.Do("DELETE", c, "{}"), nil)
	}
	for _, q := range []string{`INSERT INTO organizations (id, name, slug) VALUES ('acme', 'Acme', 'acme')`,
		`INSERT INTO org_devices (org_id, device_id) VALUES ('acme', '` + labelled + `')`} {
		if _, err := db.Exec(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	wz.api("POST", "/groups", map[string]string{"group_id": "neodesk-acme"})
	wz.api("PUT", "/agents/"+live.AgentID+"/group/neodesk-acme", nil)
	body, _ := json.Marshal(map[string]any{"name": "Acme " + version.String(), "scope": "organization", "org_id": "acme",
		"api_url": env["WAZUH_API_URL"], "ca_certs": env["CA"], "sync": map[string]bool{"agents": true}})
	var made struct {
		ID         string `json:"id"`
		AgentGroup string `json:"agent_group"`
	}
	data(t, a.Do("POST", base, string(body)), &made)
	if made.AgentGroup != "neodesk-acme" {
		t.Fatalf("Acme's connection reads %q", made.AgentGroup)
	}
	acme := base + "/" + made.ID
	login, _ := json.Marshal(map[string]string{"api_user": env["WAZUH_API_ADMIN_USER"], "api_password": env["WAZUH_API_ADMIN_PASSWORD"]})
	var setup core.SetupResult
	data(t, a.Do("POST", acme+"/setup", string(login)), &setup)
	if !setup.OK {
		t.Fatalf("Acme's setup: %s", setup.Error)
	}
	c, err := w.Server.Deps().Wazuh.Connection(t.Context(), made.ID)
	if err != nil {
		t.Fatal(err)
	}
	var policies struct {
		Data struct {
			Items []item `json:"affected_items"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wz.api("GET", "/security/policies?limit=500", nil), &policies)
	granted := map[string]bool{}
	for _, p := range policies.Data.Items {
		if strings.HasPrefix(p.Name, c.APIUser+"-") {
			for _, act := range p.Policy.Actions {
				for _, r := range p.Policy.Resources {
					granted[act+" on "+r] = true
				}
			}
		}
	}
	for _, want := range []string{"agent:read on agent:group:neodesk-acme", "agent:upgrade on agent:group:neodesk-acme",
		"group:read on group:id:neodesk-acme"} {
		if !granted[want] {
			t.Errorf("Acme's role in Wazuh lacks %s", want)
		}
	}
	for g := range granted {
		if strings.HasSuffix(g, " on agent:id:*") || strings.HasSuffix(g, " on group:id:*") {
			t.Errorf("Acme's role in Wazuh acts on every agent or group: %s", g)
		}
	}
	// The test against the narrowed user: every permission it checks is
	// there, on the group, and the role is no wider
	// Right after the setup Wazuh can answer with the old permissions, or
	// not let the new user in, for a moment: ask again until every
	// permission stage has an answer and none is missing
	settled := func(res liveResult) bool {
		states, _ := stageStates(res)
		for k, v := range states {
			if strings.HasPrefix(k, "api.permission ") && v != "ok" {
				return false
			}
		}
		return len(res.Missing) == 0 && states["api.login"] == "ok"
	}
	deadline := time.Now().Add(time.Minute)
	var tested liveResult
	for {
		tested = liveResult{}
		data(t, a.Do("POST", acme+"/test", "{}"), &tested)
		if settled(tested) || time.Now().After(deadline) {
			break
		}
		time.Sleep(2 * time.Second)
	}
	states, _ := stageStates(tested)
	onGroup := 0
	for k, v := range states {
		if strings.HasPrefix(k, "api.permission ") && v != "ok" {
			t.Errorf("Acme's test: %s is %s", k, v)
		}
		if strings.HasPrefix(k, "api.permission ") && strings.HasSuffix(k, " on agent:group:neodesk-acme") {
			onGroup++
		}
	}
	if onGroup < 5 || states["api.role_scope"] != "ok" || len(tested.Missing) != 0 {
		t.Errorf("Acme's test on %s: %d permissions on the group, role scope %q, missing %v", version, onGroup, states["api.role_scope"], tested.Missing)
	}
	res = syncUntil(acme, func(r core.SyncResult) bool { return r.Complete && r.Agents == 1 })
	if res.Error != "" || !res.Complete || res.Agents != 1 {
		t.Fatalf("Acme's sync: %+v", res)
	}
	data(t, a.Do("GET", acme+"/agents", ""), &list)
	if len(list.Agents) != 1 || list.Agents[0].AgentID != live.AgentID {
		t.Errorf("Acme's agents: %+v", list.Agents)
	}

	// What Wazuh answers the narrowed role right after it registered an
	// agent (W100): the agent is in no group yet, the role can't read it,
	// and moving it into Acme's group is refused until its first
	// connection (TestLiveAgentInstall's organization step does the rest).
	// Done as the setup's user, whose password the test sets for this
	// last step.
	var users struct {
		Data struct {
			Items []item `json:"affected_items"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wz.api("GET", "/security/users?limit=500", nil), &users)
	uid := 0
	for _, u := range users.Data.Items {
		if u.Username == c.APIUser {
			uid = u.ID
		}
	}
	if uid == 0 {
		t.Fatalf("the setup's user %s is not in Wazuh", c.APIUser)
	}
	const narrowPassword = "Nd-Live-Narrow-7x!"
	wz.api("PUT", fmt.Sprintf("/security/users/%d", uid), map[string]string{"password": narrowPassword})
	as := func(method, path string, body any, token string) (int, []byte) {
		var rd io.Reader
		if body != nil {
			raw, _ := json.Marshal(body)
			rd = bytes.NewReader(raw)
		}
		req, _ := http.NewRequest(method, env["WAZUH_API_URL"]+path, rd)
		req.Header.Set("Content-Type", "application/json")
		if token == "" {
			req.SetBasicAuth(c.APIUser, narrowPassword)
		} else {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := wz.http.Do(req)
		if err != nil {
			t.Fatalf("%s %s: no answer", method, path)
		}
		defer res.Body.Close()
		out, _ := io.ReadAll(res.Body)
		return res.StatusCode, out
	}
	// Wazuh revokes the tokens of a user whose password changed, also one
	// issued within the same second: sign in again until a token works
	var token string
	var status int
	var got []byte
	for deadline := time.Now().Add(30 * time.Second); ; {
		time.Sleep(2 * time.Second)
		st, out := as("POST", "/security/user/authenticate", nil, "")
		var tok struct {
			Data struct{ Token string } `json:"data"`
		}
		_ = json.Unmarshal(out, &tok)
		if token = tok.Data.Token; st == 200 && token != "" {
			if status, got = as("POST", "/agents", map[string]string{"name": "nd-org-new-01"}, token); status != http.StatusUnauthorized {
				break
			}
		}
		if time.Now().After(deadline) {
			break
		}
	}
	if token == "" {
		t.Fatal("the narrowed user can't sign in")
	}
	var made2 struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(got, &made2)
	if status != 200 || made2.Data.ID == "" {
		t.Fatalf("the narrowed role registers an agent: status %d", status)
	}
	// In no group, and not the role's to read
	var groups struct {
		Data struct {
			Items []struct {
				Group []string `json:"group"`
			} `json:"affected_items"`
		} `json:"data"`
	}
	// The manager can answer the read before the agent's row is there
	// (4.14.11, #1093): wait for it, a missing row after that is a failure
	for end := time.Now().Add(30 * time.Second); ; time.Sleep(time.Second) {
		groups.Data.Items = nil
		_ = json.Unmarshal(wz.api("GET", "/agents?agents_list="+made2.Data.ID+"&select=group", nil), &groups)
		if len(groups.Data.Items) != 0 || time.Now().After(end) {
			break
		}
	}
	if len(groups.Data.Items) != 1 || len(groups.Data.Items[0].Group) != 0 {
		t.Errorf("the new agent's groups after POST /agents (waited up to 30 s for its row): %+v", groups.Data.Items)
	}
	readStatus, read := as("GET", "/agents?agents_list="+made2.Data.ID, nil, token)
	var readBack struct {
		Data struct {
			Total int `json:"total_affected_items"`
		} `json:"data"`
	}
	_ = json.Unmarshal(read, &readBack)
	t.Logf("Wazuh %s: the narrowed role reads the new agent back: status %d, %d agents", version, readStatus, readBack.Data.Total)
	if readBack.Data.Total != 0 {
		t.Errorf("the narrowed role reads an agent that is in no group: status %d", readStatus)
	}
	status, got = as("PUT", "/agents/"+made2.Data.ID+"/group/neodesk-acme", nil, token)
	var answer struct {
		Error  int    `json:"error"`
		Title  string `json:"title"`
		Detail string `json:"detail"`
	}
	_ = json.Unmarshal(got, &answer)
	t.Logf("Wazuh %s: the narrowed role puts the new agent into its group: status %d, error %d, %s %s", version, status, answer.Error, answer.Title, answer.Detail)
	if status != http.StatusForbidden || answer.Error != 4000 || !strings.Contains(answer.Detail, "agent:id") {
		t.Errorf("Wazuh's answer to moving an agent of no group changed: status %d, error %d, %s", status, answer.Error, answer.Detail)
	}
	wz.api("DELETE", "/agents?agents_list="+made2.Data.ID+"&status=all&older_than=0s", nil)
}
