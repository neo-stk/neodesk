package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// A server account belongs to the organizations it is linked to. An
// organization's own sign-in is an account of its own.
func TestServerAccountsBelongToTheOrganizationsTheyAreLinkedTo(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	people := signedIn(t, srv, database)
	const name = "person_" + auth.RoleOperator
	account, err := database.GetUser(name)
	if err != nil || account == nil {
		t.Fatalf("account %s: %v", name, err)
	}
	for _, p := range []string{auth.PermOrgManageDevices, auth.PermUserView} {
		if err := database.SetRolePermission(auth.RoleOperator, p, true); err != nil {
			t.Fatal(err)
		}
	}
	now := httpx.TimeOf(time.Now().UTC())
	for id, linked := range map[string]int64{"org-own": account.ID, "org-other": 0} {
		if err := database.CreateOrganization(&db.Organization{ID: id, Name: id, Slug: id, CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
		if err := database.CreateOrgUser(&db.OrgUser{ID: "ou-" + id, OrgID: id, ServerUserID: linked, Username: name, Role: db.OrgRoleOwner, PasswordHash: "x", CreatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	for path, want := range map[string]int{
		"/api/org/org-own/devices":            http.StatusOK,
		"/api/org/org-own/peer-credentials":   http.StatusOK,
		"/api/org/org-other/devices":          http.StatusForbidden,
		"/api/org/org-other/peer-credentials": http.StatusForbidden,
		"/api/org/org-other":                  http.StatusForbidden,
	} {
		if status, body := listenerCall(t, srv, http.MethodGet, path, "", people[auth.RoleOperator]); status != want {
			t.Errorf("GET %s: %d %s, want %d", path, status, body, want)
		}
	}
	status, body := listenerCall(t, srv, http.MethodGet, "/api/org", "", people[auth.RoleOperator])
	if status != http.StatusOK || !strings.Contains(body, `"org-own"`) || strings.Contains(body, `"org-other"`) {
		t.Errorf("GET /api/org: %d %s, want org-own only", status, body)
	}
}

// orgCaller signs a technician in whose server account is a member of the
// organization with the organization role, and returns the request header.
func orgCaller(t *testing.T, srv *Server, database db.Database, orgID, orgRole string) map[string]string {
	t.Helper()
	header := signedIn(t, srv, database)[auth.RoleOperator]
	account, err := database.GetUser("person_" + auth.RoleOperator)
	if err != nil || account == nil {
		t.Fatalf("the technician's account: %v", err)
	}
	if err := database.CreateOrgUser(&db.OrgUser{ID: "ou-caller", OrgID: orgID, ServerUserID: account.ID, Username: account.Username, Role: orgRole, CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
		t.Fatal(err)
	}
	return header
}
