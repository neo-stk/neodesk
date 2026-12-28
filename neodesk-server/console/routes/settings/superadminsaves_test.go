package settings_test

import (
	"net/http"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// The sign-in and mail server settings are saved by super admins.
// server.config, of the built-in role or a custom grant, reads and tests
// them.
func TestSignInAndMailSettingsAreSavedBySuperAdmins(t *testing.T) {
	storetest.EachMigrated(t, savedBySuperAdmins)
}

func savedBySuperAdmins(t *testing.T, db *store.DB) {
	storetest.GoServerMigrate(t, db)
	s := newSite(t, db, routetest.Overrides{"operator": {"server.config": true}}, nil)
	s.API.On("GET /api/auth/ldap/config", http.StatusOK, `{"enabled":false}`)
	s.API.On("PUT /api/auth/ldap/config", http.StatusOK, `{"status":"ok"}`)
	s.API.On("GET /api/auth/oidc/config", http.StatusOK, `{"enabled":false}`)
	s.API.On("PUT /api/auth/oidc/config", http.StatusOK, `{"status":"ok"}`)
	saves := []struct{ path, body string }{
		{"/api/settings/ldap", `{"default_role":"viewer"}`},
		{"/api/settings/oidc", `{"default_role":"viewer"}`},
		{"/api/settings/saml", `{"default_role":"operator"}`},
		{"/api/settings/email/smtp", `{"host":"127.0.0.1","port":1,"from":"console@example.com"}`},
	}
	for _, role := range []string{"server_admin", "operator"} {
		as := s.As(role)
		for _, c := range saves {
			before := as.Do("GET", c.path, "")
			if before.Status != http.StatusOK {
				t.Errorf("GET %s as %s: %d %s, want 200", c.path, role, before.Status, before.Body)
			}
			s.API.Calls()
			res := as.Do("PUT", c.path, c.body)
			if res.Status != http.StatusForbidden || res.Body != `{"success":false,"error":"Only a super admin can change these settings."}` {
				t.Errorf("PUT %s as %s: %d %s, want 403", c.path, role, res.Status, res.Body)
			}
			if calls := s.API.Calls(); len(calls) != 0 {
				t.Errorf("PUT %s as %s reached the server: %v", c.path, role, calls)
			}
			if after := as.Do("GET", c.path, ""); after.Body != before.Body {
				t.Errorf("PUT %s as %s changed the settings: %s, before %s", c.path, role, after.Body, before.Body)
			}
		}
	}
	for _, role := range []string{"super_admin", "admin"} {
		for _, c := range saves {
			if res := s.As(role).Do("PUT", c.path, c.body); res.Status != http.StatusOK {
				t.Errorf("PUT %s as %s: %d %s, want 200", c.path, role, res.Status, res.Body)
			}
		}
	}
}
