package api

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// fakeWazuhJobs is the Wazuh service as the fleet sees it.
type fakeWazuhJobs struct {
	mu       sync.Mutex
	key      string
	runID    int64
	answered []WazuhAgentRun
	// deviceKeys are the signing keys the enrolments were asked with
	deviceKeys [][]byte
	// decide replaces the decision when set
	decide func(runID int64) EnrolmentDecision
}

func (f *fakeWazuhJobs) Enrolment(deviceID string, runID int64, job json.RawMessage, deviceKey []byte) (json.RawMessage, EnrolmentDecision) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deviceKeys = append(f.deviceKeys, deviceKey)
	if f.decide != nil {
		return nil, f.decide(runID)
	}
	if runID != f.runID || f.key == "" {
		return nil, EnrolmentHold
	}
	raw, _ := json.Marshal(map[string]string{"agent_id": "017", "agent_name": "host-" + deviceID, "key": f.key})
	return raw, EnrolmentSend
}

func (f *fakeWazuhJobs) RunAnswered(deviceID string, run WazuhAgentRun) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answered = append(f.answered, run)
}

const wazuhTestJob = `{"v":1,"action":"ensure","connection":"c1","manager":{"address":"wazuh.example.com","port":1514,"version":"4.14.11"},` +
	`"packages":[{"os":"linux","arch":"x86_64","format":"deb","version":"4.14.11","url":"https://packages.wazuh.com/4.x/a.deb","sha512":"` +
	`aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}],` +
	`"labels":{"neodesk.device_id":"x"},"audit_file":true}`

