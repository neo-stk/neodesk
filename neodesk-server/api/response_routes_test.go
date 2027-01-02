package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/auth"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/events"
	"strings"
	"sync"
)

// auditRecorder keeps the response audit entries the server hands the
// console.
type auditRecorder struct {
	mu      sync.Mutex
	entries []ResponseAuditEvent
}

func recordAudit(srv *Server) *auditRecorder {
	rec := &auditRecorder{}
	srv.SetResponseAudit(func(e ResponseAuditEvent) {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		rec.entries = append(rec.entries, e)
	})
	srv.SetResponseEndAudit(func(e ResponseEndEvent) {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		rec.entries = append(rec.entries, ResponseAuditEvent{DeviceID: e.DeviceID, Action: e.Action, Details: e.Details})
	})
	return rec
}

func (a *auditRecorder) of(action string) []ResponseAuditEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []ResponseAuditEvent
	for _, e := range a.entries {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

// callResponse calls a response route as role (and in orgID when set).
func callResponse(t *testing.T, srv *Server, method, deviceID, role, orgID string, body any) (int, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(method, "/api/peers/"+deviceID+"/response", bytes.NewReader(raw))
	req.SetPathValue("id", deviceID)
	ctx := context.WithValue(req.Context(), ctxKeyRole, role)
	ctx = context.WithValue(ctx, ctxKeyUsername, "alice")
	if orgID != "" {
		ctx = context.WithValue(ctx, ctxKeyOrgID, orgID)
	}
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	if method == http.MethodGet {
		srv.requirePermission(auth.PermDeviceView, srv.handleGetPeerResponse)(rec, req)
	} else {
		srv.requirePermission(auth.PermDeviceView, srv.handlePostPeerResponse)(rec, req)
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// Each action needs its permission: an operator takes none, an account
// that may respond can't isolate, and isolation needs its own.
func TestResponseRoutesNeedTheirPermission(t *testing.T) {
	d := newResponseDevice(t, CapResponseLockScreen, CapResponseIsolate)
	audited := recordAudit(d.srv)
	if code, _ := callResponse(t, d.srv, http.MethodPost, d.id, auth.RoleOperator, "", map[string]any{"action": "lock_screen"}); code != http.StatusForbidden {
		t.Fatalf("operator lock: %d, want 403", code)
	}
	if err := d.srv.db.SetRolePermission(auth.RoleOperator, auth.PermDeviceRespond, true); err != nil {
		t.Fatal(err)
	}
	if code, _ := callResponse(t, d.srv, http.MethodPost, d.id, auth.RoleOperator, "", map[string]any{"action": "isolate"}); code != http.StatusForbidden {
		t.Fatalf("isolate with device.respond only: %d, want 403", code)
	}
	// Both refusals are in the audit log, with why
	if refused := audited.of("device_response_requested"); len(refused) != 2 || !strings.Contains(refused[0].Details, "status=refused") ||
		!strings.Contains(refused[1].Details, "reason=permission") {
		t.Fatalf("audit entries for refused requests %+v", refused)
	}
	audited.entries = nil
	code, out := callResponse(t, d.srv, http.MethodPost, d.id, auth.RoleOperator, "", map[string]any{"action": "lock_screen"})
	if code != http.StatusAccepted {
		t.Fatalf("lock with device.respond: %d %v", code, out)
	}
	entries := audited.of("device_response_requested")
	if len(entries) != 1 || entries[0].DeviceID != d.id || !strings.Contains(entries[0].Details, "action=lock_screen") || entries[0].Actor != "alice" {
		t.Fatalf("audit entries %+v", entries)
	}
	if code, _ := callResponse(t, d.srv, http.MethodPost, d.id, auth.RoleGlobalAdmin, "", map[string]any{"action": "isolate", "duration_minutes": 60}); code != http.StatusAccepted {
		t.Fatalf("global admin isolate: %d", code)
	}
}

// An account bound to an organization acts only on its devices.
func TestResponseRoutesKeepToTheDeviceScope(t *testing.T) {
	d := newResponseDevice(t, CapResponseLockScreen)
	if err := d.srv.db.SetRolePermission(auth.RoleOperator, auth.PermDeviceRespond, true); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		if code, _ := callResponse(t, d.srv, method, d.id, auth.RoleOperator, "org-other", map[string]any{"action": "lock_screen"}); code != http.StatusForbidden {
			t.Fatalf("%s from another organization: %d, want 403", method, code)
		}
	}
	if n := len(commandsNamed(t, d.srv.db, d.id, "response.lock_screen")); n != 0 {
		t.Fatalf("%d commands queued from outside the scope", n)
	}
}

// A device without the capability is refused with the capability named,
// and nothing waits for it.
func TestResponseRouteRefusesWhatTheDeviceCantDo(t *testing.T) {
	d := newResponseDevice(t)
	code, out := callResponse(t, d.srv, http.MethodPost, d.id, auth.RoleSuperAdmin, "", map[string]any{"action": "isolate"})
	if code != http.StatusConflict || out["error"] != "capability_missing" || out["capability"] != CapResponseIsolate {
		t.Fatalf("isolate without the capability: %d %v", code, out)
	}
	code, out = callResponse(t, d.srv, http.MethodPost, d.id, auth.RoleSuperAdmin, "", map[string]any{"action": "block_sessions"})
	if code != http.StatusAccepted || out["action"].(map[string]any)["status"] != db.ResponseDone {
		t.Fatalf("block of an old client: %d %v, want done at once on the server", code, out)
	}
	_, view := callResponse(t, d.srv, http.MethodGet, d.id, auth.RoleSuperAdmin, "", nil)
	caps := view["capabilities"].(map[string]any)
	if caps["block_sessions"] != "server_only" || caps["isolate"] != false || caps["end_sessions"] != "legacy" {
		t.Fatalf("capabilities %v", caps)
	}
	if st := view["state"].(map[string]any); st["blocked"] != true {
		t.Fatalf("state %v", st)
	}
}

// A refusal of the action itself is answered by name and audited with the
// same reason.
func TestResponseRouteNamesWhyAnActionIsRefused(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate, CapResponseLockScreen)
	audited := recordAudit(d.srv)
	refused := func(action, reason string) {
		t.Helper()
		var code int
		var out map[string]any
		for range 100 {
			if code, out = callResponse(t, d.srv, http.MethodPost, d.id, auth.RoleSuperAdmin, "", map[string]any{"action": action}); code != http.StatusAccepted {
				break
			}
		}
		if code != http.StatusConflict || out["error"] != reason {
			t.Fatalf("%s: %d %v, want 409 %s", action, code, out, reason)
		}
		entries := audited.of("device_response_requested")
		if last := entries[len(entries)-1]; !strings.Contains(last.Details, "reason="+reason) {
			t.Fatalf("%s: audit entry %+v, want reason %s", action, last, reason)
		}
	}
	refused("release", "no_change")
	refused("lock_screen", "too_many_open")
}

type fakeGuard map[string]string

func (g fakeGuard) ProtectedHosts(context.Context) map[string]string { return g }

// A device on a Wazuh manager's host is isolated only with the override,
// which the audit entry records.
func TestIsolatingAProtectedHostNeedsTheOverride(t *testing.T) {
	d := newResponseDevice(t, CapResponseIsolate)
	peer, _ := d.srv.db.GetPeer(d.id)
	peer.Hostname = "wazuh-01"
	if err := d.srv.db.UpsertPeer(peer); err != nil {
		t.Fatal(err)
	}
	d.srv.SetResponseGuard(fakeGuard{"wazuh-01.example.com": "wazuh_manager"})
	audited := recordAudit(d.srv)
	code, out := callResponse(t, d.srv, http.MethodPost, d.id, auth.RoleSuperAdmin, "", map[string]any{"action": "isolate"})
	if code != http.StatusConflict || out["error"] != "protected_host" {
		t.Fatalf("isolate a manager's host: %d %v", code, out)
	}
	_, view := callResponse(t, d.srv, http.MethodGet, d.id, auth.RoleSuperAdmin, "", nil)
	if p, _ := view["protected"].([]any); len(p) != 1 || p[0] != "wazuh_manager" {
		t.Fatalf("protected %v", view["protected"])
	}
	code, out = callResponse(t, d.srv, http.MethodPost, d.id, auth.RoleSuperAdmin, "", map[string]any{"action": "isolate", "override_protected": true})
	if code != http.StatusAccepted || out["action"].(map[string]any)["override"] != true {
		t.Fatalf("isolate with the override: %d %v", code, out)
	}
	entries := audited.of("device_response_requested")
	if len(entries) != 2 || !strings.Contains(entries[0].Details, "reason=protected_host") ||
		!strings.Contains(entries[1].Details, "override_protected=wazuh_manager") {
		t.Fatalf("audit entries %+v", entries)
	}
}

// The end of every action is in the audit log.
func TestResponseEndIsAudited(t *testing.T) {
	d := newResponseDevice(t, CapResponseLockScreen)
	audited := recordAudit(d.srv)
	a, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen})
	if err != nil {
		t.Fatal(err)
	}
	cmds := commandsOf(d.beat(t, nil), "response.lock_screen")
	d.answer(t, map[string]any{"id": cmds[0]["id"], "status": "rejected", "result": map[string]any{
		"v": 1, "action_id": a.ActionID, "outcome": "refused", "code": "no_user_session"}})
	entries := audited.of("device_response_finished")
	if len(entries) != 1 || entries[0].DeviceID != d.id || !strings.Contains(entries[0].Details, "status=refused") ||
		!strings.Contains(entries[0].Details, "code=no_user_session") {
		t.Fatalf("audit entries %+v", entries)
	}
}

