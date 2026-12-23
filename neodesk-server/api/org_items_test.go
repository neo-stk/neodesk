package api

import (
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/rolegrant"
)

// The routes of one organization's accounts, invitations, devices and
// members reach only what belongs to the organization of the path, for a
// member of it and for the console, which calls as an admin: another
// organization's stay as they are, and an account that is not the
// organization's answers 404 without a word about it.
func TestOrganizationItemsKeepToTheirOrganization(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	rolegrant.Grant(t, auth.RoleOperator, auth.PermUserView, auth.PermOrgManageUsers, auth.PermOrgManageDevices)
	now := httpx.TimeOf(time.Now().UTC())
	for _, o := range []*db.Organization{{ID: "org-a", Name: "Acme", Slug: "acme", CreatedAt: now}, {ID: "org-b", Name: "Globex", Slug: "globex", CreatedAt: now}} {
		if err := database.CreateOrganization(o); err != nil {
			t.Fatal(err)
		}
	}
	for _, u := range []*db.OrgUser{
		{ID: "ou-caller", OrgID: "org-a", Username: "apikey:operator-key", Role: db.OrgRoleOwner, PasswordHash: "x", CreatedAt: now},
		{ID: "ou-own", OrgID: "org-a", Username: "own", Role: db.OrgRoleUser, PasswordHash: "x", CreatedAt: now},
		{ID: "ou-foreign", OrgID: "org-b", Username: "foreign", DisplayName: "Foreign", Email: "foreign@example.invalid", Role: db.OrgRoleUser, PasswordHash: "x", CreatedAt: now},
	} {
		if err := database.CreateOrgUser(u); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.CreateUser(&db.User{Username: "linked-b", PasswordHash: "x", Role: auth.RoleOperator}); err != nil {
		t.Fatal(err)
	}
	if u, _ := database.GetUser("linked-b"); u == nil {
		t.Fatal("no account")
	} else if _, err := database.LinkUserToOrg("org-b", u.ID, db.OrgRoleUser); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateOrgInvitation(&db.OrgInvitation{ID: "inv-b", OrgID: "org-b", Token: "hash", Role: db.OrgRoleUser, ExpiresAt: httpx.TimeOf(time.Now().Add(time.Hour))}); err != nil {
		t.Fatal(err)
	}
	if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org-b", DeviceID: "PEERAAA1"}); err != nil {
		t.Fatal(err)
	}
	linked, _ := database.GetUser("linked-b")
	state := func() any {
		t.Helper()
		users, err1 := database.ListOrgUsers("org-b")
		invitations, err2 := database.ListOrgInvitations("org-b")
		devices, err3 := database.ListOrgDevices("org-b")
		if err1 != nil || err2 != nil || err3 != nil {
			t.Fatal(err1, err2, err3)
		}
		return []any{users, invitations, devices}
	}
	before := state()

	callers := map[string]func(method, path, body string) (int, string){
		"a member of the other organization": func(method, path, body string) (int, string) {
			return listenerCall(t, srv, method, path, body, map[string]string{"X-API-Key": testOperatorKey})
		},
		"the console": func(method, path, body string) (int, string) { return asConsole(t, srv, method, path, body) },
	}
	for who, call := range callers {
		for _, c := range []struct{ method, item, body string }{
			{http.MethodPut, "users/ou-foreign", `{"display_name":"Taken","password":"Taken-Password-42!"}`},
			{http.MethodDelete, "users/ou-foreign", ""},
			{http.MethodPut, "users/ou-nobody", `{"display_name":"x"}`},
			{http.MethodDelete, "users/ou-nobody", ""},
			{http.MethodDelete, "invitations/inv-b", ""},
			{http.MethodDelete, "members/" + strconv.FormatInt(linked.ID, 10), ""},
		} {
			status, body := call(c.method, "/api/org/org-a/"+c.item, c.body)
			// Taking out a member may ask more of the caller than being one
			refused := status == http.StatusNotFound || status == http.StatusForbidden && strings.HasPrefix(c.item, "members/")
			if !refused || strings.Contains(strings.ToLower(body), "foreign") {
				t.Errorf("%s: %s %s of another organization: %d %s, want 404", who, c.method, c.item, status, body)
			}
		}
		// Not its device: nothing to take out, so the answer is as for any
		call(http.MethodDelete, "/api/org/org-a/devices/PEERAAA1", "")
		if got := state(); !reflect.DeepEqual(got, before) {
			t.Fatalf("%s changed the other organization:\n%+v\nwas\n%+v", who, got, before)
		}
	}

	// Its own still work
	if status, body := callers["a member of the other organization"](http.MethodPut, "/api/org/org-a/users/ou-own", `{"display_name":"Own"}`); status != http.StatusOK || !strings.Contains(body, `"display_name":"Own"`) {
		t.Errorf("its own account: %d %s", status, body)
	}
	if status, body := callers["the console"](http.MethodDelete, "/api/org/org-a/users/ou-own", ""); status != http.StatusNoContent {
		t.Errorf("deleting its own account: %d %s", status, body)
	}
}
