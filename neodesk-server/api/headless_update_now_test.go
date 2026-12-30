package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// headlessDevice is a device whose heartbeats come from NeoDesk Headless.
type headlessDevice struct{ *responseDevice }

func (d headlessDevice) beat(t *testing.T, extra map[string]any) map[string]any {
	t.Helper()
	body := map[string]any{"product_sku": headlessSKU}
	for key, value := range extra {
		body[key] = value
	}
	return d.responseDevice.beat(t, body)
}

func (d headlessDevice) answer(t *testing.T, id any, status string, result map[string]any) {
	t.Helper()
	d.beat(t, map[string]any{"telemetry": map[string]any{"results": []map[string]any{{"id": id, "status": status, "result": result}}}})
}

// ask is "Update now" as a role: the status and the answer.
func (d headlessDevice) ask(t *testing.T, role string) (int, string) {
	t.Helper()
	return callAs(t, d.srv, Identity{Username: "anna", Role: role}, http.MethodPost, "/api/peers/"+d.id+"/telemetry/command", `{"command":"update_now","args":{"force":true}}`)
}

// shown is headless_update_now of the device's telemetry answer.
func (d headlessDevice) shown(t *testing.T) (available bool, request map[string]any) {
	t.Helper()
	code, body := asConsole(t, d.srv, http.MethodGet, "/api/peers/"+d.id+"/telemetry", "")
	var out struct {
		Now struct {
			Available bool           `json:"available"`
			Request   map[string]any `json:"request"`
		} `json:"headless_update_now"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil || code != http.StatusOK {
		t.Fatalf("telemetry: %d %s", code, body)
	}
	return out.Now.Available, out.Now.Request
}

// TestUpdateNow (#1340): the request goes to a device that takes it, at once
// and without arguments, and the console hears the device's answer.
func TestUpdateNow(t *testing.T) {
	d := headlessDevice{newResponseDevice(t)}
	n := &fakeNudger{}
	d.srv.SetNudger(n)
	d.capabilities = []string{CapHeartbeatNudge}
	d.beat(t, nil)
	if err := d.srv.db.UpdatePeerSysinfo(d.id, "server-1", "Linux", "1.8.0"); err != nil {
		t.Fatal(err)
	}
	if code, body := d.ask(t, auth.RoleAdmin); code != http.StatusConflict {
		t.Fatalf("a device that doesn't take it: %d %s", code, body)
	}

	d.capabilities = append(d.capabilities, CapHeadlessUpdateNow)
	d.beat(t, nil)
	if available, request := d.shown(t); !available || request != nil {
		t.Fatalf("before the first request: %v %v", available, request)
	}
	if err := d.srv.db.SetRolePermission(auth.RoleOperator, auth.PermDeviceEdit, false); err != nil {
		t.Fatal(err)
	}
	if code, body := d.ask(t, auth.RoleOperator); code != http.StatusForbidden {
		t.Fatalf("without Edit devices: %d %s", code, body)
	}
	if len(n.ids) != 0 {
		t.Fatalf("a refused request nudged %v", n.ids)
	}

	if code, body := d.ask(t, auth.RoleAdmin); code != http.StatusAccepted {
		t.Fatalf("asked: %d %s", code, body)
	}
	if len(n.ids) != 1 || n.ids[0] != d.id {
		t.Fatalf("nudged %v, want the device once", n.ids)
	}
	if _, request := d.shown(t); request["state"] != "queued" {
		t.Fatalf("before the answer: %v", request)
	}
	commands := commandsOf(d.beat(t, nil), "update_now")
	if len(commands) != 1 || len(commands[0]["args"].(map[string]any)) != 0 {
		t.Fatalf("the device got %v", commands)
	}
	d.answer(t, commands[0]["id"], "queued", map[string]any{"status": "queued", "state": "waiting",
		"reason": "a session or a task is open", "waits_for": []string{"task", "terminal", "session", "surprise"}})
	_, request := d.shown(t)
	if waits, _ := json.Marshal(request["waits_for"]); request["state"] != "waiting" || string(waits) != `["terminal","task"]` {
		t.Fatalf("a waiting update: %v", request)
	}

	// A second request while the first still stands is refused with 409, so
	// the device isn't told to look for a version again.
	if code, body := d.ask(t, auth.RoleAdmin); code != http.StatusConflict {
		t.Fatalf("asked again while waiting: %d %s", code, body)
	}
	if got := commandsOf(d.beat(t, nil), "update_now"); len(got) != 0 {
		t.Fatalf("a standing request let another command through: %v", got)
	}
	if len(n.ids) != 1 {
		t.Fatalf("a refused second request nudged again: %v", n.ids)
	}

	// Nothing is waited for once the device has the newest version, and it can
	// be asked again
	d.srv.SetHeadlessNewest(func(string) bool { return true })
	if _, request := d.shown(t); request["state"] != "newest" {
		t.Fatalf("with the newest version: %v", request)
	}
	if code, body := d.ask(t, auth.RoleAdmin); code != http.StatusAccepted {
		t.Fatalf("asked again with the newest version: %d %s", code, body)
	}
}

// TestUpdateNowRefused: the device refuses the request, the console shows why,
// and a later heartbeat can't overwrite the server's record. A refused request
// doesn't stand, so a new one is accepted.
func TestUpdateNowRefused(t *testing.T) {
	d := headlessDevice{newResponseDevice(t)}
	d.capabilities = []string{CapHeadlessUpdateNow}
	d.beat(t, nil)
	if code, body := d.ask(t, auth.RoleAdmin); code != http.StatusAccepted {
		t.Fatalf("asked: %d %s", code, body)
	}
	commands := commandsOf(d.beat(t, nil), "update_now")
	d.answer(t, commands[0]["id"], "permission_denied", map[string]any{"code": "not_elevated"})
	if _, request := d.shown(t); request["state"] != "refused" || request["code"] != "not_elevated" {
		t.Fatalf("a refused request: %v", request)
	}
	// A device never writes the server's record of the request
	d.beat(t, map[string]any{"telemetry": map[string]any{"snapshots": []map[string]any{
		{"kind": headlessUpdateNowKind, "status": "ok", "data": map[string]any{"state": "started"}}}}})
	if _, request := d.shown(t); request["state"] != "refused" {
		t.Fatalf("the device changed the record: %v", request)
	}
	// Refused doesn't stand, so a new request goes through
	if code, body := d.ask(t, auth.RoleAdmin); code != http.StatusAccepted {
		t.Fatalf("asked after a refusal: %d %s", code, body)
	}
}

// TestUpdateNowStandsAt: the device's later reports take over from its answer,
// and a request ends in words.
func TestUpdateNowStandsAt(t *testing.T) {
	asked := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	report := func(state string, after time.Duration) *headlessUpdateView {
		return &headlessUpdateView{headlessUpdateReport{State: state}, httpx.TimeOf(asked.Add(after))}
	}
	const soon, later, nextDay = time.Minute, time.Hour, 25 * time.Hour
	for name, tc := range map[string]struct {
		answer, version string
		newest          bool
		update          *headlessUpdateView
		now             time.Duration
		want            string
	}{
		"on its way":                          {"", "1.7.2", false, nil, soon, "queued"},
		"never fetched":                       {"", "1.7.2", false, nil, later, "no_answer"},
		"never fetched, long ago":             {"", "1.7.2", false, nil, nextDay, ""},
		"refused long ago":                    {"refused", "1.7.2", false, nil, nextDay, ""},
		"looks for a version":                 {"started", "1.7.2", false, report("idle", -later), soon, "started"},
		"an older failure doesn't end it":     {"started", "1.7.2", false, report("failed", -later), soon, "started"},
		"waits after all":                     {"started", "1.7.2", false, report("waiting", soon), later, "waiting"},
		"updates after waiting":               {"waiting", "1.7.2", false, report("updating", soon), later, "updating"},
		"on trial with the new version":       {"started", "1.7.3", false, report("updating", soon), later, "updating"},
		"failed since":                        {"started", "1.7.2", false, report("failed", soon), later, ""},
		"runs the new version":                {"waiting", "1.7.3", false, report("idle", soon), later, "done"},
		"runs the new version since long ago": {"waiting", "1.7.3", false, report("idle", soon), nextDay, ""},
		"has the newest version":              {"started", "1.7.2", true, report("idle", -later), soon, "newest"},
		"has it, and a session was open":      {"waiting", "1.7.2", true, report("idle", -later), soon, "newest"},
		"finds one the server doesn't know":   {"started", "1.7.2", true, report("waiting", soon), later, "waiting"},
		"has the newest since long ago":       {"started", "1.7.2", true, nil, nextDay, ""},
		"nothing newer":                       {"started", "1.7.2", false, report("idle", -later), later, "unchanged"},
	} {
		request := updateNowRequest{State: tc.answer, Version: "1.7.2", RequestedAt: httpx.TimeOf(asked), AnsweredAt: httpx.TimeOf(asked)}
		if got := request.standsAt(tc.version, tc.newest, tc.update, asked.Add(tc.now)); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}