// A lock the device can't confirm is stored as it was reported, reads "not
// known" in the audit log, and is the end of it: neither the rule that
// asked for the lock nor a sweep locks again. A lock that failed still
// reads "failed".
func TestLockThatCantBeConfirmedIsNotKnown(t *testing.T) {
	const said = "The screen was asked to lock, but this desktop doesn't say whether it did."
	for _, c := range []struct {
		code, status, text string
	}{
		{"lock_unconfirmed", "status=not_known", "ended, result not known"},
		{"failed", "status=failed", "ended failed"},
	} {
		t.Run(c.code, func(t *testing.T) {
			d := newResponseDevice(t, CapResponseLockScreen)
			mayIsolate(d.srv)
			audited := recordAudit(d.srv)
			res := d.srv.RunAutoResponse(AutoResponse{DeviceID: d.id, Kind: db.ResponseLockScreen, Account: "alice",
				Source: "rule:1", SourceName: "Brute force"})
			if res.Outcome != db.ResponseAutoIssued {
				t.Fatalf("automatic lock %+v", res)
			}
			cmds := commandsOf(d.beat(t, nil), "response.lock_screen")
			if len(cmds) != 1 {
				t.Fatalf("%d lock commands", len(cmds))
			}
			d.answer(t, map[string]any{"id": cmds[0]["id"], "status": "error", "result": map[string]any{
				"v": 1, "action_id": res.ActionID, "outcome": "failed", "code": c.code, "message": said}})
			if got := action(t, d.srv, res.ActionID); got.Status != db.ResponseFailed || got.Code != c.code || got.Message != said {
				t.Fatalf("action %+v", got)
			}
			entries := audited.of("device_response_finished")
			if len(entries) != 1 || !strings.Contains(entries[0].Details, c.status) ||
				!strings.Contains(entries[0].Details, c.text) || !strings.Contains(entries[0].Details, "code="+c.code) {
				t.Fatalf("audit entries %+v, want %s and %q", entries, c.status, c.text)
			}
			d.srv.sweepResponse(time.Now().Add(time.Hour))
			if again := commandsOf(d.beat(t, nil), "response.lock_screen"); len(again) != 0 {
				t.Fatalf("locked again: %v", again)
			}
			if list, err := d.srv.db.Response().ListResponseActions(d.id, 10); err != nil || len(list) != 1 {
				t.Fatalf("%d actions (%v), want the one lock", len(list), err)
			}
		})
	}
}

