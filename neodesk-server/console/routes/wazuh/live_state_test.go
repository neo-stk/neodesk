package wazuh_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
)

// waitForAgentAnswer waits until the fixture's agent answers a question
// Wazuh hands on to it. The tests before remove agents, and a manager that
// reads its keys again can cut the connection of the others: Wazuh still
// lists such an agent as active, but each question to it holds the whole
// API up for a minute (error 3021).
func waitForAgentAnswer(t *testing.T, env map[string]string) {
	t.Helper()
	wz := newAdmin(t, env)
	began := time.Now()
	for {
		var list struct {
			Data struct {
				Items []struct {
					ID string `json:"id"`
				} `json:"affected_items"`
			} `json:"data"`
		}
		status, body := wz.tryAPI("GET", "/agents?name="+env["WAZUH_AGENT_NAME"]+"&select=id")
		_ = json.Unmarshal(body, &list)
		if len(list.Data.Items) == 1 {
			if status, body = wz.tryAPI("GET", "/agents/"+list.Data.Items[0].ID+"/config/agent/labels"); status == http.StatusOK {
				t.Logf("the agent answers after %.0f s", time.Since(began).Seconds())
				return
			}
		}
		if time.Since(began) > 3*time.Minute {
			t.Fatalf("agent %s doesn't answer: %d %s", env["WAZUH_AGENT_NAME"], status, body)
		}
		time.Sleep(2 * time.Second)
	}
}

