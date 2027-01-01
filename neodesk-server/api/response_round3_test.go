package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// isolationOf is the isolation of a sealed answer's response_state.
func isolationOf(t *testing.T, answer map[string]any) map[string]any {
	t.Helper()
	st, ok := answer["response_state"].(map[string]any)
	if !ok {
		t.Fatalf("answer without response_state: %v", answer)
	}
	iso, ok := st["isolation"].(map[string]any)
	if !ok {
		t.Fatalf("state without an isolation: %v", st)
	}
	return iso
}

// The allow list is stored when the isolation is issued: endpoints that go
// away before the device's first heartbeat still leave it its list.
func TestIsolationStoresItsAllowListWhenIssued(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate)
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseIsolate}); err != nil {
		t.Fatal(err)
	}
	st, _ := d.srv.db.Response().GetResponseState(d.id)
	if st.AllowList == "" || len(st.AllowVersion) != 64 {
		t.Fatalf("isolation stored without its list: %+v", st)
	}
	d.srv.SetResponseEndpoints(nil)
	allow, _ := isolationOf(t, d.beat(t, nil))["allow"].(map[string]any)
	entries, _ := allow["entries"].([]any)
	if allow["version"] != st.AllowVersion || len(entries) == 0 {
		t.Fatalf("first answer without endpoints: %v", allow)
	}
}

// A release clears the stored list, so the next isolation never sends a
// list left over from the one before.
func TestReleaseClearsTheStoredAllowList(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate)
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseIsolate}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseRelease}); err != nil {
		t.Fatal(err)
	}
	if st, _ := d.srv.db.Response().GetResponseState(d.id); st.AllowList != "" || st.AllowVersion != "" {
		t.Fatalf("released state keeps a list: %+v", st)
	}
	// The device's own release clears it as well
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseIsolate}); err != nil {
		t.Fatal(err)
	}
	d.beat(t, map[string]any{"response_report": map[string]any{"v": 1, "revision": 3, "outcome": "done",
		"isolated": false, "released_by": "local_admin"}})
	if st, _ := d.srv.db.Response().GetResponseState(d.id); st.Isolated || st.AllowList != "" || st.AllowVersion != "" {
		t.Fatalf("state after the device's release: %+v", st)
	}
}

// An isolation taken from the device's report on a server that can't build
// a list goes out with allow null and the device's version kept, not as a
// 503 on every heartbeat.
func TestAdoptedIsolationWithoutEndpointsKeepsTheDevicesList(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate)
	d.srv.SetResponseEndpoints(nil)
	version := "ab12000000000000000000000000000000000000000000000000000000000000"
	d.beat(t, map[string]any{"response_report": map[string]any{"v": 1, "revision": 4, "outcome": "done",
		"isolated": true, "confirmed": true, "allow_version": version}})
	st, _ := d.srv.db.Response().GetResponseState(d.id)
	if !st.Isolated || st.AllowVersion != version || st.AllowList != "" {
		t.Fatalf("adopted state %+v", st)
	}
	answer := d.beat(t, nil)
	if answer["error"] != nil {
		t.Fatalf("answer %v", answer)
	}
	if iso := isolationOf(t, answer); iso["allow"] != nil {
		t.Fatalf("adopted isolation sent a list: %v", iso)
	}
}

// A higher report doesn't end the action of a part still in force as
// superseded: the action waits for the report of the server's revision
// and settles by it. An action whose part is gone is still superseded.
func TestActionOfAPartInForceIsNotSuperseded(t *testing.T) {
	d := newResponseDevice(t, CapResponseBlockSessions, CapResponseIsolate)
	block, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseBlockSessions, By: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	iso, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseIsolate, By: "carol"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseRelease, By: "carol"}); err != nil {
		t.Fatal(err)
	}
	// A server restored from a backup: the device is at revision 5
	d.beat(t, map[string]any{"response_report": map[string]any{"v": 1, "revision": 5, "outcome": "done"}})
	if got := action(t, d.srv, block.ActionID); got.Status != db.ResponsePending {
		t.Fatalf("block still in force ended %s", got.Status)
	}
	if got := action(t, d.srv, iso.ActionID); got.Status != db.ResponseSuperseded {
		t.Fatalf("released isolation's action %s, want superseded", got.Status)
	}
	st, _ := d.srv.db.Response().GetResponseState(d.id)
	if st.Revision != 6 || st.BlockActionID != block.ActionID {
		t.Fatalf("state %+v", st)
	}
	d.beat(t, map[string]any{"response_report": map[string]any{"v": 1, "revision": 6, "outcome": "done", "blocked": true}})
	if got := action(t, d.srv, block.ActionID); got.Status != db.ResponseDone {
		t.Fatalf("block after the device applied it: %s %s", got.Status, got.Code)
	}
}