// A workflow's "Send message" step shows the message on each device that
// can take one, and names the devices that can't.
func TestWorkflowMessageIsShownOnTheDevices(t *testing.T) {
	d := newResponseDevice(t, CapResponseMessage)
	if err := d.srv.db.UpsertPeer(&db.Peer{ID: "OLDPEER1", UUID: "dXVpZA"}); err != nil {
		t.Fatal(err)
	}
	body := `{"dry_run":false,"name":"Patch night","nodes":[
		{"id":"n1","type":"trigger_manual","config":{"targets":"` + d.id + `, OLDPEER1"}},
		{"id":"n2","type":"action_message","label":"Tell users","config":{"message":"Please save your work."}}
		],"connections":[{"from":"n1","to":"n2"}]}`
	d.srv.SetFleetPermission(func(_ context.Context, account, _, perm string) (bool, error) {
		return account == "alice" && perm == auth.PermDeviceRespond, nil
	})
	status, out := callAs(t, d.srv, Identity{Username: "apikey:console-bridge", Role: auth.RoleAdmin, Actor: "alice"},
		http.MethodPost, "/api/fleet/workflows/draft/execute", body)
	if status != http.StatusOK || !strings.Contains(out, "Tell users: the message is shown on 1 devices") ||
		!strings.Contains(out, "not shown on OLDPEER1") {
		t.Fatalf("run: %d %s", status, out)
	}
	cmds := commandsNamed(t, d.srv.db, d.id, "response.message")
	if len(cmds) != 1 || !strings.Contains(cmds[0].Args, `"title":"Patch night"`) || !strings.Contains(cmds[0].Args, `"text":"Please save your work."`) {
		t.Fatalf("commands %+v", cmds)
	}
	if n := len(commandsNamed(t, d.srv.db, "OLDPEER1", "response.message")); n != 0 {
		t.Fatalf("%d messages for a device that can't show one", n)
	}
}

