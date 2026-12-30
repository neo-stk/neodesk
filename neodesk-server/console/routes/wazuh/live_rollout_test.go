package wazuh_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
)

// liveDevices are the devices of the rollout's live steps, by id, with
// their host names (the console's device lookup answers them).
var liveDevices = map[string]string{"990000013": "nd-upgrade-01", "990000014": "nd-adopt-01", "990000015": "nd-policy-01", "990000017": "nd-taken-01", groupDevice: "nd-group-01"}

// liveRollout runs the steps of plan part C4 against the manager of
// TestLiveAgentInstall, with agents in containers of their own on its
// network (.github/test-wazuh/up.sh device-agent): the device side is
// what NeoDesk's job does there, done by the test.
type liveRollout struct {
	t *testing.T
	// root is TestLiveAgentInstall: what a step leaves for the next is
	// cleaned up when the whole test ends
	root    *testing.T
	env     map[string]string
	w       *routetest.World
	a       *routetest.Agent
	db      *store.DB
	svc     *core.Service
	fleet   *installFleet
	wz      *admin
	conn    string
	version core.Version
}

// upSh runs .github/test-wazuh/up.sh with the run's directory, stdin as
// given (a key travels only there).
func (lv *liveRollout) upSh(stdin string, args ...string) {
	lv.t.Helper()
	dir := filepath.Dir(os.Getenv("NEODESK_WAZUH_ENV"))
	cmd := exec.Command("bash", append([]string{filepath.Join("..", "..", "..", "..", ".github", "test-wazuh", "up.sh"), args[0], dir}, args[1:]...)...)
	cmd.Stdin = strings.NewReader(stdin)
	if out, err := cmd.CombinedOutput(); err != nil {
		lv.t.Fatalf("up.sh %s: %v\n%s", args[0], err, out)
	}
}

// install has NeoDesk install the agent of version on a device whose
// container runs it: NeoDesk registers the agent and issues its key, the
// container takes the key as the job writes it, and the device answers
// with the key's fingerprint.
func (lv *liveRollout) install(device, host, container string, version core.Version) string {
	t := lv.t
	t.Helper()
	ctx := context.Background()
	if _, err := lv.db.Exec(ctx, `INSERT INTO peers (id, hostname, ip, os) VALUES (?, ?, '', 'Linux')`, device, host); err != nil {
		t.Fatal(err)
	}
	res := installRetrying(t, func() routetest.Answer {
		return lv.a.Do("POST", "/api/devices/"+device+"/wazuh/agent", `{"connection_id":"`+lv.conn+`"}`)
	})
	var out struct {
		AgentState core.AgentJobView `json:"agent_state"`
	}
	data(t, res, &out)
	agent := out.AgentState.AgentID
	lv.root.Cleanup(func() { lv.removeAgent(agent) })
	raw, decision := lv.svc.Enrolment(ctx, device, out.AgentState.RunID, lv.fleet.jobs[len(lv.fleet.jobs)-1], lv.fleet.DeviceKey(device))
	var e struct {
		AgentID   string `json:"agent_id"`
		AgentName string `json:"agent_name"`
		Key       string `json:"key"`
	}
	if json.Unmarshal(raw, &e) != nil || decision != core.EnrolmentSend || e.AgentID != agent {
		t.Fatal("no enrolment for the device")
	}
	lv.upSh("", "device-agent", container, version.String())
	lv.upSh(e.AgentID+" "+e.AgentName+" any "+e.Key+"\n", "device-agent-keys", container)
	report := `{"installed":true,"managed":true,"agent_id":"` + agent + `","key_fp":"` + core.KeyFingerprint(e.Key) + `","version":"` + version.String() + `"}`
	lv.svc.RunAnswered(ctx, device, out.AgentState.RunID, "success", json.RawMessage(`{"output":"connected","wazuh_agent":`+report+`}`))
	if _, err := lv.db.Exec(ctx, `INSERT INTO device_telemetry_snapshots (device_id, kind, payload, received_at) VALUES (?, 'wazuh_agent', ?, CURRENT_TIMESTAMP)`,
		device, report); err != nil {
		t.Fatal(err)
	}
	return agent
}