func TestLiveDeviceState(t *testing.T) {
	env := liveWazuh(t)
	version, ok := core.ParseVersion(env["WAZUH_VERSION"])
	if !ok || env["WAZUH_STATE_FIXTURE"] != "1" {
		t.Fatal("start the fixture with --agent --state")
	}
	waitForAgentAnswer(t, env)
	checkLiveStateMappings(t, env, version)
	db := storetest.Prepare(t, storetest.SQLite(t), storetest.GoServerFirst)
	id := env["WAZUH_AGENT_DEVICE_ID"]
	if _, err := db.Exec(t.Context(), `INSERT INTO peers (id, hostname) VALUES (?, ?)`, id, env["WAZUH_AGENT_NAME"]); err != nil {
		t.Fatal(err)
	}
	api := routetest.NewAPI()
	api.Fallback = func(c routetest.Call) routetest.Reply {
		if c.Target == "/api/peers/"+id {
			return routetest.Reply{Status: http.StatusOK, Body: fmt.Sprintf(`{"id":%q,"hostname":"state-fixture"}`, id)}
		}
		if c.Target == "/api/peers/"+neverDevice {
			return routetest.Reply{Status: http.StatusOK, Body: fmt.Sprintf(`{"id":%q,"hostname":"nd-live-never"}`, neverDevice)}
		}
		return routetest.Reply{Status: http.StatusNotFound, Body: `{"error":"not found"}`}
	}
	w := routetest.New(t, routetest.Options{DB: db, API: api})
	a := w.As("admin")
	body, _ := json.Marshal(map[string]any{"name": "Device state " + version.String(), "api_url": env["WAZUH_API_URL"],
		"indexer_url": env["WAZUH_INDEXER_URL"], "ca_certs": env["CA"], "sync": map[string]bool{"agents": true}})
	var made struct {
		ID string `json:"id"`
	}
	data(t, a.Do("POST", base, string(body)), &made)
	conn := base + "/" + made.ID
	login, _ := json.Marshal(map[string]string{"api_user": env["WAZUH_API_ADMIN_USER"], "api_password": env["WAZUH_API_ADMIN_PASSWORD"],
		"indexer_user": env["WAZUH_INDEXER_ADMIN_USER"], "indexer_password": env["WAZUH_INDEXER_ADMIN_PASSWORD"]})
	var setup core.SetupResult
	data(t, a.Do("POST", conn+"/setup", string(login)), &setup)
	if !setup.OK {
		t.Fatalf("setup: %s", setup.Error)
	}
	wait := func(what string, timeout time.Duration, check func() bool) {
		t.Helper()
		end := time.Now().Add(timeout)
		for !check() {
			if time.Now().After(end) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(time.Second)
		}
	}
	var connSync core.SyncResult
	wait("agent sync", time.Minute, func() bool {
		data(t, a.Do("POST", conn+"/sync", "{}"), &connSync)
		if connSync.Error != "" {
			t.Logf("agent sync after %d ms: %s", connSync.DurationMS, connSync.Error)
		}
		return connSync.Complete && connSync.Error == ""
	})
	var list struct {
		Agents []core.AgentView `json:"agents"`
	}
	data(t, a.Do("GET", conn+"/agents", ""), &list)
	var ag core.AgentView
	for _, agent := range list.Agents {
		if agent.Name == env["WAZUH_AGENT_NAME"] {
			ag = agent
		}
	}
	if ag.AgentID == "" || ag.RegisteredAt == 0 {
		t.Fatal("agent registration is missing")
	}
	data(t, a.Do("PUT", conn+"/agents/"+ag.AgentID+"/link", fmt.Sprintf(`{"device_id":%q}`, id)), &ag)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Server.Deps().Wazuh.RunDeviceState(ctx)
	}()
	t.Cleanup(func() { cancel(); <-done })

	path := "/api/devices/" + id + "/wazuh"
	var device struct {
		Agents []core.DeviceAgent `json:"agents"`
	}
	snapshot := func() *core.DeviceState {
		t.Helper()
		data(t, a.Do("GET", path, ""), &device)
		if len(device.Agents) != 1 || device.Agents[0].State == nil {
			t.Fatal("the linked agent has no device state")
		}
		return device.Agents[0].State
	}
	var detail struct {
		StateSync map[string]core.StateSyncView `json:"state_sync"`
	}
	var st *core.DeviceState
	wait("device state", 60*time.Second, func() bool {
		st = snapshot()
		data(t, a.Do("GET", conn, ""), &detail)
		if st.Vulnerabilities != nil && st.SCA != nil && st.InventoryState != "awaiting_sync" &&
			detail.StateSync[core.SyncVulnerabilities].LastCompleteRound != 0 && detail.StateSync[core.SyncSCA].LastCompleteRound != 0 {
			return st.InventoryState != "available" || detail.StateSync[core.SyncInventory].LastCompleteRound != 0
		}
		for kind, stage := range detail.StateSync {
			if stage.LastError != "" {
				t.Fatalf("%s sync: %+v", kind, stage)
			}
		}
		return false
	})
	v := st.Vulnerabilities
	if v.Critical != 1 || v.High != 0 || v.Medium != 0 || v.Low != 0 || v.Worst == nil || v.Worst.ID != "CVE-2099-0001" ||
		v.Worst.Severity != "critical" || math.Abs(v.Worst.Score-9.8) > 0.001 || v.Detected == 0 {
		t.Fatalf("vulnerability summary: %+v", v)
	}
	if st.SCA.Score == nil || st.SCA.ScannedAt == 0 || len(st.SCA.Policies) == 0 || st.SCA.Policies[0].Pass+st.SCA.Policies[0].Fail == 0 {
		t.Fatalf("SCA had no real scanned policy: %+v", st.SCA)
	}
	score := 100.0
	for _, policy := range st.SCA.Policies {
		score = min(score, policy.Score)
	}
	if *st.SCA.Score != score {
		t.Fatalf("SCA device score %v, lowest policy score %v", *st.SCA.Score, score)
	}
	expectInventory := version.AtLeast(core.V(4, 13, 0))
	if expectInventory {
		if st.Inventory == nil || (st.Inventory.Serial == "" && len(st.Inventory.MACs) == 0) {
			t.Fatalf("missing inventory identity: %+v", st.Inventory)
		}
	} else if st.InventoryState != "unsupported_version" || st.Inventory != nil {
		t.Fatalf("inventory on an older Wazuh: %+v", st)
	}

	vulnPath := path + "/vulnerabilities?severity=critical&search=cve-2099&limit=1"
	var page core.StateList
	data(t, a.Do("GET", vulnPath, ""), &page)
	var findings []core.VulnerabilityItem
	if err := json.Unmarshal(page.Items, &findings); err != nil || page.State != "available" || page.Total != 1 ||
		len(findings) != 1 || findings[0].ID != v.Worst.ID || findings[0].Reference != "https://example.com/neodesk-test" {
		t.Fatalf("vulnerability page: %+v", page)
	}
	data(t, a.Do("GET", path+"/sca/"+st.SCA.Policies[0].ID+"/checks?limit=1", ""), &page)
	if page.State != "available" || page.Total < 1 {
		t.Fatalf("SCA checks: %+v", page)
	}
	data(t, a.Do("GET", path+"/inventory/network-cards?limit=1", ""), &page)
	if (expectInventory && (page.State != "available" || page.Total < 1)) || (!expectInventory && page.State != "unsupported_version") {
		t.Fatalf("network cards: %+v", page)
	}
	if got := w.As("operator").Do("GET", vulnPath, ""); got.Status != http.StatusForbidden || strings.Contains(got.Body, v.Worst.ID) {
		t.Errorf("without device.security_view: %d", got.Status)
	}
	liveSCANoScanYet(t, env, db, a, conn)
	data(t, a.Do("GET", conn, ""), &detail)
	t.Logf("Wazuh %s, HTTP requests: agents=%d vulnerabilities=%d sca=%d inventory=%d", version,
		connSync.Requests, detail.StateSync[core.SyncVulnerabilities].LastRunRequests,
		detail.StateSync[core.SyncSCA].LastRunRequests, detail.StateSync[core.SyncInventory].LastRunRequests)
}

