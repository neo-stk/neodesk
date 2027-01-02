package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/auth"
)

func headlessIdentity(deviceID, deviceUUID, user string, root bool) map[string]any {
	return map[string]any{
		"id": deviceID, "uuid": deviceUUID, "product_sku": "neodesk-headless",
		"shell_user": user, "shell_root": root, "modified_at": 0,
	}
}

// shellCall runs a shell route as role with the device's id in the path.
func shellCall(t *testing.T, srv *Server, method, deviceID, role, body string) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, "/api/peers/"+deviceID+"/shell", bytes.NewReader([]byte(body)))
	req.SetPathValue("id", deviceID)
	ctx := context.WithValue(req.Context(), ctxKeyRole, role)
	ctx = context.WithValue(ctx, ctxKeyUsername, "anna")
	req = req.WithContext(ctx)
	rec := httptest.NewRecorder()
	handler := srv.requirePermission(auth.PermDeviceView, srv.handleGetPeerShell)
	if method == http.MethodPut {
		handler = srv.requirePermission(auth.PermDeviceEdit, srv.requirePermission(auth.PermDeviceShell, srv.handlePutPeerShell))
	}
	handler(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// TestHeadlessDeviceReportsItsShellUser (A282, A283): only a signed
// heartbeat of the service-only package makes a device one without a
// desktop, with the account it was joined to run its shell as; a plain
// heartbeat that claims it changes nothing the shell check reads.
func TestHeadlessDeviceReportsItsShellUser(t *testing.T) {
	srv, deviceID, deviceUUID, devicePriv, responsePub, _ := newConnectionModeFixture(t)

	plain, _ := json.Marshal(headlessIdentity(deviceID, deviceUUID, "root", true))
	req := httptest.NewRequest(http.MethodPost, "/api/heartbeat", bytes.NewReader(plain))
	req.RemoteAddr = "198.51.100.10:1234"
	srv.handleClientHeartbeat(httptest.NewRecorder(), req)
	if code, st := shellCall(t, srv, http.MethodGet, deviceID, auth.RoleAdmin, ""); code != http.StatusOK || st["headless"] != false || st["shell_user"] != "" {
		t.Fatalf("after a plain heartbeat: %d %v", code, st)
	}

	env := sealClientHeartbeat(t, srv, deviceID, devicePriv, 1, headlessIdentity(deviceID, deviceUUID, " ops ", false), responsePub)
	postHeartbeat(t, srv, deviceID, deviceUUID, env)
	code, st := shellCall(t, srv, http.MethodGet, deviceID, auth.RoleViewer, "")
	if code != http.StatusOK || st["headless"] != true || st["shell_user"] != "ops" || st["source"] != "device" || st["root_allowed"] != false {
		t.Fatalf("after a signed heartbeat: %d %v", code, st)
	}
	if peer, _ := srv.db.GetPeer(deviceID); peer == nil || peer.DeviceType != "neodesk-headless" {
		t.Errorf("device type: %+v", peer)
	}

	// A name that is no account name is not taken
	env = sealClientHeartbeat(t, srv, deviceID, devicePriv, 2, headlessIdentity(deviceID, deviceUUID, "a b; rm", false), responsePub)
	postHeartbeat(t, srv, deviceID, deviceUUID, env)
	if _, st = shellCall(t, srv, http.MethodGet, deviceID, auth.RoleAdmin, ""); st["shell_user"] != "" || st["source"] != "none" {
		t.Errorf("a bad name was taken: %v", st)
	}
}

// TestConsoleSetsTheShellUser (A283): the console's account wins over the
// reported one, needs Edit devices and Open a shell, is refused for a
// device with a desktop, for a bad name and for root on a device that
// was not joined to take root, and reaches the device in its policy.
func TestConsoleSetsTheShellUser(t *testing.T) {
	srv, deviceID, deviceUUID, devicePriv, responsePub, _ := newConnectionModeFixture(t)
	if code, out := shellCall(t, srv, http.MethodPut, deviceID, auth.RoleAdmin, `{"shell_user":"ops"}`); code != http.StatusConflict || out["error"] != "not_headless" {
		t.Fatalf("device with a desktop: %d %v", code, out)
	}
	env := sealClientHeartbeat(t, srv, deviceID, devicePriv, 1, headlessIdentity(deviceID, deviceUUID, "ops", false), responsePub)
	postHeartbeat(t, srv, deviceID, deviceUUID, env)

	for _, c := range []struct {
		role, body string
		code       int
		err        string
	}{
		{auth.RoleOperator, `{"shell_user":"deploy"}`, http.StatusForbidden, ""},
		{auth.RoleAdmin, `{"shell_user":"two words"}`, http.StatusBadRequest, "invalid_user"},
		{auth.RoleAdmin, `{}`, http.StatusBadRequest, "invalid_user"},
		{auth.RoleAdmin, `{"shell_user":"root"}`, http.StatusConflict, "root_not_allowed"},
		{auth.RoleAdmin, `{"shell_user":"SYSTEM"}`, http.StatusConflict, "root_not_allowed"},
		{auth.RoleAdmin, `{"shell_user":"LocalSystem"}`, http.StatusConflict, "root_not_allowed"},
	} {
		if code, out := shellCall(t, srv, http.MethodPut, deviceID, c.role, c.body); code != c.code || (c.err != "" && out["error"] != c.err) {
			t.Errorf("%s %s: %d %v, want %d %s", c.role, c.body, code, out, c.code, c.err)
		}
	}
	code, st := shellCall(t, srv, http.MethodPut, deviceID, auth.RoleGlobalAdmin, `{"shell_user":"deploy"}`)
	if code != http.StatusOK || st["shell_user"] != "deploy" || st["source"] != "console" || st["reported_user"] != "ops" {
		t.Fatalf("set: %d %v", code, st)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/peers/"+deviceID+"/policy", nil)
	req.SetPathValue("id", deviceID)
	req = req.WithContext(context.WithValue(req.Context(), ctxKeyRole, auth.RoleAdmin))
	rec := httptest.NewRecorder()
	srv.handleGetPeerPolicy(rec, req)
	var policy struct {
		Shell map[string]any `json:"shell"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &policy); err != nil {
		t.Fatal(err)
	}
	if policy.Shell["user"] != "deploy" || policy.Shell["allowed"] != true || policy.Shell["login"] != "account" || policy.Shell["files_allowed"] != true {
		t.Errorf("device policy shell block: %v", policy.Shell)
	}

	// Root once the device takes it; "" goes back to the device's own
	env = sealClientHeartbeat(t, srv, deviceID, devicePriv, 2, headlessIdentity(deviceID, deviceUUID, "ops", true), responsePub)
	postHeartbeat(t, srv, deviceID, deviceUUID, env)
	if code, st := shellCall(t, srv, http.MethodPut, deviceID, auth.RoleAdmin, `{"shell_user":"root"}`); code != http.StatusOK || st["shell_user"] != "root" {
		t.Errorf("root on a device that takes it: %d %v", code, st)
	}
	if code, st := shellCall(t, srv, http.MethodPut, deviceID, auth.RoleAdmin, `{"shell_user":""}`); code != http.StatusOK || st["shell_user"] != "ops" || st["source"] != "device" {
		t.Errorf("clear: %d %v", code, st)
	}
}

// TestShellPolicySettings (A281): the security group takes allow_shell
// and shell_login with their values only, and the shell block reads them.
func TestShellPolicySettings(t *testing.T) {
	for _, c := range []struct {
		body any
		ok   bool
	}{
		{map[string]any{"allow_shell": false}, true},
		{map[string]any{"allow_shell": "no"}, false},
		{map[string]any{"shell_login": "device_password"}, true},
		{map[string]any{"shell_login": "password"}, false},
	} {
		if problem := checkOrgPolicy("security", c.body); (problem == "") != c.ok {
			t.Errorf("%v: %q", c.body, problem)
		}
	}
	got := shellPolicyOf(map[string]any{
		"security": map[string]any{"allow_shell": false, "shell_login": "device_password"},
		"features": map[string]any{"allow_file_transfer": false},
	})
	if got.Allowed || got.Login != "device_password" || got.FilesAllowed {
		t.Errorf("policy read as %+v", got)
	}
	if def := shellPolicyOf(map[string]any{}); !def.Allowed || def.Login != "account" || !def.FilesAllowed {
		t.Errorf("unset policy read as %+v", def)
	}
}
