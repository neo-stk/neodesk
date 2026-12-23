package api

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/rolegrant"
)

// orgMembers sets up two organizations: Acme with the server account
// "linked", a client sign-in and the caller testOperatorKey, and Globex
// with "stranger". It returns the ids of linked and stranger.
func orgMembers(t *testing.T, database db.Database, callerRole string) (linked, stranger int64) {
	t.Helper()
	now := httpx.TimeOf(time.Now().UTC())
	for _, o := range []*db.Organization{{ID: "org-a", Name: "Acme", Slug: "acme", CreatedAt: now}, {ID: "org-b", Name: "Globex", Slug: "globex", CreatedAt: now}} {
		if err := database.CreateOrganization(o); err != nil {
			t.Fatal(err)
		}
	}
	ids := map[string]int64{}
	for name, org := range map[string]string{"linked": "org-a", "stranger": "org-b"} {
		if err := database.CreateUser(&db.User{Username: name, PasswordHash: "x", Role: auth.RoleOperator}); err != nil {
			t.Fatal(err)
		}
		u, _ := database.GetUser(name)
		if _, err := database.LinkUserToOrg(org, u.ID, db.OrgRoleUser); err != nil {
			t.Fatal(err)
		}
		ids[name] = u.ID
	}
	hash, err := auth.HashPassword("Client-Password-42!")
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range []*db.OrgUser{
		{ID: "ou-client", OrgID: "org-a", Username: "client", Role: db.OrgRoleUser, PasswordHash: hash, CreatedAt: now},
		{ID: "ou-caller", OrgID: "org-a", Username: "apikey:operator-key", Role: callerRole, PasswordHash: "x", CreatedAt: now},
	} {
		if err := database.CreateOrgUser(u); err != nil {
			t.Fatal(err)
		}
	}
	return ids["linked"], ids["stranger"]
}

// Making a member an organization's admin needs org.manage_users and an
// organization the caller belongs to; only a member that is a server
// account gets the role, and every change is a server event (#983).
func TestSetOrganizationMemberRole(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	linked, stranger := orgMembers(t, database, db.OrgRoleUser)
	path := func(org string, id any) string {
		if n, ok := id.(int64); ok {
			id = strconv.FormatInt(n, 10)
		}
		return "/api/org/" + org + "/members/" + id.(string) + "/role"
	}
	put := func(key, path, role string) (int, string) {
		return listenerCall(t, srv, http.MethodPut, path, `{"role":"`+role+`"}`, map[string]string{"X-API-Key": key})
	}
	stored := func(org string, id int64) string {
		u, err := database.GetOrgUserByServerUserID(org, id)
		if err != nil || u == nil {
			t.Fatalf("member %d of %s: %v", id, org, err)
		}
		return u.Role
	}

	// Without the permission
	if status, body := put(testOperatorKey, path("org-a", linked), "admin"); status != http.StatusForbidden || stored("org-a", linked) != "user" {
		t.Fatalf("without org.manage_users: %d %s, stored %s", status, body, stored("org-a", linked))
	}
	rolegrant.Grant(t, auth.RoleOperator, auth.PermOrgManageUsers)
	// In another organization
	if status, body := put(testOperatorKey, path("org-b", stranger), "admin"); status != http.StatusForbidden || stored("org-b", stranger) != "user" {
		t.Fatalf("in another organization: %d %s, stored %s", status, body, stored("org-b", stranger))
	}
	// Its own: made an admin, once, and back
	for _, step := range []struct{ role, changed string }{{"admin", "true"}, {"admin", "false"}, {"user", "true"}, {"admin", "true"}} {
		status, body := put(testOperatorKey, path("org-a", linked), step.role)
		if status != http.StatusOK || !strings.Contains(body, `"role":"`+step.role+`"`) || !strings.Contains(body, `"changed":`+step.changed) || stored("org-a", linked) != step.role {
			t.Fatalf("to %s: %d %s, stored %s", step.role, status, body, stored("org-a", linked))
		}
	}
	// An account of another organization, a client sign-in, roles that aren't given
	for _, c := range []struct {
		id     any
		role   string
		status int
	}{{stranger, "admin", 404}, {"0", "admin", 400}, {"ou-client", "admin", 400}, {linked, "owner", 400}, {linked, "operator", 400}, {linked, "", 400}} {
		if status, body := put(testOperatorKey, path("org-a", c.id), c.role); status != c.status {
			t.Errorf("member %v to %q: %d %s, want %d", c.id, c.role, status, body, c.status)
		}
	}
	if u, _ := database.GetOrgUser("ou-client"); u.Role != "user" {
		t.Errorf("the client sign-in has the role %s", u.Role)
	}
	if got := stored("org-a", linked); got != "admin" {
		t.Errorf("a refused change left the role %s", got)
	}

	// An organization sign-in changes nothing, whatever its row says
	if u, _ := database.GetOrgUser("ou-client"); u != nil {
		u.Role = db.OrgRoleAdmin
		if err := database.UpdateOrgUser(u); err != nil {
			t.Fatal(err)
		}
	}
	srv.SetJWTManager(auth.NewJWTManager("a-secret-for-this-test-only-0123456789", time.Hour))
	token, err := srv.jwtManager.GenerateOrgToken("client", db.OrgRoleAdmin, "org-a", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if status, body := listenerCall(t, srv, http.MethodPut, path("org-a", linked), `{"role":"user"}`, map[string]string{"Authorization": "Bearer " + token}); status != http.StatusForbidden || stored("org-a", linked) != "admin" {
		t.Errorf("an organization sign-in: %d %s", status, body)
	}
}

// The organization role gives no more than the invitations here: with the
// permissions of the member routes an admin sees only itself in the list
// and removes nobody, like any other member.
func TestOrganizationRoleGivesNoMemberManagement(t *testing.T) {
	for _, role := range []string{db.OrgRoleOwner, db.OrgRoleAdmin, db.OrgRoleOperator, db.OrgRoleUser} {
		t.Run(role, func(t *testing.T) {
			srv, database := newInternalServer(t, nil)
			linked, _ := orgMembers(t, database, role)
			rolegrant.Grant(t, auth.RoleOperator, auth.PermUserView, auth.PermOrgManageUsers)
			key := map[string]string{"X-API-Key": testOperatorKey}
			if status, body := listenerCall(t, srv, http.MethodGet, "/api/org/org-a/users", "", key); status != http.StatusOK || strings.Contains(body, "linked") || !strings.Contains(body, "apikey:operator-key") {
				t.Errorf("the member list: %d %s, want only the caller", status, body)
			}
			if status, body := listenerCall(t, srv, http.MethodDelete, "/api/org/org-a/members/"+strconv.FormatInt(linked, 10), "", key); status != http.StatusForbidden {
				t.Errorf("removing a member: %d %s, want 403", status, body)
			}
			want := http.StatusForbidden
			if slices.Contains([]string{db.OrgRoleOwner, db.OrgRoleAdmin}, role) {
				want = http.StatusOK
			}
			if status, body := listenerCall(t, srv, http.MethodGet, "/api/org/org-a/invitations", "", key); status != want {
				t.Errorf("the invitations: %d %s, want %d", status, body, want)
			}
		})
	}
}