// A workflow with a "Send message" step is saved only by an account that
// may message devices, and each run shows it only for such an account:
// a workflow saved before the upgrade by one that may not, manual or
// scheduled, doesn't start reaching devices (W78).
func TestWorkflowMessageNeedsDeviceRespond(t *testing.T) {
	d := newResponseDevice(t, CapResponseMessage)
	d.srv.SetFleetPermission(func(_ context.Context, account, _, perm string) (bool, error) {
		return account == "alice" && perm == auth.PermDeviceRespond, nil
	})
	nodes := `[{"id":"n1","type":"trigger_manual","config":{"targets":"` + d.id + `"}},
		{"id":"n2","type":"action_message","label":"Tell users","config":{"message":"Please save your work."}}]`
	conns := `[{"from":"n1","to":"n2"}]`
	as := func(account string) Identity {
		return Identity{Username: "apikey:console-bridge", Role: auth.RoleAdmin, Actor: account}
	}
	status, out := callAs(t, d.srv, as("bob"), http.MethodPost, "/api/fleet/workflows",
		`{"name":"Patch night","nodes":`+nodes+`,"connections":`+conns+`}`)
	if status != http.StatusForbidden || !strings.Contains(out, "step_permission") {
		t.Fatalf("save by an account that may not message devices: %d %s", status, out)
	}
	if status, out := callAs(t, d.srv, as("alice"), http.MethodPost, "/api/fleet/workflows",
		`{"name":"Patch night","nodes":`+nodes+`,"connections":`+conns+`}`); status != http.StatusCreated {
		t.Fatalf("save by alice: %d %s", status, out)
	}

	// Saved before the upgrade by bob
	wf := &db.FleetWorkflow{Name: "Old patch night", Nodes: nodes, Connections: conns, CreatedBy: "bob"}
	if err := d.srv.db.Fleet().CreateFleetWorkflow(wf); err != nil {
		t.Fatal(err)
	}
	g, err := parseWorkflow(json.RawMessage(wf.Nodes), json.RawMessage(wf.Connections))
	if err != nil {
		t.Fatal(err)
	}
	for _, actor := range []string{"bob", fleetSchedulePrefix + "bob"} {
		output, _, _ := d.srv.runWorkflow(nil, actor, wf, g, "", false, nil)
		if !strings.Contains(output, "not shown on the devices: bob may not message devices") {
			t.Fatalf("run as %s: %s", actor, output)
		}
	}
	if n := len(commandsNamed(t, d.srv.db, d.id, "response.message")); n != 0 {
		t.Fatalf("%d messages reached the device for an account that may not send them", n)
	}
}

