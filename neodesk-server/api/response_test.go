package api

import (
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// responseDevice is a fake NeoDesk client that speaks sealed heartbeats.
type responseDevice struct {
	srv          *Server
	id, uuid     string
	priv         ed25519.PrivateKey
	rpub, rpriv  *[32]byte
	seq          uint64
	capabilities []string
}

// newResponseDevice is a device whose verified identity lists caps.
func newResponseDevice(t *testing.T, caps ...string) *responseDevice {
	t.Helper()
	srv, id, uuid, priv, rpub, rpriv := newConnectionModeFixture(t)
	d := &responseDevice{srv: srv, id: id, uuid: uuid, priv: priv, rpub: rpub, rpriv: rpriv, capabilities: caps}
	srv.SetResponseEndpoints(func() (ResponseEndpoints, bool) {
		return ResponseEndpoints{API: "https://desk.example.com", IDServer: "id.example.com", Relay: "relay.example.com:21117"}, true
	})
	d.beat(t, nil)
	return d
}

// beat sends one sealed heartbeat with extra members and answers the
// opened answer.
func (d *responseDevice) beat(t *testing.T, extra map[string]any) map[string]any {
	t.Helper()
	d.seq++
	payload := desktopIdentity(d.id, d.uuid, "")
	payload["capabilities"] = append([]string{"connection-mode.remote-control"}, d.capabilities...)
	for k, v := range extra {
		payload[k] = v
	}
	resp := postHeartbeat(t, d.srv, d.id, d.uuid, sealClientHeartbeat(t, d.srv, d.id, d.priv, d.seq, payload, d.rpub))
	return openSealedHeartbeat(t, d.srv, resp, d.rpriv)
}

// answer sends results in the telemetry of a sealed heartbeat.
func (d *responseDevice) answer(t *testing.T, results ...map[string]any) map[string]any {
	t.Helper()
	return d.beat(t, map[string]any{"telemetry_schema": 1, "telemetry": map[string]any{"results": results}})
}

// commandsOf are the commands named name in a sealed answer.
func commandsOf(sealed map[string]any, name string) []map[string]any {
	var out []map[string]any
	list, _ := sealed["telemetry_commands"].([]any)
	for _, c := range list {
		if cmd, ok := c.(map[string]any); ok && cmd["command"] == name {
			out = append(out, cmd)
		}
	}
	return out
}

func action(t *testing.T, srv *Server, actionID string) *db.ResponseAction {
	t.Helper()
	a, err := srv.db.Response().GetResponseAction(actionID)
	if err != nil || a == nil {
		t.Fatalf("action %s: %v", actionID, err)
	}
	return a
}

// A lock goes only to a device that lists the capability, only in the
// sealed answer, bound to the device and its key; the device's result is
// stored once and the command leaves the queue.
func TestResponseLockIsSealedBoundAndAnsweredOnce(t *testing.T) {
	d := newResponseDevice(t)
	var capErr *ResponseCapabilityError
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen, By: "admin"}); !errors.As(err, &capErr) || capErr.Capability != CapResponseLockScreen {
		t.Fatalf("lock without the capability: %v, want a capability error", err)
	}
	if n := len(commandsNamed(t, d.srv.db, d.id, "response.lock_screen")); n != 0 {
		t.Fatalf("%d lock commands queued for a device that can't lock", n)
	}

	d.capabilities = []string{CapResponseLockScreen}
	d.beat(t, nil)
	a, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen, By: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	stored := commandsNamed(t, d.srv.db, d.id, "response.lock_screen")
	if len(stored) != 1 || strings.Contains(stored[0].Args, "admin") {
		t.Fatalf("stored commands %+v; the name of who asked must not go to the device", stored)
	}
	// A plain answer carries no command
	if plain := d.srv.telemetryCommandsForDevice(d.id, everyCommand); len(d.srv.responseCommands(d.id, plain, nil)) != 0 {
		t.Fatal("a command went to an answer without a signer")
	}
	sealed := d.beat(t, nil)
	cmds := commandsOf(sealed, "response.lock_screen")
	if len(cmds) != 1 {
		t.Fatalf("sealed answer has %d lock commands", len(cmds))
	}
	args := cmds[0]["args"].(map[string]any)
	if args["action_id"] != a.ActionID || args["device_id"] != d.id || args["v"] != float64(1) ||
		args["key_fp"] != responseKeyFP(d.priv.Public().(ed25519.PublicKey)) || args["server_time"] == nil || args["expires_at"] == nil {
		t.Fatalf("args %v", args)
	}
	if _, ok := args["by"]; ok {
		t.Fatal("the command names who asked")
	}

	result := map[string]any{"id": cmds[0]["id"], "status": "ok", "result": map[string]any{
		"v": 1, "action_id": a.ActionID, "outcome": "done", "data": map[string]any{"locked": 1}}}
	if again := d.answer(t, result); len(commandsOf(again, "response.lock_screen")) != 0 {
		t.Fatal("the answered command was handed out again")
	}
	got := action(t, d.srv, a.ActionID)
	if got.Status != db.ResponseDone || !strings.Contains(got.Result, `"locked":1`) {
		t.Fatalf("action %+v", got)
	}
	// A repeated answer changes nothing
	result["status"] = "error"
	d.answer(t, result)
	if again := action(t, d.srv, a.ActionID); again.Status != db.ResponseDone || again.FinishedAt != got.FinishedAt {
		t.Fatalf("a second answer changed the action: %+v", again)
	}
}

