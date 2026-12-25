package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// TestUserGroupNamesTheCallersGroups: the apps' own-group route names the
// groups the caller's account is in and no other, and the group Default for
// an account in none and an API key.
func TestUserGroupNamesTheCallersGroups(t *testing.T) {
	srv, account, panel := auditFixture(t)
	for _, g := range []*db.UserGroup{
		{GUID: "ug-a", Name: "Accounting", Note: "note-a"},
		{GUID: "ug-b", Name: "Support", Note: "note-b"},
	} {
		if err := srv.db.CreateUserGroup(g); err != nil {
			t.Fatal(err)
		}
	}
	read := func(header map[string]string) string {
		t.Helper()
		status, body := listenerCall(t, srv, http.MethodGet, "/api/user/group", "", header)
		if status != http.StatusOK {
			t.Fatalf("GET /api/user/group: %d %s", status, body)
		}
		return body
	}
	const none = `{"data":{"guid":"default","name":"Default"}}`
	if body := read(account); body != none {
		t.Errorf("an account in no group: %s", body)
	}
	if body := read(map[string]string{"X-API-Key": testOperatorKey}); body != none {
		t.Errorf("an API key: %s", body)
	}
	panel.userIDs["rv_op"] = 9
	panel.userGroups = map[int64][]string{9: {"ug-b"}}
	if body := read(account); !strings.Contains(body, `"name":"Support"`) || strings.Contains(body, "Accounting") || strings.Contains(body, "note-a") {
		t.Errorf("an account in Support: %s, want that group alone", body)
	}
}
