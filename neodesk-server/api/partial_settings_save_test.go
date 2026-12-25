package api

import (
	"net/http"
	"testing"
)

// A save of the OIDC settings that names some fields changes those and
// keeps the others as stored, the client secret too; only an explicit
// empty secret clears it (#667).
func TestPartialOIDCSaveKeepsTheRest(t *testing.T) {
	srv, _ := newInternalServer(t, nil)
	full := `{"enabled":false,"issuer_url":"https://idp.example.org","client_id":"neodesk","client_secret":"oidc-secret-1",` +
		`"redirect_url":"https://console.example.org/api/auth/oidc/callback","group_role_map":"admins=admin","display_name":"IdP"}`
	if status, body := asConsole(t, srv, http.MethodPut, "/api/auth/oidc/config", full); status != http.StatusOK {
		t.Fatalf("full save: %d %s", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodPut, "/api/auth/oidc/config", `{"panel_url":"https://console.example.org"}`); status != http.StatusOK {
		t.Fatalf("partial save: %d %s", status, body)
	}
	got := storedOIDC(t, srv)
	if got.PanelURL != "https://console.example.org" {
		t.Errorf("panel_url not saved: %q", got.PanelURL)
	}
	if got.IssuerURL != "https://idp.example.org" || got.ClientID != "neodesk" || got.ClientSecret != "oidc-secret-1" ||
		got.RedirectURL != "https://console.example.org/api/auth/oidc/callback" || got.GroupRoleMap != "admins=admin" || got.DisplayName != "IdP" {
		t.Errorf("a partial save changed what it did not name: %+v", got)
	}
	for _, c := range []struct{ body, want string }{
		{`{"client_secret":"••••••••"}`, "oidc-secret-1"},
		{`{"client_secret":null}`, "oidc-secret-1"},
		{`{"client_secret":""}`, ""},
	} {
		if status, body := asConsole(t, srv, http.MethodPut, "/api/auth/oidc/config", c.body); status != http.StatusOK {
			t.Fatalf("save %s: %d %s", c.body, status, body)
		}
		if got := storedOIDC(t, srv).ClientSecret; got != c.want {
			t.Errorf("client secret after %s: %q, want %q", c.body, got, c.want)
		}
	}
}

// The same holds for the LDAP settings (#667).
func TestPartialLDAPSaveKeepsTheRest(t *testing.T) {
	srv, _ := newInternalServer(t, nil)
	full := `{"enabled":false,"host":"ldap.invalid","port":636,"use_tls":true,"bind_dn":"cn=x","bind_password":"bind-pw-1",` +
		`"base_dn":"dc=example,dc=org","group_role_map":"admins=admin","allow_signup":false}`
	if status, body := asConsole(t, srv, http.MethodPut, "/api/auth/ldap/config", full); status != http.StatusOK {
		t.Fatalf("full save: %d %s", status, body)
	}
	if status, body := asConsole(t, srv, http.MethodPut, "/api/auth/ldap/config", `{"default_role":"operator"}`); status != http.StatusOK {
		t.Fatalf("partial save: %d %s", status, body)
	}
	got := storedLDAP(t, srv)
	if got.DefaultRole != "operator" {
		t.Errorf("default_role not saved: %q", got.DefaultRole)
	}
	if got.Host != "ldap.invalid" || got.Port != 636 || !got.UseTLS || got.BindDN != "cn=x" || got.BindPassword != "bind-pw-1" ||
		got.BaseDN != "dc=example,dc=org" || got.GroupRoleMap != "admins=admin" || got.AllowSignup {
		t.Errorf("a partial save changed what it did not name: %+v", got)
	}
}