// The key of a wazuh_agent task reaches the device only inside the sealed
// answer: the command the database keeps holds none, and every answer of
// the device reaches the Wazuh service.
func TestWazuhAgentTaskCarriesItsKeyOnlyInTheSealedAnswer(t *testing.T) {
	srv, deviceID, deviceUUID, devicePriv, responsePub, responsePriv := newConnectionModeFixture(t)
	if err := srv.db.CreateOrganization(&db.Organization{ID: "org-w", Name: "W", Slug: "w", CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-w", DeviceID: deviceID}); err != nil {
		t.Fatal(err)
	}
	jobs := &fakeWazuhJobs{key: strings.Repeat("5e", 32)}
	srv.SetWazuhAgentJobs(jobs)

	payload := desktopIdentity(deviceID, deviceUUID, "")
	payload["capabilities"] = []string{WazuhAgentCapability}
	resp := postHeartbeat(t, srv, deviceID, deviceUUID, sealClientHeartbeat(t, srv, deviceID, devicePriv, 1, payload, responsePub))
	_ = openSealedHeartbeat(t, srv, resp, responsePriv)
	if !srv.DeviceCapable(deviceID, WazuhAgentCapability) {
		t.Fatal("the verified identity doesn't list the capability")
	}

	taskID, runID, err := srv.QueueWazuhAgentTask("", "org-w", deviceID, "Install the Wazuh agent", json.RawMessage(wazuhTestJob))
	if err != nil || taskID == 0 || runID == 0 {
		t.Fatalf("queue: task %d run %d: %v", taskID, runID, err)
	}
	jobs.mu.Lock()
	jobs.runID = runID
	jobs.mu.Unlock()

	stored := commandsNamed(t, srv.db, deviceID, fleetRunCommand)
	if len(stored) != 1 {
		t.Fatalf("%d fleet.run commands, want 1", len(stored))
	}
	if strings.Contains(stored[0].Args, jobs.key) || strings.Contains(stored[0].Args, "enrolment") {
		t.Fatalf("the stored command holds the enrolment: %s", stored[0].Args)
	}
	if !strings.Contains(stored[0].Args, `"type":"wazuh_agent"`) || strings.Contains(stored[0].Args, `"script"`) {
		t.Fatalf("stored args %s", stored[0].Args)
	}
	if exp := stored[0].ExpiresAt.Std(); exp == nil || time.Until(*exp) > WazuhAgentWait+time.Minute {
		t.Errorf("the command waits until %v, longer than the enrolment is kept", exp)
	}

	resp = postHeartbeat(t, srv, deviceID, deviceUUID, sealClientHeartbeat(t, srv, deviceID, devicePriv, 2, payload, responsePub))
	if raw, _ := json.Marshal(resp); strings.Contains(string(raw), jobs.key) {
		t.Fatal("the key is readable in the answer without opening it")
	}
	sealed := openSealedHeartbeat(t, srv, resp, responsePriv)
	commands, _ := sealed["telemetry_commands"].([]any)
	var job map[string]any
	for _, c := range commands {
		cmd := c.(map[string]any)
		if cmd["command"] == fleetRunCommand {
			args := cmd["args"].(map[string]any)
			job, _ = args["wazuh_agent"].(map[string]any)
		}
	}
	if job == nil {
		t.Fatalf("no wazuh_agent job in %v", sealed["telemetry_commands"])
	}
	jobs.mu.Lock()
	keys := append([][]byte(nil), jobs.deviceKeys...)
	jobs.mu.Unlock()
	if len(keys) == 0 || !bytes.Equal(keys[len(keys)-1], devicePriv.Public().(ed25519.PublicKey)) {
		t.Fatal("the enrolment wasn't asked with the device's pinned signing key")
	}
	enrolment, _ := job["enrolment"].(map[string]any)
	if enrolment["key"] != jobs.key || enrolment["agent_id"] != "017" || job["action"] != "ensure" {
		t.Fatalf("job %v", job)
	}
	// The stored command still holds no key
	if after := commandsNamed(t, srv.db, deviceID, fleetRunCommand); len(after) == 1 && strings.Contains(after[0].Args, jobs.key) {
		t.Fatal("building the answer wrote the key into the stored command")
	}

	commandID := stored[0].ID
	deviceAnswers(t, srv, deviceID, map[string]any{"id": commandID, "status": "running", "result": map[string]any{"run_id": runID}})
	deviceAnswers(t, srv, deviceID, map[string]any{"id": commandID, "status": "ok", "result": map[string]any{
		"run_id": runID, "output": "connected", "changes": []string{"installed"}, "wazuh_agent": map[string]any{"agent_id": "017"}}})
	jobs.mu.Lock()
	answered := append([]WazuhAgentRun(nil), jobs.answered...)
	jobs.mu.Unlock()
	if len(answered) != 2 || answered[0].Answer != "running" || answered[1].Status != db.FleetRunSuccess ||
		answered[1].RunID != runID || !strings.Contains(string(answered[1].Result), `"agent_id":"017"`) {
		t.Fatalf("answers %+v", answered)
	}
}

// People can't change, run again or retry a wazuh_agent task through the
// fleet's routes, nor make one.
func TestWazuhAgentTasksAreTheWazuhServicesOnly(t *testing.T) {
	srv, _ := fleetServer(t)
	status, out := createTask(t, srv, map[string]any{"name": "w", "type": FleetTypeWazuhAgent, "targets": "PEERAAA1", "script": wazuhTestJob})
	if status != http.StatusBadRequest || !strings.Contains(out["error"].(string), "Wazuh agent action") {
		t.Fatalf("create: %d %v", status, out)
	}
	taskID, _, err := srv.QueueWazuhAgentTask("", "org-a", "PEERAAA1", "Install the Wazuh agent", json.RawMessage(wazuhTestJob))
	if err != nil {
		t.Fatal(err)
	}
	path := "/api/fleet/tasks/" + strconv.FormatInt(taskID, 10)
	for _, c := range []struct{ method, path, body string }{
		{http.MethodPost, path + "/run", ""},
		{http.MethodPost, path + "/retry", ""},
	} {
		if status, text := asConsole(t, srv, c.method, c.path, c.body); status != http.StatusConflict || !strings.Contains(text, "wazuh_agent_task") {
			t.Errorf("%s %s: %d %s", c.method, c.path, status, text)
		}
	}
	// A change, also one that would make it an ordinary script task, is
	// refused before it applies
	for _, body := range []string{`{"name":"renamed"}`, `{"name":"x","type":"script","script":"echo hi","targets":"PEERAAA1"}`} {
		if status, text := asConsole(t, srv, http.MethodPut, path, body); status != http.StatusConflict || !strings.Contains(text, "wazuh_agent_task") {
			t.Errorf("update %s: %d %s", body, status, text)
		}
	}
	stored, err := srv.db.Fleet().GetFleetTask(taskID)
	if err != nil || stored.Type != FleetTypeWazuhAgent || stored.Name != "Install the Wazuh agent" || stored.Script != wazuhTestJob {
		t.Errorf("the stored task changed: %+v %v", stored, err)
	}
	if status, _ := asConsole(t, srv, http.MethodGet, path, ""); status != http.StatusOK {
		t.Errorf("get: %d", status)
	}
}

// A verified heartbeat that names no response key gets no command: its
// answer goes out in clear, so commands stay queued until a heartbeat
// with a key the device signed comes.
func TestCommandsGoOutOnlyInASealedAnswer(t *testing.T) {
	srv, deviceID, deviceUUID, devicePriv, responsePub, responsePriv := newConnectionModeFixture(t)
	payload := desktopIdentity(deviceID, deviceUUID, "")
	if _, err := srv.queueFleetCommand(deviceID, fleetRunCommand, map[string]any{"run_id": 1, "type": "script", "script": "echo secret-script"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	plain := postHeartbeat(t, srv, deviceID, deviceUUID, sealClientHeartbeat(t, srv, deviceID, devicePriv, 1, payload, nil))
	if raw, _ := json.Marshal(plain); strings.Contains(string(raw), "secret-script") || plain["telemetry_commands"] != nil {
		t.Fatalf("an answer without a response key carries commands: %s", raw)
	}
	if _, sealed := plain["neodesk_envelope"]; sealed {
		t.Fatal("the answer without a response key is sealed: the test doesn't test the plain branch")
	}
	if len(commandsNamed(t, srv.db, deviceID, fleetRunCommand)) != 1 {
		t.Fatal("the command was taken off the queue")
	}
	resp := postHeartbeat(t, srv, deviceID, deviceUUID, sealClientHeartbeat(t, srv, deviceID, devicePriv, 2, payload, responsePub))
	sealed := openSealedHeartbeat(t, srv, resp, responsePriv)
	if commands, _ := sealed["telemetry_commands"].([]any); len(commands) != 1 {
		t.Fatalf("the sealed answer has %v", sealed["telemetry_commands"])
	}
}

// A cancel and a timeout reach the Wazuh service like an answer; a run
// the service withdraws never reaches its device.
func TestWazuhAgentRunEndsReachTheService(t *testing.T) {
	srv, _ := fleetServer(t)
	jobs := &fakeWazuhJobs{}
	srv.SetWazuhAgentJobs(jobs)
	taskID, runID, err := srv.QueueWazuhAgentTask("", "org-a", "PEERAAA1", "Install the Wazuh agent", json.RawMessage(wazuhTestJob))
	if err != nil {
		t.Fatal(err)
	}
	if status, text := asConsole(t, srv, http.MethodPost, "/api/fleet/tasks/"+strconv.FormatInt(taskID, 10)+"/cancel", ""); status != http.StatusOK {
		t.Fatalf("cancel: %d %s", status, text)
	}
	jobs.mu.Lock()
	got := append([]WazuhAgentRun(nil), jobs.answered...)
	jobs.mu.Unlock()
	if len(got) != 1 || got[0].RunID != runID || got[0].Status != db.FleetRunCancelled || got[0].Answer != "" || got[0].NotPickedUp {
		t.Fatalf("after the cancel: %+v", got)
	}
	// A run whose device slept through its day is told apart from one the
	// device started and never finished
	_, runID, err = srv.QueueWazuhAgentTask("", "org-a", "PEERAAA1", "Install the Wazuh agent", json.RawMessage(wazuhTestJob))
	if err != nil {
		t.Fatal(err)
	}
	command := commandsNamed(t, srv.db, "PEERAAA1", fleetRunCommand)[0]
	if err := srv.db.MarkTelemetryCommandRunning("PEERAAA1", command.ID, time.Now().Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	srv.sweepStaleFleetRuns()
	jobs.mu.Lock()
	got = append([]WazuhAgentRun(nil), jobs.answered...)
	jobs.mu.Unlock()
	if len(got) != 2 || got[1].RunID != runID || got[1].Status != db.FleetRunTimeout || !got[1].NotPickedUp {
		t.Fatalf("after the timeout: %+v", got)
	}
	taskID, runID, err = srv.QueueWazuhAgentTask("", "org-a", "PEERBBB2", "Install the Wazuh agent", json.RawMessage(wazuhTestJob))
	if err != nil {
		t.Fatal(err)
	}
	if len(commandsNamed(t, srv.db, "PEERBBB2", fleetRunCommand)) != 1 {
		t.Fatal("no command queued")
	}
	if !srv.WithdrawWazuhAgentRun(taskID, runID, "The connection was switched off.") {
		t.Fatal("not withdrawn")
	}
	if n := len(commandsNamed(t, srv.db, "PEERBBB2", fleetRunCommand)); n != 0 {
		t.Fatalf("%d commands still wait for the device", n)
	}
	if srv.WithdrawWazuhAgentRun(taskID, runID, "again") {
		t.Error("an ended run was withdrawn twice")
	}
}

// A command the Wazuh service holds back stays queued; one it withdraws
// never goes out and its run ends. Without the service nothing goes out.
func TestWazuhAgentCommandsHeldAndWithdrawn(t *testing.T) {
	srv, deviceID, deviceUUID, devicePriv, responsePub, responsePriv := newConnectionModeFixture(t)
	if err := srv.db.CreateOrganization(&db.Organization{ID: "org-w", Name: "W", Slug: "w", CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-w", DeviceID: deviceID}); err != nil {
		t.Fatal(err)
	}
	payload := desktopIdentity(deviceID, deviceUUID, "")
	_, runID, err := srv.QueueWazuhAgentTask("", "org-w", deviceID, "Install the Wazuh agent", json.RawMessage(wazuhTestJob))
	if err != nil {
		t.Fatal(err)
	}
	seq := uint64(0)
	answer := func() []any {
		seq++
		resp := postHeartbeat(t, srv, deviceID, deviceUUID, sealClientHeartbeat(t, srv, deviceID, devicePriv, seq, payload, responsePub))
		commands, _ := openSealedHeartbeat(t, srv, resp, responsePriv)["telemetry_commands"].([]any)
		return commands
	}
	if got := answer(); len(got) != 0 {
		t.Fatalf("without the Wazuh service: %v", got)
	}
	jobs := &fakeWazuhJobs{decide: func(int64) EnrolmentDecision { return EnrolmentHold }}
	srv.SetWazuhAgentJobs(jobs)
	if got := answer(); len(got) != 0 {
		t.Fatalf("held: %v", got)
	}
	if len(commandsNamed(t, srv.db, deviceID, fleetRunCommand)) != 1 {
		t.Fatal("a held command left the queue")
	}
	jobs.mu.Lock()
	jobs.decide = func(id int64) EnrolmentDecision {
		if id != runID {
			t.Errorf("asked about run %d", id)
		}
		return EnrolmentWithdraw
	}
	jobs.mu.Unlock()
	if got := answer(); len(got) != 0 {
		t.Fatalf("withdrawn: %v", got)
	}
	if n := len(commandsNamed(t, srv.db, deviceID, fleetRunCommand)); n != 0 {
		t.Fatalf("%d commands still wait after the withdrawal", n)
	}
}

// A device re-keyed after its heartbeat was checked and before the answer
// picks its commands: the enrolment would be sealed to a response key the
// former signer signed, so the command waits for a heartbeat of the new
// key.
func TestWazuhEnrolmentGoesOnlyToTheSignerOfTheHeartbeat(t *testing.T) {
	srv, deviceID, _, _, _, _ := newConnectionModeFixture(t)
	if err := srv.db.CreateOrganization(&db.Organization{ID: "org-w", Name: "W", Slug: "w", CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-w", DeviceID: deviceID}); err != nil {
		t.Fatal(err)
	}
	_, runID, err := srv.QueueWazuhAgentTask("", "org-w", deviceID, "Install the Wazuh agent", json.RawMessage(wazuhTestJob))
	if err != nil {
		t.Fatal(err)
	}
	srv.SetWazuhAgentJobs(&fakeWazuhJobs{key: strings.Repeat("ab", 32), runID: runID})
	peer, err := srv.db.GetPeer(deviceID)
	if err != nil || peer == nil || len(peer.PK) == 0 {
		t.Fatalf("peer: %v", err)
	}
	signer := append([]byte(nil), peer.PK...)
	if got := srv.wazuhEnrolments(deviceID, srv.telemetryCommandsForDevice(deviceID, everyCommand), signer); len(got) != 1 {
		t.Fatalf("the heartbeat's own signer gets %d commands", len(got))
	}
	// The key is replaced as an approved re-key does: by one that differs
	// whatever the first one's bytes are
	peer.PK = append([]byte{signer[0] ^ 0xff}, signer[1:]...)
	if err := srv.db.UpsertPeer(peer); err != nil {
		t.Fatal(err)
	}
	if got := srv.wazuhEnrolments(deviceID, srv.telemetryCommandsForDevice(deviceID, everyCommand), signer); len(got) != 0 {
		t.Fatalf("the former signer gets %d commands", len(got))
	}
	if got := srv.wazuhEnrolments(deviceID, srv.telemetryCommandsForDevice(deviceID, everyCommand), nil); len(got) != 0 {
		t.Fatalf("an answer without a signer gets %d commands", len(got))
	}
	if len(commandsNamed(t, srv.db, deviceID, fleetRunCommand)) != 1 {
		t.Fatal("the held command left the queue")
	}
}
