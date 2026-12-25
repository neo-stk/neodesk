package api

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestLDAPTestSendsStoredPasswordOnlyToStoredHost: the LDAP connection test
// fills in the stored bind password for a masked one only when host and
// bind DN are the stored ones; a test against another host or account
// carries no password (RV189).
func TestLDAPTestSendsStoredPasswordOnlyToStoredHost(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	received := make(chan string, 8)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(500 * time.Millisecond))
				data, _ := io.ReadAll(conn)
				received <- string(data)
			}()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	for k, v := range map[string]string{
		"ldap.host":          "127.0.0.1",
		"ldap.port":          fmt.Sprint(port),
		"ldap.bind_dn":       "cn=svc,dc=example,dc=com",
		"ldap.bind_password": "stored-bind-secret",
	} {
		if err := database.SetConfig(k, v); err != nil {
			t.Fatal(err)
		}
	}

	try := func(host, bindDN string) string {
		t.Helper()
		body := fmt.Sprintf(`{"host":%q,"port":%d,"bind_dn":%q,"bind_password":"••••••••","conn_timeout_seconds":2}`, host, port, bindDN)
		if status, answer := asConsole(t, srv, http.MethodPost, "/api/auth/ldap/test", body); status != http.StatusOK {
			t.Fatalf("POST /api/auth/ldap/test: %d %s", status, answer)
		}
		select {
		case got := <-received:
			return got
		case <-time.After(3 * time.Second):
			return ""
		}
	}
	if got := try("127.0.0.1", "cn=svc,dc=example,dc=com"); !strings.Contains(got, "stored-bind-secret") {
		t.Errorf("a test of the stored host and bind DN did not use the stored password: %q", got)
	}
	// Another server or account needs the password again: the answer says so
	// at the field, and nothing connects
	for _, c := range []struct {
		host   string
		port   int
		bindDN string
	}{
		{"localhost", port, "cn=svc,dc=example,dc=com"},
		{"127.0.0.1", port + 1, "cn=svc,dc=example,dc=com"},
		{"127.0.0.1", port, "cn=other,dc=example,dc=com"},
	} {
		body := fmt.Sprintf(`{"host":%q,"port":%d,"bind_dn":%q,"bind_password":"••••••••","conn_timeout_seconds":2}`, c.host, c.port, c.bindDN)
		status, answer := asConsole(t, srv, http.MethodPost, "/api/auth/ldap/test", body)
		if status != http.StatusOK || !strings.Contains(answer, `"field":"bind_password"`) || !strings.Contains(answer, `"success":false`) {
			t.Errorf("test with %+v: %d %s, want it refused at bind_password", c, status, answer)
		}
	}
}

// A save keeps the stored bind password only for the server and the account
// it was entered for, also after a detour through direct bind; the same
// holds for the client secret of single sign-on and its address.
func TestAnotherServerNeedsItsSecretAgain(t *testing.T) {
	const ldap, oidc = "/api/auth/ldap/config", "/api/auth/oidc/config"
	srv, _ := newInternalServer(t, nil)
	save := func(path, body string) (int, string) {
		t.Helper()
		return asConsole(t, srv, http.MethodPut, path, body)
	}
	must := func(path, body string) {
		t.Helper()
		if status, answer := save(path, body); status != http.StatusOK {
			t.Fatalf("save %s: %d %s", body, status, answer)
		}
	}
	first := `{"host":"ldap.invalid","port":636,"use_tls":true,"bind_dn":"cn=x","bind_password":"stored-pw","direct_bind":false,"skip_tls_verify":false}`
	must(ldap, first)
	for _, change := range []string{`"host":"other.invalid"`, `"port":1636`, `"bind_dn":"cn=y"`, `"skip_tls_verify":true`, `"use_tls":false`} {
		for _, password := range []string{``, `,"bind_password":"••••••••"`, `,"bind_password":null`} {
			if status, answer := save(ldap, `{`+change+password+`}`); status != http.StatusBadRequest || !strings.Contains(answer, `"field":"bind_password"`) {
				t.Errorf("%s%s: %d %s, want it refused at bind_password", change, password, status, answer)
			}
		}
	}
	if got := storedLDAP(t, srv); got.Host != "ldap.invalid" || got.BindPassword != "stored-pw" {
		t.Errorf("a refused save changed the settings: %+v", got)
	}
	must(ldap, `{"host":"other.invalid","direct_bind":true}`)
	if got := storedLDAP(t, srv).BindPassword; got != "" {
		t.Errorf("another server has the stored password after a change to direct bind: %q", got)
	}
	// Nor does it stay beside another server, or none, while no account is
	// entered; spaces are no account
	for _, change := range []string{
		`{"host":"","port":0}`,
		`{"host":"other.invalid","bind_dn":""}`,
		`{"host":"other.invalid","bind_dn":" "}`,
		`{"bind_dn":"\t"}`,
	} {
		must(ldap, first)
		must(ldap, change)
		if got := storedLDAP(t, srv); got.BindPassword != "" || got.BindDN != strings.TrimSpace(got.BindDN) {
			t.Errorf("after %s: password %q, bind DN %q", change, got.BindPassword, got.BindDN)
		}
	}
	must(ldap, first)
	must(ldap, `{"host":" ldap.invalid ","bind_dn":" cn=x "}`)
	if got := storedLDAP(t, srv); got.Host != "ldap.invalid" || got.BindDN != "cn=x" || got.BindPassword != "stored-pw" {
		t.Errorf("the same server and account with spaces: %+v", got)
	}
	must(ldap, `{"host":"other.invalid","bind_password":"new-pw"}`)

	must(oidc, `{"issuer_url":"https://idp.example.org/","client_id":"c","client_secret":"stored-secret"}`)
	for _, change := range []string{`"issuer_url":"https://other.example.org"`, `"token_url":"https://other.example.org/token"`} {
		for _, secret := range []string{``, `,"client_secret":"••••••••"`} {
			if status, answer := save(oidc, `{`+change+secret+`}`); status != http.StatusBadRequest || !strings.Contains(answer, `"field":"client_secret"`) {
				t.Errorf("%s%s: %d %s, want it refused at client_secret", change, secret, status, answer)
			}
		}
	}
	must(oidc, `{"issuer_url":"https://idp.example.org","display_name":"IdP"}`)
	if got := storedOIDC(t, srv); got.ClientSecret != "stored-secret" || got.TokenURL != "" {
		t.Errorf("single sign-on after the saves: %+v", got)
	}
	must(oidc, `{"issuer_url":"https://other.example.org","client_secret":"new-secret"}`)

	// The route for any setting leaves these to their own routes
	for _, key := range []string{"ldap.host", "oidc.token_url"} {
		if status, answer := asConsole(t, srv, http.MethodPut, "/api/config/"+key, `{"value":"third.invalid"}`); status != http.StatusBadRequest {
			t.Errorf("PUT /api/config/%s: %d %s, want 400", key, status, answer)
		}
	}
}
