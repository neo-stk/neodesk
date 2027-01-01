package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// plainBeat sends a heartbeat without an envelope, as anyone who knows the
// device's id and uuid can, and answers the decoded answer.
func plainBeat(t *testing.T, d *responseDevice, extra map[string]any) map[string]any {
	t.Helper()
	body := map[string]any{"id": d.id, "uuid": d.uuid}
	for k, v := range extra {
		body[k] = v
	}
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/api/heartbeat", bytes.NewReader(raw))
	req.RemoteAddr = "198.51.100.11:1234"
	rec := httptest.NewRecorder()
	d.srv.handleClientHeartbeat(rec, req)
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("plain heartbeat %d %s", rec.Code, rec.Body.String())
	}
	return out
}

// A plain heartbeat can't steer or finish the end-sessions action of a
// device that signs its heartbeats: only verified heartbeats name its
// connections and get the disconnect.
func TestPlainHeartbeatCantFakeEndSessions(t *testing.T) {
	d := newResponseDevice(t)
	d.beat(t, map[string]any{"conns": []int{5, 7}})
	a, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseEndSessions})
	if err != nil {
		t.Fatal(err)
	}
	if out := plainBeat(t, d, map[string]any{"conns": []int{99}}); out["disconnect"] != nil {
		t.Fatalf("a plain heartbeat got disconnect %v", out["disconnect"])
	}
	plainBeat(t, d, nil)
	if got := action(t, d.srv, a.ActionID); got.Status != db.ResponsePending || got.LegacyConns != "" {
		t.Fatalf("plain heartbeats changed the action: %+v", got)
	}
	raw, _ := json.Marshal(d.beat(t, map[string]any{"conns": []int{5, 7}})["disconnect"])
	if string(raw) != "[5,7]" {
		t.Fatalf("verified heartbeat's disconnect %s", raw)
	}
	d.beat(t, nil)
	if got := action(t, d.srv, a.ActionID); got.Status != db.ResponseDone || got.Result != `{"ended":2,"verified":true}` {
		t.Fatalf("action %+v", got)
	}
}

// A client that never signed keeps the plain path, and its result says
// it is unverified.
func TestUnsignedClientEndSessionsIsMarkedUnverified(t *testing.T) {
	signed := newResponseDevice(t)
	// A device row without a key: a client that never signed
	d := &responseDevice{srv: signed.srv, id: "PLAINDEV1", uuid: "dXVpZC1wbGFpbg"}
	if err := d.srv.db.UpsertPeer(&db.Peer{ID: d.id, UUID: d.uuid}); err != nil {
		t.Fatal(err)
	}
	if p, _ := d.srv.db.GetPeer(d.id); p == nil || len(p.PK) != 0 {
		t.Fatalf("peer %+v", p)
	}
	plainBeat(t, d, map[string]any{"conns": []int{3}})
	a, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseEndSessions})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(plainBeat(t, d, map[string]any{"conns": []int{3}})["disconnect"])
	if string(raw) != "[3]" {
		t.Fatalf("disconnect %s", raw)
	}
	plainBeat(t, d, nil)
	if got := action(t, d.srv, a.ActionID); got.Status != db.ResponseDone || got.Result != `{"ended":1,"verified":false}` {
		t.Fatalf("action %+v", got)
	}
}

// Neither commands nor the state go into the answer to a plain heartbeat,
// and a report in a plain heartbeat is not read.
func TestPlainHeartbeatGetsNoResponseAndSendsNoReport(t *testing.T) {
	d := newResponseDevice(t, CapResponseLockScreen, CapResponseIsolate)
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseIsolate}); err != nil {
		t.Fatal(err)
	}
	out := plainBeat(t, d, map[string]any{"response_report": map[string]any{"v": 1, "revision": 1, "outcome": "done",
		"isolated": false, "released_by": "local_admin"}})
	if out["telemetry_commands"] != nil || out["response_state"] != nil || out["neodesk_envelope"] != nil {
		t.Fatalf("plain answer %v", out)
	}
	st, err := d.srv.db.Response().GetResponseState(d.id)
	if err != nil || st == nil || !st.Isolated || st.Report != "" {
		t.Fatalf("a plain report changed the state: %+v (%v)", st, err)
	}
}

