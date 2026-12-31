package api

import (
	"net/http"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
)

// The config route and the saves of the directory and single sign-on
// settings are for super admins and for API keys with that role.
// server.config still reads the two settings.
func TestSignInSettingsAndConfigAreForSuperAdmins(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	addTestAPIKey(t, database, testServerAdminKey, "srvadmin-key", auth.RoleServerAdmin)
	const adminKey = "admin-api-key-1234567890"
	addTestAPIKey(t, database, adminKey, "admin-key", auth.RoleAdmin)
	people := signedIn(t, srv, database)
	if err := database.SetConfig("require_two_factor", "true"); err != nil {
		t.Fatal(err)
	}
	requests := []struct{ method, path, body string }{
		{http.MethodGet, "/api/config/require_two_factor", ""},
		{http.MethodPut, "/api/config/require_two_factor", `{"value":"false"}`},
		{http.MethodPut, "/api/auth/ldap/config", `{"enabled":false,"default_role":"super_admin"}`},
		{http.MethodPut, "/api/auth/oidc/config", `{"enabled":false,"default_role":"super_admin"}`},
	}
	for who, header := range map[string]map[string]string{
		"a server admin":       people[auth.RoleServerAdmin],
		"a server admin's key": {"X-API-Key": testServerAdminKey},
	} {
		for _, c := range requests {
			if status, body := listenerCall(t, srv, c.method, c.path, c.body, header); status != http.StatusForbidden {
				t.Errorf("%s %s as %s: %d %s, want 403", c.method, c.path, who, status, body)
			}
		}
		for _, path := range []string{"/api/auth/ldap/config", "/api/auth/oidc/config"} {
			if status, body := listenerCall(t, srv, http.MethodGet, path, "", header); status != http.StatusOK {
				t.Errorf("GET %s as %s: %d %s, want 200", path, who, status, body)
			}
		}
	}
	for key, want := range map[string]string{"require_two_factor": "true", "ldap.default_role": "", "oidc.default_role": ""} {
		if got, _ := database.GetConfig(key); got != want {
			t.Errorf("%s is %q after the refused saves, want %q", key, got, want)
		}
	}
	for who, header := range map[string]map[string]string{
		"a super admin": people[auth.RoleSuperAdmin],
		"an admin key":  {"X-API-Key": adminKey},
	} {
		for _, c := range requests {
			if status, body := listenerCall(t, srv, c.method, c.path, c.body, header); status != http.StatusOK {
				t.Errorf("%s %s as %s: %d %s, want 200", c.method, c.path, who, status, body)
			}
		}
	}
}