// The API's own telemetry route refuses the file tools for a blocked
// device, whoever asks; service control and ending a process stay open.
func TestBlockRefusesTheAPIsFileTelemetry(t *testing.T) {
	d := newResponseDevice(t)
	admin := Identity{Username: "apikey:console-bridge", Role: "admin"}
	path := "/api/peers/" + d.id + "/telemetry/command"
	files := []string{`{"command":"files.browse","args":{"path":"/"}}`, `{"command":"files.read","args":{"path":"/etc/hosts"}}`}
	repair := []string{`{"command":"process.terminate","args":{"pid":4242}}`, `{"command":"service.control","args":{"name":"sshd","action":"restart"}}`}
	for _, body := range files {
		if code, out := callAs(t, d.srv, admin, http.MethodPost, path, body); code != http.StatusAccepted {
			t.Fatalf("%s before any block: %d %s", body, code, out)
		}
	}
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseBlockSessions}); err != nil {
		t.Fatal(err)
	}
	for _, body := range files {
		if code, out := callAs(t, d.srv, admin, http.MethodPost, path, body); code != http.StatusConflict || !strings.Contains(out, `"sessions_blocked"`) {
			t.Errorf("%s to a blocked device: %d %s", body, code, out)
		}
	}
	for _, body := range repair {
		if code, out := callAs(t, d.srv, admin, http.MethodPost, path, body); code != http.StatusAccepted {
			t.Errorf("%s, a repair command, to a blocked device: %d %s", body, code, out)
		}
	}
}

// A response command's outer expires_at is the sealed args' value, in the
// same form, whatever the queue stored.
func TestResponseCommandsOuterExpiryIsTheSealedOne(t *testing.T) {
	d := newResponseDevice(t, CapResponseLockScreen)
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen}); err != nil {
		t.Fatal(err)
	}
	queued, err := d.srv.db.PendingTelemetryCommandsAfter(d.id, 0, 10)
	if err != nil || len(queued) != 1 {
		t.Fatalf("queued %v (%v)", queued, err)
	}
	peer, _ := d.srv.db.GetPeer(d.id)
	// An outer expiry in another form than the sealed one
	in := []queuedTelemetryCommand{{ID: queued[0].ID, Command: queued[0].Command, Args: json.RawMessage(queued[0].Args),
		Expires: "2026-12-07 20:00:00 +0000 UTC"}}
	out := d.srv.responseCommands(d.id, in, peer.PK)
	if len(out) != 1 {
		t.Fatalf("commands %v", out)
	}
	var args map[string]any
	_ = json.Unmarshal(out[0].Args, &args)
	if out[0].Expires != args["expires_at"] {
		t.Fatalf("outer expires_at %q, sealed %v", out[0].Expires, args["expires_at"])
	}
}

// A one-shot action expires on a whole second, as the queue stores it, so
// the stored and the sealed expiry are the same time.
func TestResponseCommandExpiresOnAWholeSecond(t *testing.T) {
	d := newResponseDevice(t, CapResponseLockScreen)
	a, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen})
	if err != nil {
		t.Fatal(err)
	}
	expires, err := time.Parse(time.RFC3339Nano, a.ExpiresAt)
	if err != nil || expires.Nanosecond() != 0 {
		t.Fatalf("action expires at %q", a.ExpiresAt)
	}
	cmds := commandsOf(d.beat(t, nil), "response.lock_screen")
	if len(cmds) != 1 {
		t.Fatalf("commands %v", cmds)
	}
	args, _ := cmds[0]["args"].(map[string]any)
	if sealed, _ := args["expires_at"].(string); !strings.HasSuffix(sealed, ".000Z") {
		t.Fatalf("sealed expires_at %v", args["expires_at"])
	}
}

// Loopback and unspecified relay addresses stay out of the allow list.
func TestAllowListLeavesOutLoopbackRelays(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate)
	d.srv.SetResponseEndpoints(func() (ResponseEndpoints, bool) {
		return ResponseEndpoints{API: "https://desk.example.com", IDServer: "id.example.com", Relay: "127.0.0.1:21117",
			SetByAdmin: true, APISetByAdmin: true}, true
	})
	d.srv.cfg.RelayServers = "relay2.example.com:21117,[::1]:21117,0.0.0.0:21117,localhost:21117"
	entries, _, err := d.srv.responseAllowList(d.id)
	if err != nil {
		t.Fatal(err)
	}
	relays := []string{}
	for _, e := range entries {
		if e.Role == "relay" {
			relays = append(relays, e.Host)
		}
	}
	if len(relays) != 1 || relays[0] != "relay2.example.com" {
		t.Fatalf("relay entries %v", relays)
	}
}