// A device that reports a higher revision than the server has (a restored
// server, a device deleted and added again) has its state taken as in
// force, above its revision, so the server's next change reaches it.
func TestHigherReportedRevisionIsTakenAsInForce(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate, CapResponseBlockSessions)
	d.beat(t, map[string]any{"response_report": map[string]any{"v": 1, "revision": 7, "outcome": "done",
		"isolated": true, "isolated_since": "2026-12-07T10:00:00.000Z", "confirmed": true, "blocked": true,
		"blocked_since": "2026-12-07T09:00:00.000Z"}})
	st, err := d.srv.db.Response().GetResponseState(d.id)
	if err != nil || st == nil || st.Revision != 8 || !st.Isolated || !st.Blocked || st.IsolatedBy != ResponseFoundOnDevice ||
		st.IsolatedSince != "2026-12-07T10:00:00Z" {
		t.Fatalf("state %+v (%v)", st, err)
	}
	wire := d.beat(t, nil)["response_state"].(map[string]any)
	if wire["revision"] != float64(8) || wire["isolation"] == nil || wire["block_sessions"] == nil {
		t.Fatalf("answer %v", wire)
	}
	release, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseRelease})
	if err != nil || release.Revision != 9 {
		t.Fatalf("release %+v (%v)", release, err)
	}
	// A lower report changes nothing
	d.beat(t, map[string]any{"response_report": map[string]any{"v": 1, "revision": 3, "outcome": "done"}})
	if st, _ := d.srv.db.Response().GetResponseState(d.id); st.Revision != 9 || !st.Blocked {
		t.Fatalf("a lower report moved the state: %+v", st)
	}
}

// A release the device reports ends an isolation on the server, never the
// server's block, and only for the server's current revision.
func TestDeviceReleaseNeverLiftsTheBlock(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate, CapResponseBlockSessions)
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseIsolate}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseBlockSessions}); err != nil {
		t.Fatal(err)
	}
	// A release that names an older revision is not taken
	d.beat(t, map[string]any{"response_report": map[string]any{"v": 1, "revision": 1, "outcome": "done",
		"isolated": false, "released_by": "local_admin"}})
	if st, _ := d.srv.db.Response().GetResponseState(d.id); !st.Isolated || st.Revision != 2 {
		t.Fatalf("a release of an old revision was taken: %+v", st)
	}
	d.beat(t, map[string]any{"response_report": map[string]any{"v": 1, "revision": 2, "outcome": "done",
		"isolated": false, "blocked": false, "released_by": "local_admin"}})
	st, _ := d.srv.db.Response().GetResponseState(d.id)
	if st.Isolated || !st.Blocked || st.Revision != 3 {
		t.Fatalf("state after the device's release %+v", st)
	}
}

// Isolation is refused when the server can't name its public endpoints.
func TestIsolationNeedsThePublicEndpoints(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate)
	d.srv.SetResponseEndpoints(func() (ResponseEndpoints, bool) { return ResponseEndpoints{}, false })
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseIsolate}); !errors.Is(err, ErrResponseServerAddress) {
		t.Fatalf("isolate without endpoints: %v", err)
	}
	d.srv.SetResponseEndpoints(func() (ResponseEndpoints, bool) {
		return ResponseEndpoints{API: "https://desk.example.com", IDServer: "id.example.com"}, true
	})
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseIsolate}); err != nil {
		t.Fatal(err)
	}
}

// Message texts refuse format characters as well as control characters.
func TestMessageRefusesFormatCharacters(t *testing.T) {
	d := newResponseDevice(t, CapResponseMessage)
	for _, title := range []string{"Pay ‮TI ruoy", "zero​width", "bell\a"} {
		var inv *ResponseInvalidError
		if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseMessage, Title: title, Text: "x"}); !errors.As(err, &inv) {
			t.Fatalf("title %q: %v, want refused", title, err)
		}
	}
	if got := plainText("Grüße, ok", 80, false); !got {
		t.Fatal("plain letters refused")
	}
}

// At most 20 actions wait for one device.
func TestOpenActionsPerDeviceAreCapped(t *testing.T) {
	d := newResponseDevice(t, CapResponseLockScreen)
	for i := range responseOpenMax {
		if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen}); err != nil {
			t.Fatalf("lock %d: %v", i, err)
		}
	}
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen}); !errors.Is(err, ErrResponseTooMany) {
		t.Fatalf("lock past the cap: %v", err)
	}
}

