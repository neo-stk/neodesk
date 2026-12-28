package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// targetFixture is scopedFixture with two remote targets: the device group
// keeps rt_boss for rv_boss, everyone sees rt_open.
func targetFixture(t *testing.T) *Server {
	t.Helper()
	srv := scopedFixture(t)
	acl := srv.panelStore.(*mockPanelACLStore)
	acl.members[1] = append(acl.members[1], "rt_boss")
	for _, id := range []string{"rt_boss", "rt_open"} {
		if err := srv.db.CreateRemoteTarget(&db.RemoteTarget{
			ID: id, Name: id, Protocol: "vnc", Host: "10.9.9.9", Port: 5900,
			CredentialMode: "prompt", TLSMode: "disabled", Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, permission := range []string{auth.PermRemoteTargetEdit, auth.PermRemoteTargetDelete} {
		if err := srv.db.SetRolePermission(auth.RoleOperator, permission, true); err != nil {
			t.Fatal(err)
		}
	}
	return srv
}

// TestRemoteTargetsKeepToTheScope: the list and every route of one target
// apply the scope of the device list; the console's in-process identity
// sees every target.
func TestRemoteTargetsKeepToTheScope(t *testing.T) {
	srv := targetFixture(t)
	key := map[string]string{"X-API-Key": testOperatorKey}
	status, body := listenerCall(t, srv, http.MethodGet, "/api/remote-targets", "", key)
	if status != http.StatusOK || strings.Contains(body, "rt_boss") || !strings.Contains(body, "rt_open") {
		t.Errorf("the list: %d %s, want rt_open only", status, body)
	}
	for _, rt := range []struct{ method, path, body string }{
		{http.MethodGet, "", ""},
		{http.MethodGet, "/credentials", ""},
		{http.MethodPut, "/credentials", `{"username":"u","password":"p"}`},
		{http.MethodDelete, "/credentials", ""},
		{http.MethodGet, "/tunnel", ""},
		{http.MethodPost, "/certificate/accept", `{"fingerprint":"` + strings.Repeat("ab", 32) + `"}`},
		{http.MethodPatch, "", `{"host":"10.9.9.8"}`},
		{http.MethodDelete, "", ""},
	} {
		if status, body := listenerCall(t, srv, rt.method, "/api/remote-targets/rt_boss"+rt.path, rt.body, key); status != http.StatusForbidden || !strings.Contains(body, "not in your scope") {
			t.Errorf("%s %s outside the scope: %d %s, want 403", rt.method, rt.path, status, body)
		}
		if status, body := listenerCall(t, srv, rt.method, "/api/remote-targets/rt_open"+rt.path, rt.body, key); status == http.StatusForbidden {
			t.Errorf("%s %s inside the scope: %d %s", rt.method, rt.path, status, body)
		}
	}
	if status, body := asConsole(t, srv, http.MethodGet, "/api/remote-targets", ""); status != http.StatusOK || !strings.Contains(body, "rt_boss") {
		t.Errorf("the list in process: %d %s, want rt_boss in it", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodGet, "/api/remote-targets/rt_boss", ""); status != http.StatusOK {
		t.Errorf("rt_boss in process: %d %s", status, body)
	}

	srv.SetPanelStore(unreadableACL{srv.panelStore.(*mockPanelACLStore), "groups"})
	for _, path := range []string{"", "/rt_boss", "/rt_boss/tunnel"} {
		if status, body := listenerCall(t, srv, http.MethodGet, "/api/remote-targets"+path, "", key); status != http.StatusInternalServerError || strings.Contains(body, "10.9.9.9") {
			t.Errorf("%s without the groups: %d %s, want 500", path, status, body)
		}
	}
}

// TestDeviceRoutesKeepToTheScopeOfTargets: the routes that take a device's
// id apply the scope to a remote target's id too, also for a caller with an
// organization, and answer an error when the target can't be read.
func TestDeviceRoutesKeepToTheScopeOfTargets(t *testing.T) {
	srv := targetFixture(t)
	key := map[string]string{"X-API-Key": testOperatorKey}
	for _, rt := range []struct{ method, path, body string }{
		{http.MethodPut, "/api/panel/devices/%s/folder", `{"folder_id":0}`},
		{http.MethodPut, "/api/panel/devices/%s/device-group", `{"guid":""}`},
		{http.MethodPost, "/api/guest/access-links", `{"peer_ids":["%s"],"ttl_minutes":30}`},
	} {
		call := func(id string) (int, string) {
			return listenerCall(t, srv, rt.method, strings.Replace(rt.path, "%s", id, 1), strings.Replace(rt.body, "%s", id, 1), key)
		}
		if status, body := call("rt_boss"); status != http.StatusForbidden || !strings.Contains(body, "not in your scope") {
			t.Errorf("%s outside the scope: %d %s, want 403", rt.path, status, body)
		}
		if status, body := call("rt_open"); status == http.StatusForbidden || status == http.StatusInternalServerError {
			t.Errorf("%s inside the scope: %d %s", rt.path, status, body)
		}
	}

	if err := srv.db.CreateRemoteTarget(&db.RemoteTarget{
		ID: "rt_org", Name: "rt_org", OrgID: "org-1", Protocol: "vnc", Host: "10.9.9.9", Port: 5900,
		CredentialMode: "prompt", TLSMode: "disabled", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	inOrg := func(org, id string) int {
		ctx := context.WithValue(context.Background(), ctxKeyUsername, "rv_tech")
		ctx = context.WithValue(ctx, ctxKeyRole, auth.RoleOperator)
		w := httptest.NewRecorder()
		if srv.deviceInScope(w, httptest.NewRequest(http.MethodGet, "/", nil).WithContext(context.WithValue(ctx, ctxKeyOrgID, org)), id) {
			return http.StatusOK
		}
		return w.Code
	}
	for _, c := range []struct {
		org, id string
		want    int
	}{{"org-1", "rt_org", http.StatusOK}, {"org-2", "rt_org", http.StatusForbidden}, {"org-1", "rt_open", http.StatusForbidden}} {
		if got := inOrg(c.org, c.id); got != c.want {
			t.Errorf("%s for the organization %s: %d, want %d", c.id, c.org, got, c.want)
		}
	}

	srv.db = unreadableTargets{srv.db}
	for _, org := range []string{"", "org-1"} {
		if got := inOrg(org, "rt_org"); got != http.StatusInternalServerError {
			t.Errorf("without the targets, organization %q: %d, want 500", org, got)
		}
	}
}

// unreadableTargets is a database that fails to look up a remote target.
type unreadableTargets struct{ db.Database }

func (unreadableTargets) GetRemoteTarget(string) (*db.RemoteTarget, error) {
	return nil, errors.New("targets unreadable")
}

// TestRemoteTargetSessionsFollowTheAccountsFeatures: what an account may
// not use in remote sessions limits its session with a target, whatever
// the request says; what cannot be looked up is off.
func TestRemoteTargetSessionsFollowTheAccountsFeatures(t *testing.T) {
	srv := &Server{panelStore: &mockPanelACLStore{userIDs: map[string]int64{"rv_tech": 9}}}
	request := func(key contextKey, value any) *http.Request {
		ctx := context.WithValue(context.Background(), ctxKeyUsername, "rv_tech")
		return httptest.NewRequest(http.MethodGet, "/", nil).WithContext(context.WithValue(ctx, key, value))
	}
	person := request(ctxKeyRole, auth.RoleOperator)
	if got := srv.accountLimits(person); got != (remoteTargetLimits{}) {
		t.Errorf("without a console: %+v", got)
	}
	var off []string
	var failed error
	srv.SetClientFeatures(func(_ context.Context, userID int64) ([]string, error) {
		if userID != 9 {
			t.Errorf("features looked up for the account %d", userID)
		}
		return off, failed
	})
	off = []string{"remote_control", "audio"}
	if got := srv.accountLimits(person); got != (remoteTargetLimits{readOnly: true, noAudio: true}) {
		t.Errorf("remote control and audio off: %+v", got)
	}
	if got := srv.accountLimits(request(ctxKeyAPIKey, true)); got != (remoteTargetLimits{}) {
		t.Errorf("an API key: %+v", got)
	}
	failed = errors.New("store down")
	if got := srv.accountLimits(person); got != (remoteTargetLimits{readOnly: true, noClipboard: true, noAudio: true}) {
		t.Errorf("a failed lookup: %+v", got)
	}
}

// TestTestingATargetIsPartOfEditing: the test of an address asks
// remote_target.edit beside remote_target.test, and makes no connection
// without it.
func TestTestingATargetIsPartOfEditing(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	key := map[string]string{"X-API-Key": testOperatorKey}
	const body = `{"name":"x","protocol":"rdp","host":"localhost","port":5432}`
	if status, answer := listenerCall(t, srv, http.MethodPost, "/api/remote-targets/test", body, key); status != http.StatusForbidden {
		t.Errorf("without remote_target.edit: %d %s, want 403", status, answer)
	}
	if err := database.SetRolePermission(auth.RoleOperator, auth.PermRemoteTargetEdit, true); err != nil {
		t.Fatal(err)
	}
	if status, answer := listenerCall(t, srv, http.MethodPost, "/api/remote-targets/test", body, key); status != http.StatusBadGateway || !strings.Contains(answer, "not allowed") {
		t.Errorf("with it: %d %s, want the answer about the address", status, answer)
	}
}