// A block of a device that enforces nothing itself is done on the server
// and ends like every action: an end entry and an event.
func TestServerOnlyBlockEndsWithItsEntry(t *testing.T) {
	d := newResponseDevice(t)
	audited := recordAudit(d.srv)
	bus := events.NewBus()
	d.srv.SetEventBus(bus)
	sub := bus.Subscribe(events.EventDeviceResponse)
	a, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseBlockSessions})
	if err != nil || a.Status != db.ResponseDone || a.Code != "server_only" {
		t.Fatalf("block %+v (%v)", a, err)
	}
	ended := audited.of("device_response_finished")
	if len(ended) != 1 || !strings.Contains(ended[0].Details, "code=server_only") {
		t.Fatalf("end entries %+v", ended)
	}
	select {
	case ev := <-sub.Ch:
		if ev.Data["phase"] != "finished" || ev.Data["action"] != db.ResponseBlockSessions || ev.Data["device_id"] != d.id {
			t.Fatalf("event %+v", ev.Data)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("no event on the bus")
	}
}

// callCancel cancels an action as role.
func callCancel(t *testing.T, srv *Server, deviceID, actionID, role string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/peers/"+deviceID+"/response/"+actionID+"/cancel", nil)
	req.SetPathValue("id", deviceID)
	req.SetPathValue("actionId", actionID)
	ctx := context.WithValue(req.Context(), ctxKeyRole, role)
	ctx = context.WithValue(ctx, ctxKeyUsername, "alice")
	rec := httptest.NewRecorder()
	srv.requirePermission(auth.PermDeviceView, srv.handleCancelPeerResponse)(rec, req.WithContext(ctx))
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// An open one-shot action is withdrawn by a cancel and never reaches the
// device; a block is lifted with its opposite, not cancelled.
func TestCancelWithdrawsAnOpenAction(t *testing.T) {
	d := newResponseDevice(t, CapResponseLockScreen)
	a, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen})
	if err != nil {
		t.Fatal(err)
	}
	if code, _ := callCancel(t, d.srv, d.id, a.ActionID, auth.RoleOperator); code != http.StatusForbidden {
		t.Fatalf("operator cancel: %d", code)
	}
	if code, out := callCancel(t, d.srv, d.id, a.ActionID, auth.RoleSuperAdmin); code != http.StatusOK {
		t.Fatalf("cancel: %d %v", code, out)
	}
	if got := action(t, d.srv, a.ActionID); got.Status != db.ResponseWithdrawn || got.Code != "cancelled" {
		t.Fatalf("action %+v", got)
	}
	if sealed := d.beat(t, nil); len(commandsOf(sealed, "response.lock_screen")) != 0 {
		t.Fatal("a cancelled lock reached the device")
	}
	b, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseBlockSessions})
	if err != nil {
		t.Fatal(err)
	}
	if code, out := callCancel(t, d.srv, d.id, b.ActionID, auth.RoleSuperAdmin); code != http.StatusConflict || out["error"] != "not_cancellable" {
		t.Fatalf("cancel of a block: %d %v", code, out)
	}
}

// lateCancel is a database whose response store does something else just
// before an action is withdrawn.
type lateCancel struct {
	db.Database
	before func(store db.ResponseStore, id string) error
}

type lateCancelStore struct {
	db.ResponseStore
	before func(store db.ResponseStore, id string) error
}

func (l lateCancel) Response() db.ResponseStore {
	return lateCancelStore{l.Database.Response(), l.before}
}

func (l lateCancelStore) FinishResponseAction(id, status, code, message, result, at string) (bool, error) {
	if err := l.before(l.ResponseStore, id); err != nil {
		return false, err
	}
	return l.ResponseStore.FinishResponseAction(id, status, code, message, result, at)
}