// A command bound to a key the device no longer has is withdrawn, never
// sent to the new key.
func TestResponseCommandIsWithdrawnAfterARekey(t *testing.T) {
	d := newResponseDevice(t, CapResponseLockScreen)
	a, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen})
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	peer, _ := d.srv.db.GetPeer(d.id)
	peer.PK = pub
	if err := d.srv.db.UpsertPeer(peer); err != nil {
		t.Fatal(err)
	}
	d.priv = priv
	if sealed := d.beat(t, nil); len(commandsOf(sealed, "response.lock_screen")) != 0 {
		t.Fatal("a command bound to the old key went to the new one")
	}
	if got := action(t, d.srv, a.ActionID); got.Status != db.ResponseWithdrawn || got.Code != "device_rekeyed" {
		t.Fatalf("action %+v, want withdrawn device_rekeyed", got)
	}
}

// A one-shot action nobody fetched in time expires and is never handed
// out after.
func TestResponseCommandExpiresWhenLate(t *testing.T) {
	d := newResponseDevice(t, CapResponseLockScreen)
	a, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen})
	if err != nil {
		t.Fatal(err)
	}
	d.srv.sweepResponse(time.Now().Add(responseOneShotWait - time.Minute))
	if got := action(t, d.srv, a.ActionID); got.Status != db.ResponsePending {
		t.Fatalf("an action within its time is %s", got.Status)
	}
	d.srv.sweepResponse(time.Now().Add(responseOneShotWait + time.Minute))
	if got := action(t, d.srv, a.ActionID); got.Status != db.ResponseExpired {
		t.Fatalf("a late action is %s, want expired", got.Status)
	}
	if sealed := d.beat(t, nil); len(commandsOf(sealed, "response.lock_screen")) != 0 {
		t.Fatal("an expired command was handed out")
	}
}

// A message checks its limits, runs while its window is shown and is
// done when the user confirms it; the confirmation comes back.
func TestResponseMessageRunsUntilConfirmed(t *testing.T) {
	d := newResponseDevice(t, CapResponseMessage)
	for _, bad := range []ResponseRequest{
		{Title: "", Text: "x"}, {Title: strings.Repeat("t", responseTitleMax+1), Text: "x"},
		{Title: "t", Text: strings.Repeat("x", responseTextMax+1)}, {Title: "a\x07b", Text: "x"},
		{Title: "t", Text: "x", WaitSeconds: 10},
	} {
		bad.DeviceID, bad.Kind = d.id, db.ResponseMessage
		var inv *ResponseInvalidError
		if _, err := d.srv.IssueResponse(bad); !errors.As(err, &inv) {
			t.Fatalf("message %+v: %v, want refused", bad, err)
		}
	}
	a, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseMessage, Title: "Please call IT",
		Text: "Your computer was locked.\nCall 555.", WaitSeconds: 600})
	if err != nil {
		t.Fatal(err)
	}
	cmds := commandsOf(d.beat(t, nil), "response.message")
	if len(cmds) != 1 {
		t.Fatalf("%d message commands", len(cmds))
	}
	args := cmds[0]["args"].(map[string]any)
	if args["title"] != "Please call IT" || args["text"] != "Your computer was locked.\nCall 555." || args["wait_seconds"] != float64(600) {
		t.Fatalf("args %v", args)
	}
	shown := "2026-12-07T10:00:00.000Z"
	d.answer(t, map[string]any{"id": cmds[0]["id"], "status": "running", "result": map[string]any{"v": 1, "action_id": a.ActionID,
		"data": map[string]any{"shown_at": shown}}})
	if got := action(t, d.srv, a.ActionID); got.Status != db.ResponseRunning || got.ShownAt != shown {
		t.Fatalf("shown message %+v", got)
	}
	if again := d.beat(t, nil); len(commandsOf(again, "response.message")) != 0 {
		t.Fatal("a shown message was handed out again")
	}
	d.answer(t, map[string]any{"id": cmds[0]["id"], "status": "ok", "result": map[string]any{"v": 1, "action_id": a.ActionID,
		"outcome": "done", "data": map[string]any{"shown_at": shown, "confirmed_at": "2026-12-07T10:01:00.000Z"}}})
	if got := action(t, d.srv, a.ActionID); got.Status != db.ResponseDone || !strings.Contains(got.Result, "confirmed_at") {
		t.Fatalf("confirmed message %+v", got)
	}
}