// installRetrying asks for an install until it is no answer an admin
// would try again after: Wazuh failing for a moment (502), or NeoDesk
// still removing its own earlier registration of the device
// (registration_pending), for at most a minute. Every answer it tries
// again after is logged, so a run shows what failed.
// removeAgent takes a test's agent out of Wazuh after the test. A manager
// that refuses it then (Wazuh 4.10.5 answered 500 after a failed step) is
// logged, not a failure of tests that passed.
func (lv *liveRollout) removeAgent(agent string) {
	path := "/agents?agents_list=" + agent + "&status=all&older_than=0s"
	if status, body := lv.wz.tryAPI("DELETE", path); status != 200 {
		lv.root.Logf("Wazuh %s: removing agent %s answered %d: %.200s", lv.version, agent, status, body)
	}
}

func installRetrying(t *testing.T, do func() routetest.Answer) routetest.Answer {
	t.Helper()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(3 * time.Second) {
		res := do()
		again := res.Status == http.StatusBadGateway ||
			(res.Status == http.StatusConflict && strings.Contains(res.Body, `"code":"`+core.CodeRegistrationPending+`"`))
		if !again || time.Now().After(deadline) {
			return res
		}
		t.Logf("install answered %d, trying again: %s", res.Status, res.Body)
	}
}

// sync runs the connection's agent sync, waiting for one in work.
func (lv *liveRollout) sync() {
	lv.t.Helper()
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Second) {
		_, err := lv.svc.SyncAgentsNow(context.Background(), lv.conn)
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			lv.t.Fatal(err)
		}
	}
}

// state is the device's agent on the connection as the device route
// answers it.
func (lv *liveRollout) state(device string) core.AgentJobView {
	lv.t.Helper()
	var states struct {
		AgentStates []core.AgentJobView `json:"agent_states"`
	}
	data(lv.t, lv.a.Do("GET", "/api/devices/"+device+"/wazuh", ""), &states)
	if len(states.AgentStates) != 1 {
		lv.t.Fatalf("states %+v", states.AgentStates)
	}
	return states.AgentStates[0]
}

// An agent one version behind the manager that NeoDesk installed is
// upgraded through Wazuh's upgrade module from the device's Upgrade
// action, and the sync then reads the manager's version. Wazuh answers
// an agent that started a minute ago with an error at once (measured on
// 4.14.11): the action is asked again until Wazuh takes it.
func (lv *liveRollout) upgrade(t *testing.T) {
	lv.t = t
	if lv.version.Patch == 0 {
		t.Skipf("Wazuh %s has no older patch release to start from", lv.version)
	}
	prev := core.Version{Major: lv.version.Major, Minor: lv.version.Minor, Patch: lv.version.Patch - 1}
	device := "990000013"
	agent := lv.install(device, "nd-upgrade-01", "upgrade-01", prev)
	for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(5 * time.Second) {
		lv.sync()
		if st := lv.state(device); st.State == core.AgentOutdated && st.AgentID == agent {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not outdated: %+v", lv.state(device))
		}
	}
	asked := 0
	ask := func() {
		asked++
		var out struct {
			AgentState core.AgentJobView `json:"agent_state"`
		}
		data(t, lv.a.Do("POST", "/api/devices/"+device+"/wazuh/agent/upgrade", `{"connection_id":"`+lv.conn+`"}`), &out)
		if u := out.AgentState.Upgrade; u == nil || u.ToVersion != lv.version.String() || u.FromVersion != prev.String() {
			t.Fatalf("upgrade: %+v", out.AgentState.Upgrade)
		}
	}
	ask()
	for deadline := time.Now().Add(8 * time.Minute); ; time.Sleep(10 * time.Second) {
		lv.svc.FollowUpgrades(context.Background())
		lv.sync()
		st := lv.state(device)
		// Wazuh closes the task a little after the agent came back with
		// its new version
		if st.State == core.AgentConnected && strings.HasSuffix(st.Version, lv.version.String()) && st.Upgrade != nil &&
			st.Upgrade.State == core.UpgradeUpdated {
			break
		}
		if st.Upgrade != nil && st.Upgrade.State == core.UpgradeFailed && asked < 5 {
			ask()
		}
		if time.Now().After(deadline) {
			t.Fatalf("not upgraded after %d asks: %+v, upgrade %+v", asked, st, st.Upgrade)
		}
	}
	t.Logf("Wazuh %s upgraded agent %s from %s after %d asks", lv.version, agent, prev, asked)
	if got := auditActions(lv.w, "wazuh_agent_upgrade_requested"); len(got) != asked {
		t.Errorf("audit %q", got)
	}
	finished := auditActions(lv.w, "wazuh_agent_upgrade_finished")
	if len(finished) == 0 || !strings.Contains(finished[len(finished)-1], "updated") {
		t.Errorf("audit %q", finished)
	}
}

