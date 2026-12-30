package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

func readClientLoginOptions(t *testing.T, s *Server) []byte {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/login-options", nil)
	rec := httptest.NewRecorder()
	s.handleClientLoginOptions(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	return rec.Body.Bytes()
}

func browserSignIns(t *testing.T, s *Server, password bool) []map[string]string {
	t.Helper()
	var opts []string
	if err := json.Unmarshal(readClientLoginOptions(t, s), &opts); err != nil {
		t.Fatal(err)
	}
	if password {
		if len(opts) < 1 || opts[0] != "" {
			t.Fatalf("opts = %#v, want password first", opts)
		}
		opts = opts[1:]
	}
	if len(opts) != 1 || !strings.HasPrefix(opts[0], "common-oidc/") {
		t.Fatalf("opts = %#v", opts)
	}
	var list []map[string]string
	if err := json.Unmarshal([]byte(strings.TrimPrefix(opts[0], "common-oidc/")), &list); err != nil {
		t.Fatalf("the common-oidc list %q: %v", opts[0], err)
	}
	return list
}

// The console sign-in is always offered first, with the NeoDesk mark; the
// outside identity provider follows in the same list, because the stock
// client reads only the first common-oidc entry.
func TestHandleClientLoginOptionsOIDC(t *testing.T) {
	t.Setenv("PANEL_PUBLIC_URL", "")
	t.Setenv("PUBLIC_URL", "")
	database := testSetupDB(t)
	defer database.Close()
	s := newClientLoginTestServer(database)
	s.oidcProvider = auth.NewOIDCProvider(&auth.OIDCConfig{
		Enabled:     true,
		ClientID:    "cid",
		DisplayName: "Keycloak",
	})
	s.providerAvailableFn = func() bool { return true }
	s.SetConsoleAddress(func(string) string { return "https://console.example" })
	list := browserSignIns(t, s, true)
	if len(list) != 2 || list[0]["name"] != "NeoDesk" || list[0]["icon"] != neodeskMarkSVG || list[1]["name"] != "Keycloak" || list[1]["icon"] != "" {
		t.Fatalf("list = %#v", list)
	}
	if !strings.HasPrefix(neodeskMarkSVG, "<svg ") || !strings.Contains(neodeskMarkSVG, `fill="#58a6ff"`) {
		t.Errorf("the icon is not the NeoDesk mark: %s", neodeskMarkSVG)
	}

	// An identity provider called NeoDesk would take the console's op
	s.oidcProvider = auth.NewOIDCProvider(&auth.OIDCConfig{Enabled: true, ClientID: "cid", DisplayName: "NeoDesk"})
	if list := browserSignIns(t, s, true); len(list) != 2 || list[1]["name"] != "NeoDesk SSO" {
		t.Fatalf("list with a provider called NeoDesk = %#v", list)
	}
	if err := database.SetConfig(configPasswordSignInOff, "true"); err != nil {
		t.Fatal(err)
	}
	s.SetConsoleAddress(nil)
	if list := browserSignIns(t, s, false); len(list) != 1 || list[0]["name"] != "NeoDesk SSO" {
		t.Fatalf("list with password off and only a provider = %#v", list)
	}
}

// A button that leads nowhere is not offered, and the password form does not
// take its place while password sign-in is off.
func TestClientLoginOptionsOfferOnlyWhatCanWork(t *testing.T) {
	t.Setenv("PANEL_PUBLIC_URL", "")
	t.Setenv("PUBLIC_URL", "")
	database := testSetupDB(t)
	defer database.Close()
	s := newClientLoginTestServer(database)
	s.oidcProvider = auth.NewOIDCProvider(&auth.OIDCConfig{Enabled: true, ClientID: "cid", DisplayName: "Keycloak"})
	s.SetConsoleAddress(func(string) string { return "https://console.example" })
	var provider, console bool
	s.providerAvailableFn = func() bool { return provider }
	s.SetConsoleSignIn(func(context.Context) bool { return console })
	for _, tc := range []struct {
		passwordOff, provider, console bool
		want                           string
	}{
		{false, false, false, "password NeoDesk"},
		{false, true, false, "password NeoDesk Keycloak"},
		{true, false, false, "password_signin_off"},
		{true, false, true, "NeoDesk"},
		{true, true, false, "NeoDesk Keycloak"},
	} {
		provider, console = tc.provider, tc.console
		if err := database.SetConfig(configPasswordSignInOff, strconv.FormatBool(tc.passwordOff)); err != nil {
			t.Fatal(err)
		}
		var none struct{ Methods, Reason any }
		var got []string
		if raw := readClientLoginOptions(t, s); json.Unmarshal(raw, &none) == nil {
			got = append(got, fmt.Sprint(none.Reason))
		} else {
			if !tc.passwordOff {
				got = append(got, "password")
			}
			for _, e := range browserSignIns(t, s, !tc.passwordOff) {
				got = append(got, e["name"])
			}
		}
		if strings.Join(got, " ") != tc.want {
			t.Errorf("%+v: offered %q", tc, got)
		}
	}
}

func TestHandleClientLoginOptionsWithoutIdentityProvider(t *testing.T) {
	t.Setenv("PANEL_PUBLIC_URL", "")
	t.Setenv("PUBLIC_URL", "")
	database := testSetupDB(t)
	defer database.Close()
	s := newClientLoginTestServer(database)
	s.SetConsoleAddress(func(string) string { return "https://console.example" })
	if list := browserSignIns(t, s, true); len(list) != 1 || list[0]["name"] != "NeoDesk" {
		t.Fatalf("list = %#v", list)
	}
	if err := database.SetConfig(configPasswordSignInOff, "true"); err != nil {
		t.Fatal(err)
	}
	s.SetConsoleAddress(nil)
	const want = `{"methods":[],"reason":"password_signin_off"}`
	if got := strings.TrimSpace(string(readClientLoginOptions(t, s))); got != want {
		t.Fatalf("without console: %s, want %s", got, want)
	}
	s.SetConsoleAddress(func(string) string { return "https://127.0.0.1:21114" })
	if got := strings.TrimSpace(string(readClientLoginOptions(t, s))); got != want {
		t.Fatalf("with loopback console: %s, want %s", got, want)
	}
}

func TestClientLoginOptionsLogsOnlyWhenMethodsBecomeUnavailable(t *testing.T) {
	t.Setenv("PANEL_PUBLIC_URL", "")
	t.Setenv("PUBLIC_URL", "")
	database := testSetupDB(t)
	defer database.Close()
	s := newClientLoginTestServer(database)
	s.SetConsoleAddress(func(host string) string {
		if host == "" {
			return ""
		}
		return "https://" + host
	})
	setPasswordOff := func(value string) {
		t.Helper()
		if err := database.SetConfig(configPasswordSignInOff, value); err != nil {
			t.Fatal(err)
		}
	}
	request := func(host string) {
		req := httptest.NewRequest(http.MethodGet, "http://"+host+"/api/login-options", nil)
		s.handleClientLoginOptions(httptest.NewRecorder(), req)
	}
	setPasswordOff("true")
	const recovery = "neodesk-server password-sign-in on"
	logged := captureLog(t, func() {
		for range 3 {
			request("127.0.0.1")
			request("console.example")
		}
	})
	if count := strings.Count(logged, recovery); count != 1 {
		t.Fatalf("repeated requests logged %d recovery notices, want 1", count)
	}
	logged = captureLog(t, func() {
		setPasswordOff("false")
		request("127.0.0.1")
		setPasswordOff("true")
		request("127.0.0.1")
		if err := database.SetConfig("oidc.panel_url", "https://console.example"); err != nil {
			t.Fatal(err)
		}
		request("127.0.0.1")
		if err := database.SetConfig("oidc.panel_url", ""); err != nil {
			t.Fatal(err)
		}
		request("127.0.0.1")
	})
	if count := strings.Count(logged, recovery); count != 2 {
		t.Fatalf("two returns to the unavailable state logged %d recovery notices, want 2", count)
	}
}

func TestClientLoginOptionsContract(t *testing.T) {
	t.Setenv("PANEL_PUBLIC_URL", "")
	t.Setenv("PUBLIC_URL", "")
	data, err := os.ReadFile("testdata/client-login-options.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden map[string]any
	if err := json.Unmarshal(data, &golden); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name            string
		passwordOff     bool
		consoleURL      string
		providerEnabled bool
	}{
		{name: "password_and_console", consoleURL: "https://console.example"},
		{name: "password_off_with_console", passwordOff: true, consoleURL: "https://console.example"},
		{name: "password_off_with_provider", passwordOff: true, providerEnabled: true},
		{name: "password_off_without_browser", passwordOff: true},
		{name: "password_off_with_loopback_console", passwordOff: true, consoleURL: "http://[::1]:21114"},
		{name: "password_without_browser"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			database := testSetupDB(t)
			defer database.Close()
			s := newClientLoginTestServer(database)
			if tt.passwordOff {
				if err := database.SetConfig(configPasswordSignInOff, "true"); err != nil {
					t.Fatal(err)
				}
			}
			if tt.consoleURL != "" {
				s.SetConsoleAddress(func(string) string { return tt.consoleURL })
			}
			if tt.providerEnabled {
				s.oidcProvider = auth.NewOIDCProvider(&auth.OIDCConfig{Enabled: true, ClientID: "cid", DisplayName: "Example SSO"})
				s.providerAvailableFn = func() bool { return true }
			}
			var got any
			if err := json.Unmarshal(readClientLoginOptions(t, s), &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, golden[tt.name]) {
				t.Fatalf("login options = %#v, want %#v", got, golden[tt.name])
			}
		})
	}
}

