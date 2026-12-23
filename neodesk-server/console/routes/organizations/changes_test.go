package organizations_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
)

// TestChangesAreAudited: every change of an organization the API server
// takes writes an audit entry that names the organization (its name as
// the API server has it, and its id) and what
// changed, never a password or a setting's value; a refused change
// writes none.
func TestChangesAreAudited(t *testing.T) {
	api := routetest.NewAPI()
	w := routetest.New(t, routetest.Options{API: api})
	admin := w.As("admin")
	api.On("POST /api/org", http.StatusCreated, `{"id":"o1","name":" Acme ","slug":"acme"}`)
	api.On("PUT /api/org/o1", http.StatusOK, `{"id":"o1","name":"Acme Ltd"}`)
	api.On("GET /api/org/o1", http.StatusOK, `{"id":"o1","name":"Acme Ltd"}`)
	api.On("POST /api/org/o1/users", http.StatusCreated, `{"id":"u7","username":"alice"}`)
	api.On("PUT /api/org/o1/users/u7", http.StatusOK, `{"id":"u7","username":"alice"}`)
	api.On("DELETE /api/org/o1/users/u7", http.StatusNoContent, ``)
	api.On("POST /api/org/o1/members", http.StatusCreated, `{"user_id":5,"username":"bob"}`)
	api.On("PUT /api/org/o1/members/5/role", http.StatusOK, `{"server_user_id":5,"username":"bob","role":"admin","changed":true}`)
	api.On("PUT /api/org/o1/members/6/role", http.StatusOK, `{"server_user_id":6,"username":"eve","role":"user","changed":true}`)
	api.On("PUT /api/org/o1/members/7/role", http.StatusOK, `{"server_user_id":7,"username":"mia","role":"admin","changed":false}`)
	api.On("DELETE /api/org/o1/members/5", http.StatusNoContent, ``)
	api.On("POST /api/org/o1/devices", http.StatusCreated, ``)
	api.On("DELETE /api/org/o1/devices/900100001", http.StatusNoContent, ``)
	api.On("PUT /api/org/o1/settings", http.StatusOK, `{"status":"ok"}`)
	api.On("PUT /api/org/o1/address-book", http.StatusOK, `{"status":"ok"}`)
	api.On("DELETE /api/org/o1", http.StatusNoContent, ``)
	for _, c := range []struct{ method, target, body string }{
		{"POST", "/api/panel/org", `{"name":" Acme ","slug":"acme"}`},
		{"PUT", "/api/panel/org/o1", `{"name":"Acme Ltd"}`},
		{"POST", "/api/panel/org/o1/users", `{"username":"alice","password":"Secret-123456"}`},
		{"PUT", "/api/panel/org/o1/users/u7", `{"email":"a@example.invalid","password":"Other-123456"}`},
		{"DELETE", "/api/panel/org/o1/users/u7", ``},
		{"POST", "/api/panel/org/o1/members", `{"user_id":5}`},
		{"PUT", "/api/panel/org/o1/members/5/role", `{"role":"admin"}`},
		{"PUT", "/api/panel/org/o1/members/6/role", `{"role":"user"}`},
		{"PUT", "/api/panel/org/o1/members/7/role", `{"role":"admin"}`},
		{"DELETE", "/api/panel/org/o1/members/5", ``},
		{"POST", "/api/panel/org/o1/devices", `{"device_id":" 900100001 "}`},
		{"DELETE", "/api/panel/org/o1/devices/900100001", ``},
		{"PUT", "/api/panel/org/o1/settings", `{"key":"timezone","value":"Europe/Berlin"}`},
		{"PUT", "/api/panel/org/o1/address-book", `{"data":"{}","enabled":true}`},
		{"DELETE", "/api/panel/org/o1", ``},
	} {
		if got := admin.Do(c.method, c.target, c.body); got.Status >= 300 {
			t.Errorf("%s %s: %d %s", c.method, c.target, got.Status, got.Body)
		}
	}
	var got []string
	for _, row := range w.AuditRows() {
		if strings.HasPrefix(row, "org_") {
			parts := strings.SplitN(row, "|", 3)
			got = append(got, parts[0]+"|"+parts[1])
		}
	}
	want := []string{
		"org_created|Organization Acme (o1) created",
		"org_changed|Organization Acme Ltd (o1) saved",
		"org_account_created|Organization Acme Ltd (o1): account alice created",
		"org_account_changed|Organization Acme Ltd (o1): account alice changed (email, password)",
		"org_account_deleted|Organization Acme Ltd (o1): account u7 deleted",
		"org_user_linked|Organization Acme Ltd (o1): account bob added",
		"org_member_role_changed|Organization Acme Ltd (o1): account bob made an organization admin",
		"org_member_role_changed|Organization Acme Ltd (o1): account eve is no longer an organization admin",
		"org_user_unlinked|Organization Acme Ltd (o1): account 5 removed",
		"org_device_assigned|Organization Acme Ltd (o1): device 900100001 assigned",
		"org_device_unassigned|Organization Acme Ltd (o1): device 900100001 removed",
		"org_settings_changed|Organization Acme Ltd (o1): setting timezone saved",
		"org_address_book_changed|Organization Acme Ltd (o1): shared address book saved",
		"org_deleted|Organization Acme Ltd (o1) deleted",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("audit entries:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if joined := strings.Join(w.AuditRows(), "\n"); strings.Contains(joined, "Secret") || strings.Contains(joined, "Other-") || strings.Contains(joined, "Berlin") {
		t.Errorf("an audit entry holds a password or a setting's value:\n%s", joined)
	}

	// Refused changes write nothing
	before := len(w.AuditRows())
	api.On("PUT /api/org/o2", http.StatusConflict, `{"error":"slug already in use"}`)
	api.On("DELETE /api/org/o2", http.StatusConflict, `{"error":"organization has devices"}`)
	api.On("POST /api/org/o2/devices", http.StatusNotFound, `{"error":"device not found"}`)
	api.On("DELETE /api/org/o2/members/5", http.StatusNotFound, `{"error":"not a member"}`)
	admin.Do("PUT", "/api/panel/org/o2", `{"slug":"acme"}`)
	admin.Do("DELETE", "/api/panel/org/o2", ``)
	admin.Do("POST", "/api/panel/org/o2/devices", `{"device_id":"900100009"}`)
	admin.Do("DELETE", "/api/panel/org/o2/members/5", ``)
	api.On("PUT /api/org/o2/users/u7", http.StatusNotFound, `{"error":"user not found"}`)
	api.On("DELETE /api/org/o2/users/u7", http.StatusNotFound, `{"error":"user not found"}`)
	for _, method := range []string{"PUT", "DELETE"} {
		if got := admin.Do(method, "/api/panel/org/o2/users/u7", `{"display_name":"x"}`); got.Status != http.StatusNotFound {
			t.Errorf("%s an account the organization doesn't have: %d %s, want 404", method, got.Status, got.Body)
		}
	}
	if rows := w.AuditRows()[before:]; len(rows) != 0 {
		t.Errorf("refused changes were audited: %q", rows)
	}
}