// gone waits until Wazuh no longer lists the agent.
func (lv *liveRollout) gone(agent string, within time.Duration) bool {
	for deadline := time.Now().Add(within); time.Now().Before(deadline); time.Sleep(3 * time.Second) {
		var listed struct {
			Data struct {
				Items []struct {
					ID string `json:"id"`
				} `json:"affected_items"`
			} `json:"data"`
		}
		_ = json.Unmarshal(lv.wz.api("GET", "/agents?agents_list="+agent+"&select=id", nil), &listed)
		if len(listed.Data.Items) == 0 {
			return true
		}
	}
	return false
}

// The agent of the upgrade step, removed through the device's Remove
// action: the device uninstalls it (the container purges the package, as
// the client's job does), its answer says the agent is gone, and NeoDesk
// deletes the agent in Wazuh, which no longer lists it.
func (lv *liveRollout) remove(t *testing.T) {
	lv.t = t
	device := "990000013"
	st := lv.state(device)
	if st.AgentID == "" {
		t.Skip("the upgrade step left no agent")
	}
	agent := st.AgentID
	var out struct {
		AgentState core.AgentJobView `json:"agent_state"`
	}
	data(t, lv.a.Do("POST", "/api/devices/"+device+"/wazuh/agent/remove", `{"connection_id":"`+lv.conn+`"}`), &out)
	if out.AgentState.State != core.AgentRemoving {
		t.Fatalf("remove: %+v", out.AgentState)
	}
	var job struct {
		Action  string `json:"action"`
		AgentID string `json:"agent_id"`
	}
	if err := json.Unmarshal(lv.fleet.jobs[len(lv.fleet.jobs)-1], &job); err != nil || job.Action != "remove" || job.AgentID != agent {
		t.Fatalf("job %s", lv.fleet.jobs[len(lv.fleet.jobs)-1])
	}
	// Wazuh still has it until the device answered
	if lv.gone(agent, time.Second) {
		t.Fatal("the agent left Wazuh before the device confirmed")
	}
	lv.upSh("", "device-agent-remove", "upgrade-01")
	lv.svc.RunAnswered(context.Background(), device, out.AgentState.RunID, "success",
		json.RawMessage(`{"output":"removed","changes":["removed"],"wazuh_agent":{"installed":false}}`))
	if !lv.gone(agent, 2*time.Minute) {
		t.Fatalf("agent %s is still in Wazuh after the device removed it", agent)
	}
	if st := lv.state(device); st.State != core.AgentRemoved {
		t.Errorf("after the removal: %+v", st)
	}
	if got := auditActions(lv.w, "wazuh_agent_remove_finished"); len(got) != 1 {
		t.Errorf("audit %q", got)
	}
}