// Adoption only adds: a higher report without the block leaves the
// server's block in force (and its who and action); a part the server
// lacks is added with a fresh action id.
func TestAdoptionNeverTakesAwayTheServersState(t *testing.T) {
	d := newResponseDevice(t, CapResponseBlockSessions, CapResponseIsolate)
	block, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseBlockSessions, By: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	var adopted atomic.Int64
	d.srv.SetResponseEndAudit(func(e ResponseEndEvent) {
		if strings.Contains(e.Details, "found_on_device") {
			adopted.Add(1)
		}
	})
	d.beat(t, map[string]any{"response_report": map[string]any{"v": 1, "revision": 2, "outcome": "done", "blocked": false, "isolated": false}})
	st, _ := d.srv.db.Response().GetResponseState(d.id)
	if !st.Blocked || st.BlockedBy != "alice" || st.BlockActionID != block.ActionID || st.Revision != 3 {
		t.Fatalf("a higher report took the block away: %+v", st)
	}
	if n := adopted.Load(); n != 0 {
		t.Fatalf("an adoption that changed nothing was announced %d times", n)
	}
	d.beat(t, map[string]any{"response_report": map[string]any{"v": 1, "revision": 5, "outcome": "done", "blocked": true,
		"isolated": true, "confirmed": true}})
	st, _ = d.srv.db.Response().GetResponseState(d.id)
	if !st.Isolated || st.IsolatedBy != ResponseFoundOnDevice || len(st.IsolateActionID) != 32 || st.Revision != 6 || st.BlockActionID != block.ActionID {
		t.Fatalf("adopted isolation %+v", st)
	}
	if n := adopted.Load(); n != 1 {
		t.Fatalf("adding a part was announced %d times, want 1", n)
	}
}

// A client that registered a key but never sealed a heartbeat keeps the
// plain disconnect path, marked unverified.
func TestKeyedClientThatNeverSealedGetsDisconnect(t *testing.T) {
	srv, id, uuid, _, _, _ := newConnectionModeFixture(t)
	d := &responseDevice{srv: srv, id: id, uuid: uuid}
	if p, _ := srv.db.GetPeer(id); p == nil || len(p.PK) == 0 {
		t.Fatal("the fixture's device has no key")
	}
	plainBeat(t, d, map[string]any{"conns": []int{3}})
	a, err := srv.IssueResponse(ResponseRequest{DeviceID: id, Kind: db.ResponseEndSessions})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(plainBeat(t, d, map[string]any{"conns": []int{3}})["disconnect"])
	if string(raw) != "[3]" {
		t.Fatalf("disconnect %s, want [3]", raw)
	}
	plainBeat(t, d, nil)
	if got := action(t, srv, a.ActionID); got.Status != db.ResponseDone || got.Result != `{"ended":1,"verified":false}` {
		t.Fatalf("action %+v", got)
	}
}

// The answer to a paused heartbeat carries the state like any other.
func TestPausedAnswerCarriesTheState(t *testing.T) {
	d := newResponseDevice(t, CapResponseBlockSessions)
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseBlockSessions}); err != nil {
		t.Fatal(err)
	}
	st, _ := d.beat(t, map[string]any{"paused": true})["response_state"].(map[string]any)
	if st == nil || st["block_sessions"] == nil {
		t.Fatalf("paused answer without the state: %v", st)
	}
}

// The view says when the device no longer enforces the server's block.
func TestViewSaysTheDeviceNoLongerEnforcesTheBlock(t *testing.T) {
	d := newResponseDevice(t, CapResponseBlockSessions)
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseBlockSessions}); err != nil {
		t.Fatal(err)
	}
	view := func() any {
		_, v := callResponse(t, d.srv, http.MethodGet, d.id, "super_admin", "", nil)
		return v["state"].(map[string]any)["block_on_device"]
	}
	d.beat(t, map[string]any{"response_report": map[string]any{"v": 1, "revision": 1, "outcome": "done", "blocked": true}})
	if got := view(); got != "yes" {
		t.Fatalf("block_on_device %v, want yes", got)
	}
	d.beat(t, map[string]any{"response_report": map[string]any{"v": 1, "revision": 1, "outcome": "done", "blocked": false, "released_by": "local_admin"}})
	if got := view(); got != "no" {
		t.Fatalf("block_on_device %v, want no", got)
	}
}

// failingStates is a database whose response state can't be read.
type failingStates struct{ db.Database }

func (f failingStates) Response() db.ResponseStore { return failingStore{f.Database.Response()} }

type failingStore struct{ db.ResponseStore }

func (failingStore) GetResponseState(string) (*db.ResponseState, error) {
	return nil, errors.New("disk on fire")
}

// A state that can't be read fails the heartbeat answer instead of a
// sealed answer without it (which the device would count as a silent
// server).
func TestUnreadableStateFailsTheAnswer(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate)
	d.srv.db = failingStates{d.srv.db}
	d.seq++
	payload := desktopIdentity(d.id, d.uuid, "")
	payload["capabilities"] = []string{CapResponseIsolate}
	resp := postHeartbeat(t, d.srv, d.id, d.uuid, sealClientHeartbeat(t, d.srv, d.id, d.priv, d.seq, payload, d.rpub))
	if resp["neodesk_envelope"] != nil || resp["error"] != "response_state_unavailable" {
		t.Fatalf("answer with an unreadable state: %v", resp)
	}
}