// neverDevice is the device of the agent that never connects.
const neverDevice = "990000077"

// liveSCANoScanYet: an agent registered in Wazuh that never connected has
// no scan result (Wazuh answers /sca/{agent} with error 2007 before the
// first connection, recorded in console/wazuh/testdata/v4). A read on
// request stores "no scan yet" and the next read comes within the hour,
// not in a day (first real run, 2026-12-07).
func liveSCANoScanYet(t *testing.T, env map[string]string, db *store.DB, a *routetest.Agent, conn string) {
	t.Helper()
	device := neverDevice
	if _, err := db.Exec(t.Context(), `INSERT INTO peers (id, hostname) VALUES (?, ?)`, device, "nd-live-never"); err != nil {
		t.Fatal(err)
	}
	adm := newAdmin(t, env)
	var added struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(adm.api("POST", "/agents", map[string]string{"name": fmt.Sprintf("nd-live-never-%d", time.Now().UnixNano()), "ip": "any"}), &added); err != nil || added.Data.ID == "" {
		t.Fatalf("register an agent that never connects: %v", err)
	}
	var synced core.SyncResult
	data(t, whenFree(func() routetest.Answer { return a.Do("POST", conn+"/sync", "{}") }), &synced)
	if !synced.Complete || synced.Error != "" {
		t.Fatalf("agent sync: %+v", synced)
	}
	var linked core.AgentView
	data(t, a.Do("PUT", conn+"/agents/"+added.Data.ID+"/link", fmt.Sprintf(`{"device_id":%q}`, device)), &linked)
	var read core.SyncResult
	data(t, whenFree(func() routetest.Answer { return a.Do("POST", conn+"/sca/read", "{}") }), &read)
	if read.Error != "" {
		t.Fatalf("read on request: %+v", read)
	}
	var answer struct {
		Agents []core.DeviceAgent `json:"agents"`
	}
	// The read on request, or the scheduler in its next slot when it held
	// this one, reads the agent
	var st *core.DeviceState
	end := time.Now().Add(time.Minute)
	for {
		data(t, a.Do("GET", "/api/devices/"+device+"/wazuh", ""), &answer)
		if len(answer.Agents) != 1 || answer.Agents[0].State == nil {
			t.Fatalf("the never-connected agent's answer: %+v", answer)
		}
		if st = answer.Agents[0].State; st.SCAState != "awaiting_sync" || time.Now().After(end) {
			break
		}
		time.Sleep(time.Second)
	}
	next := time.UnixMilli(int64(st.SCANextAt))
	if st.SCAState != "no_scan" || next.Before(time.Now().Add(50*time.Minute)) || next.After(time.Now().Add(61*time.Minute)) {
		t.Fatalf("no scan yet: state %q, next read %v", st.SCAState, next)
	}
}

