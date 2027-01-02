package users_test

import (
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
)

// A request that sends a member under its name before 4.0.0 is refused
// with the name it has now, and nothing is written: the account is not
// made, its groups and its password don't change.
func TestUserRequestsRefuseTheOldNames(t *testing.T) {
	w := routetest.New(t, routetest.Options{})
	admin := w.As("admin")
	const refused = `{"success":false,"error":"groupGuids is now named group_guids; send group_guids"}`
	expect(t, "create", admin.Do("POST", "/api/users", `{"username":"oldnames","password":"Strong-Pass-1!","groupGuids":[]}`), 400, refused)
	expect(t, "invite", admin.Do("POST", "/api/users/invite", `{"username":"oldnames","email":"o@example.test","groupGuids":[]}`), 400, refused)
	if got := admin.Do("GET", "/api/users", ""); strings.Contains(got.Body, `"username":"oldnames"`) {
		t.Fatalf("a refused create made the account: %s", got.Body)
	}
	id := createdID(t, admin.Do("POST", "/api/users", `{"username":"oldnames","password":"Strong-Pass-1!","role":"viewer"}`))
	expect(t, "update", admin.Do("PATCH", "/api/users/"+id, `{"role":"operator","peerIds":["123456789"]}`), 400,
		`{"success":false,"error":"peerIds is now named peer_ids; send peer_ids"}`)
	if got := admin.Do("GET", "/api/users/"+id, ""); !strings.Contains(got.Body, `"role":"viewer"`) {
		t.Errorf("a refused update changed the account: %s", got.Body)
	}
	expect(t, "reset", admin.Do("POST", "/api/users/"+id+"/reset-password", `{"newPassword":"Other-Pass-2!"}`), 400,
		`{"success":false,"error":"newPassword is now named new_password; send new_password"}`)
	expect(t, "the old password still works", w.SignedOut().Do("POST", "/api/auth/login", `{"username":"oldnames","password":"Strong-Pass-1!"}`), 200, "")
}