func TestHandleClientOIDCAuthRequiresEnabled(t *testing.T) {
	s := &Server{oidcProvider: auth.NewOIDCProvider(&auth.OIDCConfig{Enabled: false})}
	req := httptest.NewRequest(http.MethodPost, "/api/oidc/auth", strings.NewReader(`{"id":"1","uuid":"u"}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	s.handleClientOIDCAuth(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
}

func TestHandleClientOIDCAuthQueryWaiting(t *testing.T) {
	p := auth.NewOIDCProvider(&auth.OIDCConfig{
		Enabled: true, ClientID: "c",
		AuthorizationURL: "https://idp.example.com/a",
		RedirectURL:      "http://localhost/cb",
	})
	_, code, err := p.BuildClientAuthURL("dev", "uuid", auth.ClientDeviceInfo{})
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{oidcProvider: p}

	req := httptest.NewRequest(http.MethodGet, "/api/oidc/auth-query?code="+code+"&id=dev&uuid=uuid", nil)
	rec := httptest.NewRecorder()
	s.handleClientOIDCAuthQuery(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var body map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["error"] != "No authed oidc is found" {
		t.Fatalf("body = %#v", body)
	}
}

func TestHandleClientOIDCAuthQueryDeviceMismatch(t *testing.T) {
	p := auth.NewOIDCProvider(&auth.OIDCConfig{
		Enabled: true, ClientID: "c",
		AuthorizationURL: "https://idp.example.com/a",
		RedirectURL:      "http://localhost/cb",
	})
	_, code, err := p.BuildClientAuthURL("dev", "uuid", auth.ClientDeviceInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if !p.CompleteClientPending(code, 1, "alice", "viewer") {
		t.Fatal("complete failed")
	}
	s := &Server{oidcProvider: p}

	req := httptest.NewRequest(http.MethodGet, "/api/oidc/auth-query?code="+code+"&id=other&uuid=uuid", nil)
	rec := httptest.NewRecorder()
	s.handleClientOIDCAuthQuery(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
}

func TestHandleClientOIDCAuthQueryOmittingDeviceRejected(t *testing.T) {
	p := auth.NewOIDCProvider(&auth.OIDCConfig{
		Enabled: true, ClientID: "c",
		AuthorizationURL: "https://idp.example.com/a",
		RedirectURL:      "http://localhost/cb",
	})
	_, code, err := p.BuildClientAuthURL("dev", "uuid", auth.ClientDeviceInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if !p.CompleteClientPending(code, 1, "alice", "viewer") {
		t.Fatal("complete failed")
	}
	s := &Server{oidcProvider: p}

	req := httptest.NewRequest(http.MethodGet, "/api/oidc/auth-query?code="+code, nil)
	rec := httptest.NewRecorder()
	s.handleClientOIDCAuthQuery(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
}

func TestHandleClientOIDCAuthQueryDeclined(t *testing.T) {
	p := auth.NewOIDCProvider(&auth.OIDCConfig{
		Enabled: true, ClientID: "c",
		AuthorizationURL: "https://idp.example.com/a",
		RedirectURL:      "http://localhost/cb",
	})
	_, code, err := p.BuildClientAuthURL("dev", "uuid", auth.ClientDeviceInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if !p.DenyClientPending(code) {
		t.Fatal("deny failed")
	}
	s := &Server{oidcProvider: p}

	poll := func(id, uuid string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/api/oidc/auth-query?code="+code+"&id="+id+"&uuid="+uuid, nil)
		rec := httptest.NewRecorder()
		s.handleClientOIDCAuthQuery(rec, req)
		return rec
	}
	errorOf := func(rec *httptest.ResponseRecorder) string {
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		return body["error"]
	}

	// A different device must not learn the result, and must not end the code.
	if rec := poll("other", "uuid"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("mismatched device: status %d body %s", rec.Code, rec.Body.String())
	}

	// The matching device is told it was declined, with the same text as the
	// console sign-in's decline.
	rec := poll("dev", "uuid")
	if rec.Code != http.StatusOK || errorOf(rec) != consoleLoginDeclinedMsg {
		t.Fatalf("declined poll: status %d body %s", rec.Code, rec.Body.String())
	}

	// The code is ended once: a further poll gets the keep-polling phrase.
	if rec := poll("dev", "uuid"); errorOf(rec) != "No authed oidc is found" {
		t.Fatalf("second poll: body %s", rec.Body.String())
	}
}

func TestHandleClientOIDCAuthQuerySuccessIncludesUserInfo(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()
	createClientLoginTestUser(t, database, "alice", "unused-password", false)

	user, err := database.GetUser("alice")
	if err != nil || user == nil {
		t.Fatalf("GetUser: %v", err)
	}

	p := auth.NewOIDCProvider(&auth.OIDCConfig{
		Enabled: true, ClientID: "c",
		AuthorizationURL: "https://idp.example.com/a",
		RedirectURL:      "http://localhost/cb",
	})
	_, code, err := p.BuildClientAuthURL("dev1", "uuid1", auth.ClientDeviceInfo{})
	if err != nil {
		t.Fatal(err)
	}
	if !p.CompleteClientPending(code, user.ID, user.Username, user.Role) {
		t.Fatal("complete failed")
	}

	s := newClientLoginTestServer(database)
	s.oidcProvider = p

	req := httptest.NewRequest(http.MethodGet, "/api/oidc/auth-query?code="+code+"&id=dev1&uuid=uuid1", nil)
	rec := httptest.NewRecorder()
	s.handleClientOIDCAuthQuery(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}

	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["type"] != "access_token" {
		t.Fatalf("type = %#v", body["type"])
	}
	token, _ := body["access_token"].(string)
	if token == "" {
		t.Fatal("expected access_token")
	}
	userObj, ok := body["user"].(map[string]any)
	if !ok {
		t.Fatalf("user = %#v", body["user"])
	}
	if _, ok := userObj["info"].(map[string]any); !ok {
		t.Fatalf("user.info missing or wrong type: %#v", userObj["info"])
	}
	if userObj["name"] != "alice" {
		t.Fatalf("user.name = %#v", userObj["name"])
	}
}

func TestRustdeskUserPayloadHasInfo(t *testing.T) {
	payload := rustdeskUserPayload("bob", auth.RoleAdmin)
	info, ok := payload["info"].(map[string]any)
	if !ok || info == nil {
		t.Fatalf("info = %#v", payload["info"])
	}
	if payload["is_admin"] != true {
		t.Fatalf("is_admin = %#v", payload["is_admin"])
	}
}

func TestEnsureOIDCUserPreservesRoleWhenOnlyDefaultApplies(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()

	hash, err := auth.HashPassword("unused")
	if err != nil {
		t.Fatal(err)
	}
	user := &db.User{
		Username:     "oidc-admin",
		PasswordHash: hash,
		Role:         auth.RoleAdmin,
		AuthProvider: db.AuthProviderOIDC,
	}
	if err := database.CreateUser(user); err != nil {
		t.Fatal(err)
	}

	s := &Server{db: database}
	got, code := s.ensureOIDCUser(&auth.OIDCResult{
		Username:      "oidc-admin",
		Role:          auth.RoleViewer,
		RoleFromGroup: false,
	}, &auth.OIDCConfig{AllowSignup: true, DefaultRole: auth.RoleViewer})
	if code != "" {
		t.Fatalf("ensureOIDCUser code = %q", code)
	}
	if got.Role != auth.RoleAdmin {
		t.Fatalf("role = %q, want %q", got.Role, auth.RoleAdmin)
	}
}

func TestEnsureOIDCUserAppliesExplicitGroupRole(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()

	hash, err := auth.HashPassword("unused")
	if err != nil {
		t.Fatal(err)
	}
	user := &db.User{
		Username:     "oidc-group-admin",
		PasswordHash: hash,
		Role:         auth.RoleViewer,
		AuthProvider: db.AuthProviderOIDC,
	}
	if err := database.CreateUser(user); err != nil {
		t.Fatal(err)
	}

	s := &Server{db: database}
	got, code := s.ensureOIDCUser(&auth.OIDCResult{
		Username:      "oidc-group-admin",
		Role:          auth.RoleAdmin,
		RoleFromGroup: true,
	}, &auth.OIDCConfig{AllowSignup: true, DefaultRole: auth.RoleViewer})
	if code != "" {
		t.Fatalf("ensureOIDCUser code = %q", code)
	}
	if got.Role != auth.RoleAdmin {
		t.Fatalf("role = %q, want %q", got.Role, auth.RoleAdmin)
	}
}

// TestEnsureOIDCUserLeavesOtherAccountsAlone: a single sign-on whose name
// belongs to a local or directory account is refused with
// username_collision and leaves the account as it was (RV116).
func TestEnsureOIDCUserLeavesOtherAccountsAlone(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()
	s := &Server{db: database}
	for _, provider := range []string{db.AuthProviderLocal, db.AuthProviderLDAP} {
		name := "boss-" + provider
		if err := database.CreateUser(&db.User{Username: name, PasswordHash: "hash", Role: auth.RoleAdmin, AuthProvider: provider}); err != nil {
			t.Fatal(err)
		}
		got, code := s.ensureOIDCUser(&auth.OIDCResult{Username: name, Role: auth.RoleViewer}, &auth.OIDCConfig{AllowSignup: true})
		if got != nil || code != "username_collision" {
			t.Errorf("sign-on as a %q account: user %v, code %q, want username_collision", provider, got, code)
		}
		if u, _ := database.GetUser(name); u == nil || u.AuthProvider != provider || u.Role != auth.RoleAdmin {
			t.Errorf("the %q account after the refused sign-on: %+v", provider, u)
		}
	}
}
