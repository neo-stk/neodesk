package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/auth"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// An organization's admin puts into its organization, or takes out of it,
// only a device it may see (the console's device scope): another
// organization's device answers as one that isn't there and stays where
// it is. A super admin places any device.
func TestPlacingADeviceNeedsItInTheAccountsScope(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	for _, id := range []string{"org-a", "org-b"} {
		if err := database.CreateOrganization(&db.Organization{ID: id, Name: id, Slug: id, CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"900300001", "900300002"} {
		if err := database.UpsertPeer(&db.Peer{ID: id, Hostname: "h" + id, Status: "OFFLINE"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-b", DeviceID: "900300002"}); err != nil {
		t.Fatal(err)
	}
	srv.SetFleetScope(func(_ context.Context, account string) (func(string) bool, error) {
		if account != "alice" {
			return nil, ErrFleetAccountGone
		}
		return func(id string) bool { return id == "900300001" }, nil
	})
	as := func(role, method, org, device string) int {
		var r *http.Request
		if method == http.MethodPost {
			r = httptest.NewRequest(method, "/api/org/"+org+"/devices", strings.NewReader(`{"device_id":"`+device+`"}`))
		} else {
			r = httptest.NewRequest(method, "/api/org/"+org+"/devices/"+device, nil)
			r.SetPathValue("did", device)
		}
		r.SetPathValue("id", org)
		ctx := context.WithValue(r.Context(), ctxKeyRole, role)
		ctx = context.WithValue(ctx, ctxKeyUsername, "alice")
		w := httptest.NewRecorder()
		if method == http.MethodPost {
			srv.handleAssignOrgDevice(w, r.WithContext(ctx))
		} else {
			srv.handleUnassignOrgDevice(w, r.WithContext(ctx))
		}
		return w.Code
	}
	if got := as(auth.RoleOperator, http.MethodPost, "org-a", "900300002"); got != http.StatusNotFound {
		t.Errorf("Acme's admin takes Globex's device: %d", got)
	}
	if got := as(auth.RoleOperator, http.MethodDelete, "org-b", "900300002"); got != http.StatusNotFound {
		t.Errorf("an admin removes a device outside its scope: %d", got)
	}
	if orgs, _ := database.GetDeviceOrgID("900300002"); orgs != "org-b" {
		t.Errorf("Globex's device is now in %q", orgs)
	}
	if got := as(auth.RoleOperator, http.MethodPost, "org-a", "900300001"); got != http.StatusCreated {
		t.Errorf("Acme's admin places its own device: %d", got)
	}
	if got := as(auth.RoleSuperAdmin, http.MethodPost, "org-a", "900300002"); got != http.StatusCreated {
		t.Errorf("the super admin places any device: %d", got)
	}
}