// When the endpoints go away while a device is isolated, the last list
// that was built goes out instead of failing the answer.
func TestIsolationKeepsItsLastAllowList(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate)
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseIsolate}); err != nil {
		t.Fatal(err)
	}
	first := d.beat(t, nil)["response_state"].(map[string]any)["isolation"].(map[string]any)["allow"].(map[string]any)
	d.srv.SetResponseEndpoints(nil)
	st, _ := d.beat(t, nil)["response_state"].(map[string]any)
	iso, _ := st["isolation"].(map[string]any)
	allow, _ := iso["allow"].(map[string]any)
	if allow == nil || allow["version"] != first["version"] {
		t.Fatalf("answer without endpoints: %v", st)
	}
}

// The interactive routes the server takes part in refuse a blocked device
// (agent tools, CDAP, Mesh); exec and fleet tasks stay open for repair.
func TestBlockCoversTheServersInteractiveRoutes(t *testing.T) {
	d := newResponseDevice(t)
	admin := Identity{Username: "apikey:console-bridge", Role: "admin"}
	blockedRoutes := []struct{ method, path, body string }{
		{http.MethodPost, "/api/nd/mgmt/" + d.id + "/send", `{"type":"screenshot.capture"}`},
		{http.MethodGet, "/api/cdap/devices/" + d.id + "/terminal", ""},
		{http.MethodGet, "/api/cdap/devices/" + d.id + "/desktop", ""},
		{http.MethodPost, "/api/mesh/devices/" + d.id + "/terminal", "{}"},
		{http.MethodPost, "/api/mesh/devices/" + d.id + "/desktop", "{}"},
	}
	for _, rt := range blockedRoutes {
		if code, body := callAs(t, d.srv, admin, rt.method, rt.path, rt.body); code == http.StatusConflict && strings.Contains(body, "sessions_blocked") {
			t.Fatalf("%s %s refused before any block: %s", rt.method, rt.path, body)
		}
	}
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseBlockSessions}); err != nil {
		t.Fatal(err)
	}
	for _, rt := range blockedRoutes {
		if code, body := callAs(t, d.srv, admin, rt.method, rt.path, rt.body); code != http.StatusConflict || !strings.Contains(body, "sessions_blocked") {
			t.Errorf("%s %s to a blocked device: %d %s", rt.method, rt.path, code, body)
		}
	}
	if code, body := callAs(t, d.srv, admin, http.MethodPost, "/api/peers/"+d.id+"/exec", `{"command":"hostname"}`); strings.Contains(body, "sessions_blocked") {
		t.Fatalf("exec, a repair path, refused a blocked device: %d %s", code, body)
	}
}

// A hard delete writes the end entries of what it removes.
func TestHardDeleteEndsTheResponseState(t *testing.T) {
	d := newResponseDevice(t, CapResponseLockScreen, CapResponseBlockSessions)
	ended := []ResponseEndEvent{}
	d.srv.SetResponseEndAudit(func(e ResponseEndEvent) { ended = append(ended, e) })
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseBlockSessions}); err != nil {
		t.Fatal(err)
	}
	ended = ended[:0]
	if status, body := callAs(t, d.srv, Identity{Username: "apikey:console-bridge", Role: "admin"}, http.MethodDelete,
		"/api/peers/"+d.id+"?hard=true", ""); status != http.StatusOK {
		t.Fatalf("hard delete: %d %s", status, body)
	}
	all := ""
	for _, e := range ended {
		all += e.Details + "\n"
	}
	if !strings.Contains(all, "action=lock_screen") || !strings.Contains(all, "code=device_deleted") ||
		!strings.Contains(all, "action=allow_sessions") || !strings.Contains(all, "released_by=device_deleted") {
		t.Fatalf("end entries of a hard delete:\n%s", all)
	}
}

// An isolation taken from the device's report that the device reports as
// confirmed shows as isolated, not pending.
func TestAdoptedConfirmedIsolationShowsIsolated(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate)
	d.beat(t, map[string]any{"response_report": map[string]any{"v": 1, "revision": 4, "outcome": "done",
		"isolated": true, "confirmed": true}})
	_, view := callResponse(t, d.srv, http.MethodGet, d.id, "super_admin", "", nil)
	if got := view["state"].(map[string]any)["isolation"]; got != "isolated" {
		t.Fatalf("adopted confirmed isolation shows %v", got)
	}
}