// These are the fields the state readers filter, sort or project. The
// fixture loads Wazuh's shipped vulnerability template and lets the
// manager install the inventory templates during agent enrollment.
func checkLiveStateMappings(t *testing.T, env map[string]string, version core.Version) {
	t.Helper()
	adm := newAdmin(t, env)
	check := func(pattern string, expected map[string]string) {
		t.Helper()
		type field struct {
			Type       string           `json:"type"`
			Properties map[string]field `json:"properties"`
		}
		var indices map[string]struct {
			Mappings field `json:"mappings"`
		}
		if err := json.Unmarshal(adm.indexer("GET", "/"+pattern+"/_mapping", nil), &indices); err != nil || len(indices) == 0 {
			t.Fatalf("no state mappings for %s: %v", pattern, err)
		}
		for index, mapping := range indices {
			for path, want := range expected {
				got := mapping.Mappings
				for key := range strings.SplitSeq(path, ".") {
					got = got.Properties[key]
				}
				if got.Type != want {
					t.Errorf("%s field %s type %q, want %q", index, path, got.Type, want)
				}
			}
		}
	}
	check("wazuh-states-vulnerabilities-*", map[string]string{
		"agent.id": "keyword", "wazuh.cluster.name": "keyword", "package.name": "keyword", "package.version": "keyword",
		"vulnerability.id": "keyword", "vulnerability.severity": "keyword", "vulnerability.score.base": "float",
		"vulnerability.detected_at": "date", "vulnerability.published_at": "date", "vulnerability.reference": "keyword",
		"vulnerability.description": "keyword",
	})
	if !version.AtLeast(core.V(4, 13, 0)) {
		return
	}
	inventory := map[string][]string{
		"hardware":   {"host.serial_number"},
		"interfaces": {"interface.name", "interface.type", "interface.state", "host.mac"},
		"packages":   {"package.name", "package.version", "package.architecture", "package.vendor"},
		"hotfixes":   {"package.hotfix.name"},
	}
	if version.AtLeast(core.V(4, 14, 0)) {
		inventory["services"] = []string{"service.name", "service.state", "service.start_type", "service.description"}
		inventory["users"] = []string{"user.name", "user.id", "user.full_name", "user.type"}
		inventory["browser-extensions"] = []string{"package.name", "package.version", "package.vendor", "browser.name"}
	}
	for kind, fields := range inventory {
		expected := map[string]string{"agent.id": "keyword", "agent.name": "keyword", "wazuh.cluster.name": "keyword"}
		for _, path := range fields {
			expected[path] = "keyword"
		}
		check("wazuh-states-inventory-"+kind+"-*", expected)
	}
}

// whenFree makes a call again while the connection answers 409: the
// server's own scheduler runs its syncs in the same ten-second slots, and
// a call on request that meets one is told to try again.
func whenFree(call func() routetest.Answer) routetest.Answer {
	res := call()
	for wait := 0; res.Status == http.StatusConflict && wait < 12; wait++ {
		time.Sleep(5 * time.Second)
		res = call()
	}
	return res
}
