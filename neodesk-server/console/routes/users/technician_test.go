package users_test

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
)

// The user groups list fills the folder, group and strategy dialogs of All
// devices, so it answers the accounts that edit devices, the technician
// too, whose role no longer reads Users (no user.view); the Users list
// itself stays refused to it.
func TestTechnicianReadsUserGroupsNotUsers(t *testing.T) {
	w := routetest.New(t, routetest.Options{API: routetest.NewAPI()})
	for role, want := range map[string]int{"operator": 200, "global_admin": 200, "server_admin": 200, "viewer": 403, "guest_issuer": 403} {
		if got := w.As(role).Do("GET", "/api/panel/user-groups", ""); got.Status != want {
			t.Errorf("GET /api/panel/user-groups as %s: %d %s, want %d", role, got.Status, got.Body, want)
		}
	}
	if got := w.As("operator").Do("GET", "/api/users", ""); got.Status != 403 {
		t.Errorf("GET /api/users as operator: %d %s, want 403", got.Status, got.Body)
	}
}

// The list has no section of its own: an account that administers users
// without seeing devices (user.view, no device.view), and one whose panel
// access sets Folders to none, still get it, as user.view or device.edit
// decides (round 2, finding 4).
func TestUserGroupsListHasNoSection(t *testing.T) {
	w := routetest.New(t, routetest.Options{API: routetest.NewAPI(), Roles: routetest.Overrides{"viewer": {"device.view": false, "user.view": true, "user.edit": true}}})
	if got := w.As("viewer").Do("GET", "/api/panel/user-groups", ""); got.Status != 200 {
		t.Errorf("user admin without device.view: %d %s, want 200", got.Status, got.Body)
	}
	body, _ := json.Marshal(map[string]any{"sections": []map[string]string{{"resource_key": "folders", "access_level": "none"}}, "features": []any{}})
	if got := w.As("admin").Do("PUT", "/api/panel/access/users/"+strconv.FormatInt(routetest.RoleIDs["operator"], 10), string(body)); got.Status != 200 {
		t.Fatalf("policy with Folders at none: %d %s", got.Status, got.Body)
	}
	if got := w.As("operator").Do("GET", "/api/panel/user-groups", ""); got.Status != 200 {
		t.Errorf("technician with Folders at none: %d %s, want 200", got.Status, got.Body)
	}
}