// An agent someone installed by hand (it enrolled through port 1515) is
// linked to its device by a person and reported by the device; Manage
// has the device take NeoDesk's block, and the device's answer with the
// fingerprint of the agent's own key makes it NeoDesk's: the upgrade
// action then judges its version instead of refusing it, and removal is
// offered. Its key and registration stay what they were.
func (lv *liveRollout) adopt(t *testing.T) {
	lv.t = t
	ctx := context.Background()
	device, container := "990000014", "adopt-01"
	if _, err := lv.db.Exec(ctx, `INSERT INTO peers (id, hostname, ip, os) VALUES (?, 'nd-adopt-01', '', 'Linux')`, device); err != nil {
		t.Fatal(err)
	}
	lv.upSh("", "device-agent", container, lv.version.String())
	lv.upSh("", "device-agent-enrol", container)
	// The agent's own key, read where the client reads it; only its
	// fingerprint leaves this function
	line, err := exec.Command("docker", "exec", lv.env["WAZUH_PREFIX"]+"-device-"+container, "head", "-1", "/var/ossec/etc/client.keys").Output()
	if err != nil {
		t.Fatal("the hand-installed agent has no key")
	}
	fields := strings.Fields(string(line))
	if len(fields) != 4 {
		t.Fatal("the hand-installed agent's key line is not one NeoDesk reads")
	}
	agent, fp := fields[0], core.KeyFingerprint(fields[3])
	t.Cleanup(func() { lv.removeAgent(agent) })
	var registeredBefore httpx.MilliTime
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(5 * time.Second) {
		lv.sync()
		var one core.AgentView
		if res := lv.a.Do("GET", base+"/"+lv.conn+"/agents/"+agent, ""); res.Status == http.StatusOK {
			data(t, res, &one)
			if one.Status == "active" {
				registeredBefore = one.RegisteredAt
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the hand-installed agent %s is not active", agent)
		}
	}
	if res := lv.a.Do("POST", "/api/devices/"+device+"/wazuh/agent/upgrade", `{"connection_id":"`+lv.conn+`"}`); !strings.Contains(res.Body, `"agent_not_managed"`) {
		t.Fatalf("before manage, upgrade: %d %s", res.Status, res.Body)
	}
	data(t, lv.a.Do("PUT", base+"/"+lv.conn+"/agents/"+agent+"/link", `{"device_id":"`+device+`"}`), nil)
	report := `{"installed":true,"managed":false,"agent_id":"` + agent + `","key_fp":"` + fp + `","version":"` + lv.version.String() + `"}`
	if _, err := lv.db.Exec(ctx, `INSERT INTO device_telemetry_snapshots (device_id, kind, payload, received_at) VALUES (?, 'wazuh_agent', ?, CURRENT_TIMESTAMP)`,
		device, report); err != nil {
		t.Fatal(err)
	}
	var out struct {
		AgentState core.AgentJobView `json:"agent_state"`
	}
	data(t, lv.a.Do("POST", "/api/devices/"+device+"/wazuh/agent/manage", `{"connection_id":"`+lv.conn+`"}`), &out)
	var job struct {
		Action  string            `json:"action"`
		AgentID string            `json:"agent_id"`
		Labels  map[string]string `json:"labels"`
	}
	raw := lv.fleet.jobs[len(lv.fleet.jobs)-1]
	if err := json.Unmarshal(raw, &job); err != nil || job.Action != "manage" || job.AgentID != agent || job.Labels["neodesk.device_id"] != device ||
		strings.Contains(string(raw), fields[3]) {
		t.Fatalf("manage job: %+v", job)
	}
	lv.svc.RunAnswered(ctx, device, out.AgentState.RunID, "success", json.RawMessage(`{"output":"managed","changes":["config","service"],
		"wazuh_agent":{"installed":true,"managed":true,"agent_id":"`+agent+`","key_fp":"`+fp+`","version":"`+lv.version.String()+`"}}`))
	if res := lv.a.Do("POST", "/api/devices/"+device+"/wazuh/agent/upgrade", `{"connection_id":"`+lv.conn+`"}`); !strings.Contains(res.Body, `"up_to_date"`) {
		t.Errorf("after manage, upgrade: %d %s", res.Status, res.Body)
	}
	var one core.AgentView
	data(t, lv.a.Do("GET", base+"/"+lv.conn+"/agents/"+agent, ""), &one)
	if one.RegisteredAt != registeredBefore || one.DeviceID != device {
		t.Errorf("the adopted agent's registration changed: %+v", one)
	}
	if got := auditActions(lv.w, "wazuh_agent_manage_"); len(got) != 2 {
		t.Errorf("audit %q", got)
	}
}

// The NeoDesk client's policy as NeoDesk generates it is accepted by a
// real agent of the manager's version (#995): placed next to ossec.conf
// and named in a second <sca> element, as the client's job does, the
// agent lists it with all its checks, and the checks read the files of
// NeoDesk Headless on Ubuntu. The container is a stand-in without a
// NeoDesk client: the test writes Headless's install-time file and
// options file as the client keeps them, and installs an empty package
// neodesk-headless 1.7.0 for the version check (minimum 1.6.0) to read
// with dpkg-query.
func (lv *liveRollout) policy(t *testing.T) {
	lv.t = t
	device, container := "990000015", "policy-01"
	servers := core.ClientServers{IDServer: "desk.example.com", Relay: "relay.example.com:21117", Key: "OeVuKk5nlHiXp+APNn0Y3pC1Iwpwn44JGqrQCsWqmBw="}
	p, err := core.GeneratePolicy(servers, "1.6.0", core.PolicyTarget{OS: "linux", Product: core.ProductHeadless, Format: "deb"})
	if err != nil {
		t.Fatal(err)
	}
	agent := lv.install(device, "nd-policy-01", container, lv.version)
	lv.upSh("server=desk.example.com:21116\nkey="+servers.Key+"\n", "device-file", container, "/etc/neodesk/neodesk-install.txt")
	lv.upSh("rendezvous_server = 'desk.example.com:21116'\n\n[options]\nrelay-server = 'relay.example.com:21117'\n", "device-file", container,
		"/root/.config/neodeskdesktop/NeoDesk Desktop2.toml")
	pkg := exec.Command("docker", "exec", lv.env["WAZUH_PREFIX"]+"-device-"+container, "bash", "-c", `set -e
		mkdir -p /tmp/nd-pkg/DEBIAN
		printf '%s\n' 'Package: neodesk-headless' 'Version: 1.7.0' 'Architecture: all' 'Maintainer: test <test@example.invalid>' 'Description: stand-in' > /tmp/nd-pkg/DEBIAN/control
		dpkg-deb --build /tmp/nd-pkg /tmp/nd-pkg.deb >/dev/null && dpkg -i /tmp/nd-pkg.deb >/dev/null`)
	if out, err := pkg.CombinedOutput(); err != nil {
		t.Fatalf("the stand-in package: %v\n%s", err, out)
	}
	lv.upSh(p.Content, "device-agent-policy", container, p.Name)

	// The agent's first scan of the policy reaches the manager within a
	// few minutes of the restart
	type summary struct {
		PolicyID string `json:"policy_id"`
		Total    int    `json:"total_checks"`
		Pass     int    `json:"pass"`
		Fail     int    `json:"fail"`
		Invalid  int    `json:"invalid"`
		HashFile string `json:"hash_file"`
	}
	var listed struct {
		Data struct {
			Items []summary `json:"affected_items"`
		} `json:"data"`
	}
	type check struct {
		ID     int    `json:"id"`
		Result string `json:"result"`
		Reason string `json:"reason"`
	}
	var checks struct {
		Data struct {
			Items []check `json:"affected_items"`
		} `json:"data"`
	}
	// Wazuh 4.10.5 lists the summary before the checks' rows: both are
	// read until the checks are all there
	var got *summary
	var raw []byte
	// Wazuh 4.10.5 also answers 500 for a while after the first scan
	// ("Error querying policy monitoring database" in its log): that is
	// waited out like a missing row
	notReady := func(path string, status int) bool {
		if status == 0 || status >= 500 {
			t.Logf("Wazuh %s: GET %s answered %d, asking again", lv.version, path, status)
			return true
		}
		if status != 200 {
			t.Fatalf("GET %s: status %d", path, status)
		}
		return false
	}
	for deadline := time.Now().Add(8 * time.Minute); ; time.Sleep(10 * time.Second) {
		got = nil
		listed.Data.Items = nil
		checks.Data.Items = nil
		status, body := lv.wz.tryAPI("GET", "/sca/"+agent)
		if !notReady("/sca/"+agent, status) {
			raw = body
			_ = json.Unmarshal(raw, &listed)
			for i, s := range listed.Data.Items {
				if s.PolicyID == core.SCAPolicyID && s.Pass+s.Fail+s.Invalid == s.Total && s.Total > 0 {
					got = &listed.Data.Items[i]
				}
			}
		}
		if got != nil {
			path := "/sca/" + agent + "/checks/" + core.SCAPolicyID
			if status, body := lv.wz.tryAPI("GET", path+"?limit=100"); !notReady(path, status) {
				_ = json.Unmarshal(body, &checks)
				if len(checks.Data.Items) == got.Total {
					break
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the agent doesn't list the policy with its checks: %+v, %d checks", listed.Data.Items, len(checks.Data.Items))
		}
	}
	results := map[int]string{}
	for _, c := range checks.Data.Items {
		results[c.ID] = c.Result
		t.Logf("Wazuh %s: check %d %s %s", lv.version, c.ID, c.Result, c.Reason)
	}
	want := map[int]string{950001: "passed", 950002: "passed", 950003: "passed", 950005: "passed"}
	for id, result := range want {
		if results[id] != result {
			t.Errorf("check %d: %q, want %s", id, results[id], result)
		}
	}
	if got.Total != len(want) || got.Invalid != 0 || len(results) != len(want) {
		t.Errorf("the agent lists %+v with %d checks", *got, len(results))
	}
	// The listing as Wazuh answers it
	t.Logf("Wazuh %s lists for the agent: %s", lv.version, raw)

	// Wazuh lists the file with the SHA-256 of its bytes, the job's
	// sha256: NeoDesk tells the placed policy's results from an earlier
	// text's by it (W101)
	if got.HashFile != p.SHA256 {
		t.Fatalf("Wazuh lists the policy with the file hash %q, the job's is %s", got.HashFile, p.SHA256)
	}
	lv.policyResults(t, device, agent, p)
}

// policyResults has NeoDesk read the configuration checks of the agent
// whose device reports the placed policy: the device's answer says the
// policy's results are current.
func (lv *liveRollout) policyResults(t *testing.T, device, agent string, p *core.ClientPolicy) {
	ctx := context.Background()
	conn := "/api/integrations/wazuh/connections/" + lv.conn
	data(t, lv.a.Do("PATCH", conn, `{"sync":{"agents":true,"sca":true}}`), nil)
	// What a job that placed the policy leaves: the file's hash by its
	// name, and the device's report naming the file
	if _, err := lv.db.Exec(ctx, `INSERT INTO wazuh_policy_files (name, sha256, made_ms) VALUES (?, ?, ?)`, p.Name, p.SHA256, time.Now().UnixMilli()); err != nil {
		t.Fatal(err)
	}
	report, _ := json.Marshal(map[string]any{"installed": true, "managed": true, "agent_id": agent, "policy": p.Name, "version": lv.version.String()})
	if _, err := lv.db.Exec(ctx, `DELETE FROM device_telemetry_snapshots WHERE device_id = ? AND kind = 'wazuh_agent'`, device); err != nil {
		t.Fatal(err)
	}
	if _, err := lv.db.Exec(ctx, `INSERT INTO device_telemetry_snapshots (device_id, kind, payload, received_at) VALUES (?, 'wazuh_agent', ?, CURRENT_TIMESTAMP)`,
		device, string(report)); err != nil {
		t.Fatal(err)
	}
	var read core.SCAReadResult
	data(t, whenFree(func() routetest.Answer { return lv.a.Do("POST", conn+"/sca/read", "{}") }), &read)
	if read.Error != "" {
		t.Fatalf("read on request: %+v", read)
	}
	var answer struct {
		Agents []core.DeviceAgent `json:"agents"`
	}
	// The read on request, or the scheduler in its next slot, reads it
	var st *core.DeviceState
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Second) {
		data(t, lv.a.Do("GET", "/api/devices/"+device+"/wazuh", ""), &answer)
		st = nil
		for _, a := range answer.Agents {
			if a.AgentID == agent {
				st = a.State
			}
		}
		if (st != nil && st.SCAState != "awaiting_sync") || time.Now().After(deadline) {
			break
		}
	}
	if st == nil || st.SCAState != "available" || st.SCAPolicyFile != p.Name || st.SCAPolicyResults != core.PolicyResultsCurrent {
		t.Fatalf("the device's configuration checks: %+v", st)
	}
}