// A cancel that comes too late, or that the database refuses, says so and
// leaves no entry of a cancelled action.
func TestCancelThatWithdrewNothingSaysSo(t *testing.T) {
	for name, c := range map[string]struct {
		before func(store db.ResponseStore, id string) error
		status int
		action string
	}{
		"ended meanwhile": {func(store db.ResponseStore, id string) error {
			_, err := store.FinishResponseAction(id, db.ResponseDone, "", "", "", httpx.ISOTime(time.Now()))
			return err
		}, http.StatusConflict, db.ResponseDone},
		"database refuses": {func(db.ResponseStore, string) error { return errors.New("database is locked") }, http.StatusInternalServerError, db.ResponsePending},
	} {
		t.Run(name, func(t *testing.T) {
			d := newResponseDevice(t, CapResponseLockScreen)
			a, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen})
			if err != nil {
				t.Fatal(err)
			}
			audit := recordAudit(d.srv)
			real := d.srv.db
			d.srv.db = lateCancel{Database: real, before: c.before}
			code, out := callCancel(t, d.srv, d.id, a.ActionID, auth.RoleSuperAdmin)
			d.srv.db = real
			if code != c.status || c.status == http.StatusConflict && out["error"] != "not_open" {
				t.Errorf("cancel: %d %v, want %d", code, out, c.status)
			}
			if entries := audit.of("device_response_requested"); len(entries) != 0 {
				t.Errorf("audit entries of the cancel: %+v", entries)
			}
			if got := action(t, d.srv, a.ActionID); got.Status != c.action {
				t.Errorf("the action is %s, want %s", got.Status, c.action)
			}
			if c.action == db.ResponsePending {
				if sealed := d.beat(t, nil); len(commandsOf(sealed, "response.lock_screen")) != 1 {
					t.Error("the action is still open, but its command is gone")
				}
			}
		})
	}
}

// Open actions of a device that moved to another organization or was
// deleted are withdrawn, and the new organization doesn't see who asked.
func TestActionsOfAMovedOrDeletedDeviceAreWithdrawn(t *testing.T) {
	d := newResponseDevice(t, CapResponseLockScreen)
	for _, org := range []string{"org-a", "org-b"} {
		if err := d.srv.db.CreateOrganization(&db.Organization{ID: org, Name: org, Slug: org, CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.srv.db.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-a", DeviceID: d.id}); err != nil {
		t.Fatal(err)
	}
	a, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen, By: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	d.srv.sweepResponse(time.Now())
	if got := action(t, d.srv, a.ActionID); got.Status != db.ResponsePending {
		t.Fatalf("an action of an unmoved device is %s", got.Status)
	}
	if err := d.srv.db.UnassignDeviceFromOrg("org-a", d.id); err != nil {
		t.Fatal(err)
	}
	if err := d.srv.db.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-b", DeviceID: d.id}); err != nil {
		t.Fatal(err)
	}
	d.srv.sweepResponse(time.Now())
	if got := action(t, d.srv, a.ActionID); got.Status != db.ResponseWithdrawn || got.Code != "device_moved" {
		t.Fatalf("action of a moved device %+v", got)
	}
	_, view := callResponse(t, d.srv, http.MethodGet, d.id, auth.RoleSuperAdmin, "", nil)
	for _, v := range view["actions"].([]any) {
		if by := v.(map[string]any)["requested_by"]; by != "" {
			t.Fatalf("the new organization sees who asked: %v", by)
		}
	}

	b, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.srv.db.DeletePeer(d.id); err != nil {
		t.Fatal(err)
	}
	d.srv.sweepResponse(time.Now())
	if got := action(t, d.srv, b.ActionID); got.Status != db.ResponseWithdrawn || got.Code != "device_deleted" {
		t.Fatalf("action of a deleted device %+v", got)
	}
}

// Finished actions go after 90 days with their message text; open and
// recent ones stay.
func TestFinishedActionsArePrunedAfter90Days(t *testing.T) {
	d := newResponseDevice(t, CapResponseMessage, CapResponseLockScreen)
	old, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseMessage, Title: "t", Text: "secret plan"})
	if err != nil {
		t.Fatal(err)
	}
	recent, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen})
	if err != nil {
		t.Fatal(err)
	}
	open, err := d.srv.IssueResponse(ResponseRequest{DeviceID: d.id, Kind: db.ResponseLockScreen})
	if err != nil {
		t.Fatal(err)
	}
	store := d.srv.db.Response()
	longAgo := time.Now().Add(-ResponseKeepFinished - time.Hour).UTC().Format(time.RFC3339Nano)
	if _, err := store.FinishResponseAction(old.ActionID, db.ResponseDone, "", "", "", longAgo); err != nil {
		t.Fatal(err)
	}
	if _, err := store.FinishResponseAction(recent.ActionID, db.ResponseDone, "", "", "", httpx.ISOTime(time.Now())); err != nil {
		t.Fatal(err)
	}
	d.srv.sweepResponse(time.Now())
	if a, _ := store.GetResponseAction(old.ActionID); a != nil {
		t.Fatalf("an action finished 90 days ago is kept: %+v", a)
	}
	for _, id := range []string{recent.ActionID, open.ActionID} {
		if a, _ := store.GetResponseAction(id); a == nil {
			t.Fatalf("action %s was deleted", id)
		}
	}
}

