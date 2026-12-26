package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

func storedLDAP(t *testing.T, srv *Server) *auth.LDAPConfig {
	t.Helper()
	cfg, err := srv.loadLDAPConfig()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func storedOIDC(t *testing.T, srv *Server) *auth.OIDCConfig {
	t.Helper()
	cfg, err := srv.loadOIDCConfig()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// unreadSettings is a database whose reads of the sign-in settings fail.
type unreadSettings struct{ db.Database }

var errSettingsUnread = errors.New("database is locked")

func signInSetting(key string) bool {
	return strings.HasPrefix(key, "ldap.") || strings.HasPrefix(key, "oidc.")
}

func (u unreadSettings) GetConfig(key string) (string, error) {
	if signInSetting(key) {
		return "", errSettingsUnread
	}
	return u.Database.GetConfig(key)
}

func (u unreadSettings) ListConfigByPrefix(prefix string) ([]db.ServerConfig, error) {
	if signInSetting(prefix) {
		return nil, errSettingsUnread
	}
	return u.Database.ListConfigByPrefix(prefix)
}

// While the stored sign-in settings can't be read, a save of one field is
// refused and changes none of them, and the settings aren't shown as the
// defaults.
func TestSignInSettingsStayWhenTheyCannotBeRead(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	for _, c := range []struct{ path, full, one, secret, signup string }{
		{"/api/auth/oidc/config", `{"issuer_url":"https://idp.example.org","client_id":"neodesk","client_secret":"stored-1","allow_signup":false}`,
			`{"display_name":"IdP"}`, "oidc.client_secret", "oidc.allow_signup"},
		{"/api/auth/ldap/config", `{"host":"ldap.invalid","bind_dn":"cn=x","bind_password":"stored-1","allow_signup":false}`,
			`{"default_role":"operator"}`, "ldap.bind_password", "ldap.allow_signup"},
	} {
		srv.db = database
		if status, body := asConsole(t, srv, http.MethodPut, c.path, c.full); status != http.StatusOK {
			t.Fatalf("save %s: %d %s", c.path, status, body)
		}
		srv.db = unreadSettings{database}
		if status, body := asConsole(t, srv, http.MethodPut, c.path, c.one); status != http.StatusInternalServerError {
			t.Errorf("PUT %s without its stored settings: %d %s, want 500", c.path, status, body)
		}
		if status, body := asConsole(t, srv, http.MethodGet, c.path, ""); status != http.StatusInternalServerError {
			t.Errorf("GET %s without its stored settings: %d %s, want 500", c.path, status, body)
		}
		for key, want := range map[string]string{c.secret: "stored-1", c.signup: "false"} {
			if got, err := database.GetConfig(key); err != nil || got != want {
				t.Errorf("%s after the refused save: %q %v, want %q", key, got, err, want)
			}
		}
	}
}

// A provider whose settings can't be read at the start gets them as soon as
// they can be; one that runs keeps its settings meanwhile.
func TestProvidersReadTheirSettingsAgain(t *testing.T) {
	retry := settingsRetry
	settingsRetry = time.Millisecond
	t.Cleanup(func() { settingsRetry = retry })
	srv, database := newInternalServer(t, nil)
	if err := database.SetConfigValues(map[string]string{"ldap.enabled": "true", "ldap.host": "ldap.invalid", "ldap.allow_signup": "false"}); err != nil {
		t.Fatal(err)
	}
	reads := make(chan struct{}, 1)
	srv.db = failsOnce{Database: database, failed: reads}
	srv.InitLDAP()
	for deadline := time.Now().Add(10 * time.Second); !srv.ldapProvider.IsEnabled(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the directory stays off after its settings can be read again")
		}
	}
	if srv.ldapProvider.Config().AllowSignup {
		t.Error("sign-up is on, but it is stored as off")
	}
	srv.db = unreadSettings{database}
	srv.stopping.Store(true)
	srv.InitLDAP()
	if !srv.ldapProvider.IsEnabled() {
		t.Error("a failed read switched the running directory off")
	}
}

// failsOnce fails the first read of the settings.
type failsOnce struct {
	db.Database
	failed chan struct{}
}

func (f failsOnce) ListConfigByPrefix(prefix string) ([]db.ServerConfig, error) {
	select {
	case f.failed <- struct{}{}:
		return nil, errSettingsUnread
	default:
		return f.Database.ListConfigByPrefix(prefix)
	}
}

// Whether a new person may get an account is a setting: while the settings
// can't be read, a sign-in ends without one.
func TestSignInEndsWhenItsSettingsCannotBeRead(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	if err := database.SetConfigValues(oidcSettings(&auth.OIDCConfig{Enabled: true, ClientID: "c",
		AuthorizationURL: "https://idp.example.com/a", TokenURL: "https://idp.example.com/t"})); err != nil {
		t.Fatal(err)
	}
	srv.InitOIDC()
	srv.db = unreadSettings{database}
	rec := httptest.NewRecorder()
	srv.handleOIDCCallback(rec, httptest.NewRequest(http.MethodGet, "/api/auth/oidc/callback?code=c&state=s", nil))
	if got := rec.Header().Get("Location"); rec.Code != http.StatusFound || !strings.HasSuffix(got, "/login?error=oidc_error") {
		t.Errorf("callback: %d to %q, want the sign-in page with oidc_error", rec.Code, got)
	}
}