// The lasting state goes with every sealed answer; a revision the device
// never reported before a newer one is superseded, the newer one done.
func TestResponseStateSettlesByRevision(t *testing.T) {
	d := newResponseDevice(t, CapResponseBlockSessions, CapResponseIsolate)
	if st := d.beat(t, nil)["response_state"].(map[string]any); st["revision"] != float64(0) || st["isolation"] != nil || st["block_sessions"] != nil {
		t.Fatalf("state before any action %v", st)
	}
	block, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseBlockSessions, By: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseBlockSessions}); !errors.Is(err, ErrResponseNoChange) {
		t.Fatalf("a second block: %v", err)
	}
	st := d.beat(t, nil)["response_state"].(map[string]any)
	if st["revision"] != float64(1) || st["block_sessions"] == nil || st["device_id"] != d.id || st["key_fp"] == "" {
		t.Fatalf("state after the block %v", st)
	}
	d.beat(t, map[string]any{"response_report": map[string]any{"v": 1, "revision": 1, "outcome": "done", "blocked": true}})
	if got := action(t, d.srv, block.ActionID); got.Status != db.ResponseDone {
		t.Fatalf("block %+v", got)
	}

	// Isolated and released while the device was away
	isolate, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseIsolate, Until: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	release, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseRelease})
	if err != nil {
		t.Fatal(err)
	}
	st = d.beat(t, nil)["response_state"].(map[string]any)
	if st["revision"] != float64(3) || st["isolation"] != nil {
		t.Fatalf("state after isolate and release %v", st)
	}
	d.beat(t, map[string]any{"response_report": map[string]any{"v": 1, "revision": 3, "outcome": "done", "blocked": true}})
	if got := action(t, d.srv, isolate.ActionID); got.Status != db.ResponseSuperseded {
		t.Fatalf("isolate %+v, want superseded", got)
	}
	if got := action(t, d.srv, release.ActionID); got.Status != db.ResponseDone {
		t.Fatalf("release %+v", got)
	}
}

// An isolation carries the allow list, with the API as the device reached
// it, and is done only when the device says it is isolated.
func TestResponseIsolationCarriesItsAllowList(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate)
	d.srv.cfg.RelayServers = "relay2.example.com:21117"
	if err := d.srv.db.SaveTelemetrySnapshot(&db.TelemetrySnapshot{DeviceID: d.id, Kind: "wazuh_agent", Status: "ok",
		Payload: `{"manager":"wazuh.example.com:1514"}`, CollectedAt: httpx.StoredTime("2026-12-07T00:00:00Z")}); err != nil {
		t.Fatal(err)
	}
	a, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseIsolate})
	if err != nil {
		t.Fatal(err)
	}
	st := d.beat(t, nil)["response_state"].(map[string]any)
	iso, _ := st["isolation"].(map[string]any)
	allow, _ := iso["allow"].(map[string]any)
	raw, _ := json.Marshal(allow["entries"])
	var entries []allowEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		t.Fatal(err)
	}
	has := func(role, host string, port int) bool {
		for _, e := range entries {
			for _, p := range e.Ports {
				if e.Role == role && e.Host == host && p.Port == port && p.Proto == "tcp" {
					return true
				}
			}
		}
		return false
	}
	// The public endpoints, not the address the heartbeat came in on
	if !has("api", "desk.example.com", 443) || !has("signal", "id.example.com", 21116) || !has("relay", "relay.example.com", 21117) ||
		!has("relay", "relay2.example.com", 21117) || !has("wazuh_manager", "wazuh.example.com", 1514) || has("api", "example.com", 80) {
		t.Fatalf("allow list %s", raw)
	}
	if v, _ := allow["version"].(string); len(v) != 64 {
		t.Fatalf("allow version %q", allow["version"])
	}
	d.beat(t, map[string]any{"response_report": map[string]any{"v": 1, "revision": 1, "outcome": "done", "isolated": false}})
	if got := action(t, d.srv, a.ActionID); got.Status != db.ResponseFailed || got.Code != "not_isolated" {
		t.Fatalf("an isolation the device doesn't hold is %+v", got)
	}
}