// An API key is checked by its own role, and a run's account is the
// session's, never one the body names (W78).
func TestWorkflowMessagePermissionCantBeWalkedAround(t *testing.T) {
	d := newResponseDevice(t, CapResponseMessage)
	d.srv.SetFleetPermission(func(_ context.Context, account, _, perm string) (bool, error) {
		return account == "alice" && perm == auth.PermDeviceRespond, nil
	})
	body := `{"dry_run":false,"name":"Patch night","created_by":"alice","nodes":[
		{"id":"n1","type":"trigger_manual","config":{"targets":"` + d.id + `"}},
		{"id":"n2","type":"action_message","label":"Tell users","config":{"message":"Please save your work."}}
		],"connections":[{"from":"n1","to":"n2"}]}`
	// An operator's API key may run workflows (org.manage_devices, given to
	// the role here), not message devices
	if err := d.srv.db.SetRolePermission(auth.RoleOperator, auth.PermOrgManageDevices, true); err != nil {
		t.Fatal(err)
	}
	status, out := callAs(t, d.srv, Identity{Username: "apikey:ops", Role: auth.RoleOperator}, http.MethodPost,
		"/api/fleet/workflows/draft/execute", body)
	// Running needs what saving needs (W95): refused before it starts
	if status != http.StatusForbidden || !strings.Contains(out, "step_permission") {
		t.Fatalf("run by an operator's key: %d %s", status, out)
	}
	// bob signed in; the body names alice
	status, out = callAs(t, d.srv, Identity{Username: "apikey:console-bridge", Role: auth.RoleAdmin, Actor: "bob"}, http.MethodPost,
		"/api/fleet/workflows/draft/execute", body)
	if status != http.StatusForbidden || !strings.Contains(out, "step_permission") {
		t.Fatalf("run by bob naming alice: %d %s", status, out)
	}
	if n := len(commandsNamed(t, d.srv.db, d.id, "response.message")); n != 0 {
		t.Fatalf("%d messages queued around the permission", n)
	}
	// Saving the same way is refused too
	if status, out := callAs(t, d.srv, Identity{Username: "apikey:ops", Role: auth.RoleOperator}, http.MethodPost,
		"/api/fleet/workflows", body); status != http.StatusForbidden {
		t.Fatalf("save by an operator's key: %d %s", status, out)
	}
}

// A workflow's messages count under the caps of automatic actions: over
// the workflow's cap the run says so and nothing is shown.
func TestWorkflowMessageIsCapped(t *testing.T) {
	d := newResponseDevice(t, CapResponseMessage)
	d.srv.SetResponseFence(func() ResponseFence { return ResponseFence{ActionsPerHour: 60, ActionsPerSourceHour: 1} })
	if err := d.srv.db.Response().AddResponseAuto(&db.ResponseAutoEntry{DeviceID: "OTHER", Kind: db.ResponseMessage,
		Source: "workflow:draft", Outcome: db.ResponseAutoIssued}); err != nil {
		t.Fatal(err)
	}
	d.srv.SetFleetPermission(func(_ context.Context, account, _, perm string) (bool, error) {
		return account == "alice" && perm == auth.PermDeviceRespond, nil
	})
	body := `{"dry_run":false,"name":"Patch night","nodes":[
		{"id":"n1","type":"trigger_manual","config":{"targets":"` + d.id + `"}},
		{"id":"n2","type":"action_message","label":"Tell users","config":{"message":"Please save your work."}}
		],"connections":[{"from":"n1","to":"n2"}]}`
	status, out := callAs(t, d.srv, Identity{Username: "apikey:console-bridge", Role: auth.RoleAdmin, Actor: "alice"},
		http.MethodPost, "/api/fleet/workflows/draft/execute", body)
	if status != http.StatusOK || !strings.Contains(out, "Tell users: not shown on "+d.id+": Patch night took 1 actions within the hour, its cap") {
		t.Fatalf("run: %d %s", status, out)
	}
	if n := len(commandsNamed(t, d.srv.db, d.id, "response.message")); n != 0 {
		t.Fatalf("%d messages over the cap", n)
	}
}
