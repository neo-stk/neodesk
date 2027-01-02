package wazuh_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/auth"
	"github.com/neo-stk/neodesk/neodesk-server/console/admintoken"
	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
)

// apiToken makes an API token of the super admin: full, or capped to the
// permissions.
func apiToken(t *testing.T, w *routetest.World, full bool, permissions ...string) string {
	t.Helper()
	creator := admintoken.Creator{ID: routetest.RoleIDs["super_admin"], Username: "e2e_super_admin", Holds: func(string) bool { return true }}
	value, _, err := w.Server.Deps().AdminTokens.Create(context.Background(), creator, admintoken.Input{Name: "script", Full: full,
		Permissions: permissions, ExpiresAt: time.Now().Add(24 * time.Hour)}, auth.AllPermissions)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

// withToken sends a request with an API token instead of a session.
func withToken(w *routetest.World, token, method, target, body string) routetest.Answer {
	return w.SignedOut().Do(method, target, body, "Authorization", "Bearer "+token)
}

// The rollout's routes take API tokens like a session: a full token of an
// account with both permissions reads, dry-runs and changes the rollout.
// A capped token never carries server.config, so it is refused on every
// rollout route, even with org.manage_devices given.
func TestRolloutRoutesTakeOnlyAFullAPIToken(t *testing.T) {
	w, id := agentWorld(t, nil)
	rollout := base + "/" + id + "/rollout"
	capped := apiToken(t, w, false, auth.PermOrgManageDevices, auth.PermDeviceSecurityView)
	for _, req := range [][3]string{{"GET", rollout, ""}, {"PATCH", rollout, `{"enabled":true}`}, {"POST", rollout + "/dry-run", "{}"},
		{"POST", rollout + "/resume", "{}"}, {"GET", rollout + "/devices", ""}} {
		if res := withToken(w, capped, req[0], req[1], req[2]); res.Status != http.StatusForbidden {
			t.Errorf("capped token %s %s: %d %s", req[0], req[1], res.Status, res.Body)
		}
	}
	full := apiToken(t, w, true)
	if res := withToken(w, full, "GET", rollout, ""); res.Status != http.StatusOK {
		t.Fatalf("full token reads: %d %s", res.Status, res.Body)
	}
	var r struct {
		State string `json:"state"`
		RunAs string `json:"run_as"`
	}
	data(t, withToken(w, full, "PATCH", rollout, `{"enabled":true}`), &r)
	if r.State != "running" || r.RunAs != "e2e_super_admin" {
		t.Errorf("full token switched on: %+v", r)
	}
	if res := withToken(w, full, "POST", rollout+"/dry-run", `{"scope":"organization","scope_org_id":"acme"}`); res.Status != http.StatusOK {
		t.Errorf("full token dry run: %d %s", res.Status, res.Body)
	}
}