// What the device released by itself is taken back on the server with a
// new revision.
func TestResponseReleasedOnTheDeviceEndsTheServersState(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate)
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseIsolate}); err != nil {
		t.Fatal(err)
	}
	d.beat(t, map[string]any{"response_report": map[string]any{"v": 1, "revision": 1, "outcome": "done", "isolated": true, "confirmed": true}})
	d.beat(t, map[string]any{"response_report": map[string]any{"v": 1, "revision": 1, "outcome": "done", "isolated": false, "released_by": "local_admin"}})
	st, err := d.srv.db.Response().GetResponseState(d.id)
	if err != nil || st == nil || st.Isolated || st.Revision != 2 {
		t.Fatalf("state %+v (%v), want released at revision 2", st, err)
	}
	if wire := d.beat(t, nil)["response_state"].(map[string]any); wire["isolation"] != nil || wire["revision"] != float64(2) {
		t.Fatalf("answer still isolates: %v", wire)
	}
}

// An old client gets its sessions ended by the disconnect it obeys, and
// the action is done when its heartbeat lists them no more.
func TestOldClientEndSessionsGoesAsDisconnect(t *testing.T) {
	d := newResponseDevice(t)
	d.beat(t, map[string]any{"conns": []int{5, 7}})
	a, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseEndSessions})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(commandsNamed(t, d.srv.db, d.id, "response.end_sessions")); n != 0 {
		t.Fatalf("%d typed commands for an old client", n)
	}
	sealed := d.beat(t, map[string]any{"conns": []int{5, 7}})
	raw, _ := json.Marshal(sealed["disconnect"])
	if string(raw) != "[5,7]" {
		t.Fatalf("disconnect %s, want [5,7]", raw)
	}
	d.beat(t, map[string]any{})
	if got := action(t, d.srv, a.ActionID); got.Status != db.ResponseDone || got.Result != `{"ended":2,"verified":true}` {
		t.Fatalf("action %+v", got)
	}
}

// A new client gets the typed command and no disconnect.
func TestNewClientEndSessionsIsTyped(t *testing.T) {
	d := newResponseDevice(t, CapResponseEndSessions)
	d.beat(t, map[string]any{"conns": []int{5}})
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseEndSessions}); err != nil {
		t.Fatal(err)
	}
	sealed := d.beat(t, map[string]any{"conns": []int{5}})
	if sealed["disconnect"] != nil || len(commandsOf(sealed, "response.end_sessions")) != 1 {
		t.Fatalf("answer %v", sealed)
	}
}

type fakeNudger struct {
	mu  sync.Mutex
	ids []string
}

func (f *fakeNudger) NudgeDevice(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ids = append(f.ids, id)
	return true
}

// Only a device that takes the nudge is nudged.
func TestResponseNudgesOnlyDevicesThatTakeIt(t *testing.T) {
	d := newResponseDevice(t, CapResponseLockScreen)
	n := &fakeNudger{}
	d.srv.SetNudger(n)
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen}); err != nil {
		t.Fatal(err)
	}
	if len(n.ids) != 0 {
		t.Fatalf("nudged %v without the capability", n.ids)
	}
	d.capabilities = append(d.capabilities, CapHeartbeatNudge)
	d.beat(t, nil)
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen}); err != nil {
		t.Fatal(err)
	}
	if len(n.ids) != 1 || n.ids[0] != d.id {
		t.Fatalf("nudged %v", n.ids)
	}
}

// A result that names another action than its command's is not taken as
// that command's result.
func TestResponseResultMustNameItsAction(t *testing.T) {
	d := newResponseDevice(t, CapResponseLockScreen)
	a, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen})
	if err != nil {
		t.Fatal(err)
	}
	cmds := commandsOf(d.beat(t, nil), "response.lock_screen")
	if len(cmds) != 1 {
		t.Fatalf("%d lock commands", len(cmds))
	}
	d.answer(t, map[string]any{"id": cmds[0]["id"], "status": "ok", "result": map[string]any{
		"v": 1, "action_id": strings.Repeat("0", 32), "outcome": "done"}})
	if got := action(t, d.srv, a.ActionID); got.Status != db.ResponseFailed || got.Code != "invalid_result" {
		t.Fatalf("action %+v, want failed invalid_result", got)
	}
}
