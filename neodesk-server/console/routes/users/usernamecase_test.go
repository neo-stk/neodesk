package users_test

import (
	"fmt"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
)

// A new or changed username that another account has in another letter
// case is refused: "E2E_VIEWER" next to "e2e_viewer" would look like the
// same person in the user list and the audit log. An account may still
// change the case of its own name (#398).
func TestUsernamesDifferingOnlyInCase(t *testing.T) {
	w := world(t, nil, routetest.Options{})
	admin := w.As("admin")
	expect(t, "create", admin.Do("POST", "/api/users", `{"username":"E2E_VIEWER","password":"Strong-Pass-1!"}`, "X-Forwarded-For", "10.2.0.1"),
		400, `{"success":false,"error":"Username already exists"}`)
	id := createdID(t, admin.Do("POST", "/api/users", `{"username":"case_398","password":"Strong-Pass-1!"}`, "X-Forwarded-For", "10.2.0.2"))
	expect(t, "rename", admin.Do("PATCH", "/api/users/"+id, `{"username":"E2E_Viewer"}`), 409, "")
	expect(t, "own name in capitals", admin.Do("PATCH", "/api/users/"+id, `{"username":"CASE_398"}`), 200, "")
	var name string
	if err := w.DB.QueryRow(t.Context(), `SELECT username FROM users WHERE id = ?`, id).Scan(&name); err != nil || name != "CASE_398" {
		t.Errorf("the renamed account: %q %v", name, err)
	}
	if got := admin.Do("GET", fmt.Sprintf("/api/users/%d", routetest.RoleIDs["viewer"]), ""); got.Status != 200 {
		t.Errorf("the viewer: %d %s", got.Status, got.Body)
	}
}
