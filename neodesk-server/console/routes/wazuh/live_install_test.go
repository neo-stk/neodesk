package wazuh_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
)

// Installing the agent on a device against a real manager (plan part
// C1), up to the task the fleet gets: NeoDesk registers the agent through
// the connection with its own narrow role (made by the setup) under the
// name <host>-<device id>, names packages with the SHA-512 it read from
// packages.wazuh.com, keeps the key only sealed, hands it out only as the
// enrolment of the sealed answer to that device's signing key and run,
// and drops it once the device's answer names the agent and the key's
// fingerprint. The sync then links the agent as registered and, with the
// device's report, as reported. A cancelled install removes its
// registration from Wazuh again (older_than=0s: Wazuh keeps agents
// younger than seven days otherwise). The device itself is the client
// harness's part (neo-stk/neodesk-client-test).
func TestLiveAgentInstall(t *testing.T) {
	env := liveWazuh(t)
	version, ok := core.ParseVersion(env["WAZUH_VERSION"])
	if !ok {
		t.Fatalf("WAZUH_VERSION %q", env["WAZUH_VERSION"])
	}
	device := "990000011"
	name := "nd-install-01-" + device
	db := storetest.Prepare(t, storetest.SQLite(t), storetest.GoServerFirst)
	if _, err := db.Exec(context.Background(), `INSERT INTO peers (id, hostname, ip, os) VALUES (?, 'nd-install-01', '', 'Linux')`, device); err != nil {
		t.Fatal(err)
	}
	api := routetest.NewAPI()
	api.Fallback = func(c routetest.Call) routetest.Reply {
		if c.Target == "/api/peers/"+device {
			return routetest.Reply{Status: 200, Body: `{"id":"` + device + `","hostname":"nd-install-01"}`}
		}
		if c.Target == "/api/peers/990000012" {
			return routetest.Reply{Status: 200, Body: `{"id":"990000012","hostname":"nd-install-02"}`}
		}
		if id, ok := strings.CutPrefix(c.Target, "/api/peers/"); ok && liveDevices[id] != "" {
			return routetest.Reply{Status: 200, Body: `{"id":"` + id + `","hostname":"` + liveDevices[id] + `"}`}
		}
		return routetest.Reply{Status: 404, Body: `{"error":"not found"}`}
	}
	w := routetest.New(t, routetest.Options{DB: db, API: api})
	a := w.As("admin")
	wz := newAdmin(t, env)
	fleet := &installFleet{capable: true}
	svc := w.Server.Deps().Wazuh
	svc.SetAgentFleet(fleet)

	body, _ := json.Marshal(map[string]any{"name": "Install " + version.String(), "api_url": env["WAZUH_API_URL"], "ca_certs": env["CA"], "sync": map[string]bool{"agents": true}})
	var made struct {
		ID string `json:"id"`
	}
	data(t, a.Do("POST", base, string(body)), &made)
	login, _ := json.Marshal(map[string]string{"api_user": env["WAZUH_API_ADMIN_USER"], "api_password": env["WAZUH_API_ADMIN_PASSWORD"]})
	var setup core.SetupResult
	data(t, a.Do("POST", base+"/"+made.ID+"/setup", string(login)), &setup)
	if !setup.OK {
		t.Fatalf("setup: %s", setup.Error)
	}
	var agentID string
	t.Cleanup(func() {
		if agentID != "" {
			wz.api("DELETE", "/agents?agents_list="+agentID+"&status=all&older_than=0s", nil)
		}
	})

	// Right after the setup Wazuh can answer with the old permissions for
	// a moment (seen in CI): try for at most a minute, as an admin would
	res := installRetrying(t, func() routetest.Answer {
		return a.Do("POST", "/api/devices/"+device+"/wazuh/agent", `{"connection_id":"`+made.ID+`","manager_address":"wazuh.example.lan"}`)
	})
	var out struct {
		AgentState core.AgentJobView `json:"agent_state"`
	}
	data(t, res, &out)
	agentID = out.AgentState.AgentID
	if out.AgentState.State != core.AgentInstalling || agentID == "" || out.AgentState.Version != version.String() || len(fleet.jobs) != 1 {
		t.Fatalf("install: %+v, %d jobs", out.AgentState, len(fleet.jobs))
	}

	// Wazuh has the agent under NeoDesk's name, never connected
	var listed struct {
		Data struct {
			Items []struct {
				ID     string `json:"id"`
				Name   string `json:"name"`
				Status string `json:"status"`
			} `json:"affected_items"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wz.api("GET", "/agents?name="+name+"&select=id,name,status", nil), &listed)
	if len(listed.Data.Items) != 1 || listed.Data.Items[0].ID != agentID || listed.Data.Items[0].Status != "never_connected" {
		t.Fatalf("Wazuh's agent: %+v", listed.Data.Items)
	}
	var keyed struct {
		Data struct {
			Items []struct {
				Key string `json:"key"`
			} `json:"affected_items"`
		} `json:"data"`
	}
	_ = json.Unmarshal(wz.api("GET", "/agents/"+agentID+"/key", nil), &keyed)
	line, err := base64.StdEncoding.DecodeString(keyed.Data.Items[0].Key)
	if err != nil {
		t.Fatal("the key Wazuh answers is not base64")
	}
	fields := strings.Fields(string(line))
	if len(fields) != 4 || fields[0] != agentID || fields[1] != name {
		t.Fatalf("Wazuh's key line has %d fields", len(fields))
	}
	key := fields[3]

	// The task holds no key; the packages carry hashes read from Wazuh
	var job struct {
		Manager struct {
			Address string `json:"address"`
			Version string `json:"version"`
		} `json:"manager"`
		Packages []core.AgentPackage `json:"packages"`
		Labels   map[string]string   `json:"labels"`
	}
	if strings.Contains(string(fleet.jobs[0]), key) {
		t.Fatal("the task holds the key")
	}
	if err := json.Unmarshal(fleet.jobs[0], &job); err != nil {
		t.Fatal(err)
	}
	hex128 := regexp.MustCompile(`^[0-9a-f]{128}$`)
	debs := 0
	for _, p := range job.Packages {
		if p.OS != "linux" || p.Version != version.String() || !hex128.MatchString(p.SHA512) || !strings.HasPrefix(p.URL, "https://packages.wazuh.com/4.x/") {
			t.Errorf("package %+v", p)
		}
		if p.Format == "deb" && p.Arch == "x86_64" {
			debs++
		}
	}
	if debs != 1 || job.Manager.Address != "wazuh.example.lan" || job.Manager.Version != version.String() || job.Labels["neodesk.device_id"] != device {
		t.Errorf("job: %+v", job)
	}
	t.Logf("Wazuh %s: %d packages named for Linux", version, len(job.Packages))

	// The key: sealed in the table, handed out as the enrolment to the
	// device's own signing key and run (another key ends the install: the
	// unit tests), gone after the device's answer names the agent and the
	// key's fingerprint
	ctx := context.Background()
	var sealed string
	if err := db.QueryRow(ctx, `SELECT key_sealed FROM wazuh_enrolments WHERE device_id = ?`, device).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if sealed == "" || strings.Contains(sealed, key) {
		t.Fatal("the stored key is not sealed")
	}
	raw, decision := svc.Enrolment(ctx, device, out.AgentState.RunID, fleet.jobs[0], fleet.DeviceKey(device))
	var e struct {
		AgentID string `json:"agent_id"`
		Key     string `json:"key"`
	}
	_ = json.Unmarshal(raw, &e)
	if decision != core.EnrolmentSend || e.AgentID != agentID || e.Key != key {
		t.Fatal("the enrolment doesn't carry Wazuh's key for the agent")
	}
	fp := core.KeyFingerprint(key)
	report := `{"installed":true,"managed":true,"agent_id":"` + agentID + `","key_fp":"` + fp + `","version":"` + version.String() + `"}`
	svc.RunAnswered(ctx, device, out.AgentState.RunID, "success",
		json.RawMessage(`{"output":"connected","changes":["installed","config","keys","service"],"wazuh_agent":`+report+`}`))
	var left int
	_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_enrolments`).Scan(&left)
	if left != 0 {
		t.Errorf("%d enrolments left after the confirmation", left)
	}
	var states struct {
		AgentStates []core.AgentJobView `json:"agent_states"`
	}
	data(t, a.Do("GET", "/api/devices/"+device+"/wazuh", ""), &states)
	if len(states.AgentStates) != 1 || states.AgentStates[0].State != core.AgentInstalled {
		t.Errorf("after the answer: %+v (want installed until Wazuh sees the agent connected)", states.AgentStates)
	}

	// The sync links the agent as registered: NeoDesk registered it for
	// this device row, and Wazuh still has it with that registration time.
	// With the device's report holding the key's fingerprint it is also
	// reported.
	if _, err := db.Exec(ctx, `INSERT INTO device_telemetry_snapshots (device_id, kind, payload, received_at) VALUES (?, 'wazuh_agent', ?, CURRENT_TIMESTAMP)`, device, report); err != nil {
		t.Fatal(err)
	}
	// The device's answer started a sync of its own: wait for it
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Second) {
		_, err := svc.SyncAgentsNow(ctx, made.ID)
		if err == nil {
			break
		}
		if !errors.Is(err, core.ErrSyncRunning) || time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
	var one core.AgentView
	data(t, a.Do("GET", base+"/"+made.ID+"/agents/"+agentID, ""), &one)
	if one.DeviceID != device || one.LinkKind != core.LinkReported {
		t.Errorf("the registered agent: %+v", one)
	}
	// Attempts Wazuh answered 502 right after the setup end as failed
	// installs of their own: one request and its confirmation are the
	// install that went through
	requested, confirmed := 0, 0
	for _, row := range auditActions(w, "wazuh_agent_install") {
		switch {
		case strings.HasPrefix(row, "wazuh_agent_install_requested|"):
			requested++
		case strings.Contains(row, "run "+strconv.FormatInt(out.AgentState.RunID, 10)+": installed"):
			confirmed++
		}
	}
	if requested != 1 || confirmed != 1 {
		t.Errorf("audit: %q", auditActions(w, "wazuh_agent_install"))
	}
	for _, row := range w.AuditRows() {
		if strings.Contains(row, key) {
			t.Fatal("the key is in the audit log")
		}
	}

	// A second device's install, cancelled before its device ran it: the
	// key row goes, and so does its registration in Wazuh
	device2 := "990000012"
	name2 := "nd-install-02-" + device2
	if _, err := db.Exec(ctx, `INSERT INTO peers (id, hostname, ip, os) VALUES (?, 'nd-install-02', '', 'Linux')`, device2); err != nil {
		t.Fatal(err)
	}
	var out2 struct {
		AgentState core.AgentJobView `json:"agent_state"`
	}
	// Wazuh 4.10.5 now and then answers a registration with an internal
	// error (3021, seen in CI): try for at most a minute, as above
	var res2 routetest.Answer
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(3 * time.Second) {
		res2 = a.Do("POST", "/api/devices/"+device2+"/wazuh/agent", `{"connection_id":"`+made.ID+`","manager_address":"wazuh.example.lan"}`)
		if res2.Status != http.StatusBadGateway || time.Now().After(deadline) {
			break
		}
	}
	data(t, res2, &out2)
	agent2 := out2.AgentState.AgentID
	t.Cleanup(func() {
		if agent2 != "" {
			wz.api("DELETE", "/agents?agents_list="+agent2+"&status=all&older_than=0s", nil)
		}
	})
	listed.Data.Items = nil
	_ = json.Unmarshal(wz.api("GET", "/agents?name="+name2+"&select=id", nil), &listed)
	if agent2 == "" || len(listed.Data.Items) != 1 {
		t.Fatalf("second install: %+v, Wazuh %+v", out2.AgentState, listed.Data.Items)
	}
	svc.RunAnswered(ctx, device2, out2.AgentState.RunID, "cancelled", nil)
	_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_enrolments WHERE device_id = ?`, device2).Scan(&left)
	if left != 0 {
		t.Errorf("%d enrolments left after the cancel", left)
	}
	if _, d := svc.Enrolment(ctx, device2, out2.AgentState.RunID, fleet.jobs[1], fleet.DeviceKey(device2)); d == core.EnrolmentSend {
		t.Error("a cancelled install still hands out its key")
	}
	for deadline := time.Now().Add(time.Minute); ; time.Sleep(2 * time.Second) {
		listed.Data.Items = nil
		_ = json.Unmarshal(wz.api("GET", "/agents?name="+name2+"&select=id", nil), &listed)
		if len(listed.Data.Items) == 0 {
			agent2 = ""
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the cancelled install's agent is still in Wazuh: %+v", listed.Data.Items)
		}
	}

	// Deleted again, as NeoDesk's removal will
	wz.api("DELETE", "/agents?agents_list="+agentID+"&status=all&older_than=0s", nil)
	// The agents list is read from a database Wazuh brings up to date some
	// time after the removal's answer (4.10.5, seen in CI)
	for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(2 * time.Second) {
		listed.Data.Items = nil
		if err := json.Unmarshal(wz.api("GET", "/agents?name="+name+"&select=id", nil), &listed); err != nil {
			t.Fatal(err)
		}
		if len(listed.Data.Items) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the agent is still there: %+v", listed.Data.Items)
		}
	}
	agentID = ""

	lv := &liveRollout{t: t, root: t, env: env, w: w, a: a, db: db, svc: svc, fleet: fleet, wz: wz, conn: made.ID, version: version}
	t.Run("name taken", lv.nameTaken)
	t.Run("upgrade", lv.upgrade)
	t.Run("remove", lv.remove)
	t.Run("adopt", lv.adopt)
	t.Run("policy", lv.policy)
	t.Run("organization", lv.organization)
}

// longDisconnected makes an agent one that connected last three hours ago
// and was registered five hours ago, in Wazuh's own database.
const longDisconnected = `
import socket, struct, sys, time
now = int(time.time())
s = socket.socket(socket.AF_UNIX)
s.connect('/var/ossec/queue/db/wdb')
q = ("global sql UPDATE agent SET connection_status='disconnected', disconnection_time=%d, last_keepalive=%d, date_add=%d WHERE id=%d"
     % (now - 10800, now - 10900, now - 18000, int(sys.argv[1]))).encode()
s.sendall(struct.pack('<I', len(q)) + q)
n = struct.unpack('<I', s.recv(4, socket.MSG_WAITALL))[0]
sys.exit(not s.recv(n, socket.MSG_WAITALL).startswith(b'ok'))
`

// agentKey is the key Wazuh has for an agent. Wazuh answers 200 also for an
// agent it doesn't have, with an error in the body: problem says what came
// back instead of a key, and never names the key.
func (lv *liveRollout) agentKey(id string) (key, problem string) {
	status, body := lv.wz.tryAPI("GET", "/agents/"+id+"/key")
	var answer struct {
		Data struct {
			Agents []struct{ ID, Key string } `json:"affected_items"`
			Failed []struct {
				Error struct {
					Code    int
					Message string
				}
			} `json:"failed_items"`
		}
		Title, Detail string
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return "", fmt.Sprintf("answer %d of %d bytes that is no JSON", status, len(body))
	}
	for _, agent := range answer.Data.Agents {
		if status == http.StatusOK && agent.ID == id && agent.Key != "" {
			return agent.Key, ""
		}
	}
	const noSuchAgent = 1701
	for _, failed := range answer.Data.Failed {
		if failed.Error.Code == noSuchAgent {
			return "", fmt.Sprintf("the agent is gone (answer %d, error %d: %s)", status, noSuchAgent, failed.Error.Message)
		}
		return "", fmt.Sprintf("answer %d with error %d: %s", status, failed.Error.Code, failed.Error.Message)
	}
	return "", fmt.Sprintf("answer %d without a key: %s %s", status, answer.Title, answer.Detail)
}

// An agent somebody else registered under the device's name stays in Wazuh
// with its key, also when it has been disconnected for hours: Wazuh would
// replace it by default. The install is refused and names it.
func (lv *liveRollout) nameTaken(t *testing.T) {
	const device = "990000017"
	name := liveDevices[device] + "-" + device
	if _, err := lv.db.Exec(t.Context(), `INSERT INTO peers (id, hostname, ip, os) VALUES (?, ?, '', 'Linux')`, device, liveDevices[device]); err != nil {
		t.Fatal(err)
	}
	var made struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(lv.wz.api("POST", "/agents", map[string]string{"name": name}), &made); err != nil || made.Data.ID == "" {
		t.Fatalf("no agent %s: %v", name, err)
	}
	t.Cleanup(func() {
		lv.wz.api("DELETE", "/agents?agents_list="+made.Data.ID+"&status=all&older_than=0s", nil)
	})
	// A first answer without a key must not count as the agent's key
	key, problem := lv.agentKey(made.Data.ID)
	for deadline := time.Now().Add(time.Minute); key == ""; key, problem = lv.agentKey(made.Data.ID) {
		if time.Now().After(deadline) {
			t.Fatalf("no key for the new agent %s: %s", made.Data.ID, problem)
		}
		t.Logf("the key of the new agent: %s", problem)
		time.Sleep(time.Second)
	}
	if out, err := liveDocker(t.Context(), []byte(longDisconnected), "exec", "-i", lv.env["WAZUH_MANAGER_CONTAINER"],
		"/var/ossec/framework/python/bin/python3", "-", made.Data.ID); err != nil {
		t.Fatalf("the agent's times: %v %s", err, out)
	}
	res := lv.a.Do("POST", "/api/devices/"+device+"/wazuh/agent", `{"connection_id":"`+lv.conn+`","manager_address":"wazuh.example.lan"}`)
	if res.Status != http.StatusConflict || !strings.Contains(res.Body, `"code":"agent_name_taken"`) || !strings.Contains(res.Body, name) {
		t.Errorf("the install: %d %s", res.Status, res.Body)
	}
	if after, problem := lv.agentKey(made.Data.ID); after == "" {
		t.Errorf("the agent of that name after the refused install: %s", problem)
	} else if after != key {
		t.Error("the agent of that name has another key after the refused install")
	}
}
