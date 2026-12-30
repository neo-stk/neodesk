package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/cluster"
	"github.com/neodeskapp/neodesk/neodesk-server/console/limits"
)

// clientSignIn is a server with an identity provider that signs in
// sso-alice, reached through the client API port's rules.
type clientSignIn struct {
	t       *testing.T
	srv     *Server
	h       http.Handler
	idToken string
}

func newClientSignIn(t *testing.T) *clientSignIn {
	t.Helper()
	c := &clientSignIn{t: t}
	// The provider never fetches from loopback (oidc_exchange_test.go)
	ip := privateIPv4(t)
	ln, err := net.Listen("tcp", ip+":0")
	if err != nil {
		t.Fatal(err)
	}
	tokenSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "access-token", "id_token": c.idToken})
	}))
	tokenSrv.Listener.Close()
	tokenSrv.Listener = ln
	tokenSrv.Start()
	t.Cleanup(tokenSrv.Close)

	srv, database := newInternalServer(t, nil)
	srv.SetJWTManager(auth.NewJWTManager("client-sign-in-secret-0123456789", time.Hour))
	for k, v := range map[string]string{
		"oidc.enabled":               "true",
		"oidc.client_id":             "console",
		"oidc.issuer_url":            "https://idp.example.com",
		"oidc.redirect_url":          "http://localhost:21114/api/auth/oidc/callback",
		"oidc.authorization_url":     "https://idp.example.com/authorize",
		"oidc.token_url":             tokenSrv.URL + "/token",
		"oidc.auto_discovery":        "false",
		"oidc.allowed_private_cidrs": ip + "/32",
	} {
		if err := database.SetConfig(k, v); err != nil {
			t.Fatal(err)
		}
	}
	srv.InitOIDC()
	t.Cleanup(srv.oidcProvider.Close)
	c.srv = srv
	c.h = limits.WANStack(limits.WANOptions{})(srv.ListenerHandler())
	return c
}

func (c *clientSignIn) call(method, path, body, from, language string) *httptest.ResponseRecorder {
	c.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept-Language", language)
	req.RemoteAddr = from + ":40000"
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		c.t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
	}
	return rec
}

// start is an app's start of the sign-in; it returns the poll code.
func (c *clientSignIn) start(name string) string {
	c.t.Helper()
	body, _ := json.Marshal(map[string]any{"op": "SSO", "id": "123456789", "uuid": "uuid-1",
		"deviceInfo": map[string]string{"name": name, "os": "windows", "type": "client"}})
	var out struct{ Code, URL string }
	if err := json.Unmarshal(c.call(http.MethodPost, "/api/oidc/auth", string(body), "198.51.100.9", "").Body.Bytes(), &out); err != nil {
		c.t.Fatal(err)
	}
	authURL, err := url.Parse(out.URL)
	if err != nil {
		c.t.Fatal(err)
	}
	payload, _ := json.Marshal(map[string]any{"nonce": authURL.Query().Get("nonce"), "iss": "https://idp.example.com",
		"aud": "console", "preferred_username": "sso-alice"})
	c.idToken = "eyJhbGciOiJSUzI1NiJ9." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
	return out.Code
}

// browser is a GET of the callback in the person's browser.
func (c *clientSignIn) browser(query url.Values, language string) *httptest.ResponseRecorder {
	c.t.Helper()
	return c.call(http.MethodGet, "/api/auth/oidc/callback?"+query.Encode(), "", "203.0.113.7", language)
}

func (c *clientSignIn) callback(code, language string) *httptest.ResponseRecorder {
	c.t.Helper()
	return c.browser(url.Values{"code": {"idp-code"}, "state": {code}}, language)
}

// poll is the app's poll: the account it got a token for, "" while it
// waits.
func (c *clientSignIn) poll(code string) string {
	c.t.Helper()
	var out struct {
		Error string `json:"error"`
		Token string `json:"access_token"`
		User  struct {
			Name string `json:"name"`
		} `json:"user"`
	}
	raw := c.call(http.MethodGet, "/api/oidc/auth-query?code="+code+"&id=123456789&uuid=uuid-1", "", "198.51.100.9", "").Body.Bytes()
	if err := json.Unmarshal(raw, &out); err != nil {
		c.t.Fatal(err)
	}
	if (out.Token == "") != (out.Error == "No authed oidc is found") {
		c.t.Fatalf("poll: %s", raw)
	}
	return out.User.Name
}

// pollError is the app's poll, returning the error the server answered. It
// asserts no token came alongside an error.
func (c *clientSignIn) pollError(code string) string {
	c.t.Helper()
	var out struct {
		Error string `json:"error"`
		Token string `json:"access_token"`
	}
	raw := c.call(http.MethodGet, "/api/oidc/auth-query?code="+code+"&id=123456789&uuid=uuid-1", "", "198.51.100.9", "").Body.Bytes()
	if err := json.Unmarshal(raw, &out); err != nil {
		c.t.Fatal(err)
	}
	if out.Token != "" {
		c.t.Fatalf("poll returned a token with error %q: %s", out.Error, raw)
	}
	return out.Error
}

var confirmField = regexp.MustCompile(`name="confirm" value="([^"]+)"`)

func confirmOf(t *testing.T, page string) string {
	t.Helper()
	m := confirmField.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("the page asks nothing: %s", page)
	}
	return html.UnescapeString(m[1])
}

// The app gets its token after Allow on the page that names it, once.
func TestClientSignInWaitsForAllow(t *testing.T) {
	c := newClientSignIn(t)
	code := c.start("Office PC")
	page := c.callback(code, "").Body.String()
	for _, want := range []string{"sso-alice", "Office PC", "windows", "123456789", "198.51.100.9", ">Allow<", ">Deny<"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q: %s", want, page)
		}
	}
	if name := c.poll(code); name != "" {
		t.Fatalf("signed in as %q before the answer", name)
	}
	c.browser(url.Values{"confirm": {code}, "answer": {"allow"}}, "")
	if name := c.poll(code); name != "" {
		t.Fatalf("signed in as %q with the app's own code", name)
	}

	answer := url.Values{"confirm": {confirmOf(t, page)}, "answer": {"allow"}}
	if done := c.browser(answer, "").Body.String(); !strings.Contains(done, "The app is signed in") {
		t.Errorf("after Allow: %s", done)
	}
	if name := c.poll(code); name != "sso-alice" {
		t.Errorf("after Allow the app is %q", name)
	}
	if again := c.browser(answer, "").Body.String(); !strings.Contains(again, "This sign-in has ended") {
		t.Errorf("a second answer: %s", again)
	}
	if name := c.poll(code); name != "" {
		t.Errorf("a second token for %q", name)
	}
}

// After Deny, or an answer that is neither Allow, the app's next poll is
// told the sign-in was declined, once, and the code cannot be allowed
// afterwards.
func TestClientSignInEndsWithDeny(t *testing.T) {
	c := newClientSignIn(t)
	for _, answer := range []string{"deny", ""} {
		code := c.start("Office PC")
		secret := confirmOf(t, c.callback(code, "").Body.String())
		if done := c.browser(url.Values{"confirm": {secret}, "answer": {answer}}, "").Body.String(); !strings.Contains(done, "Sign-in denied") {
			t.Errorf("answer %q: %s", answer, done)
		}
		// The app learns it was declined instead of waiting out its timeout.
		if got := c.pollError(code); got != consoleLoginDeclinedMsg {
			t.Errorf("answer %q: poll after deny = %q, want the declined text", answer, got)
		}
		// Told once: the code is ended and a later poll keeps polling.
		if got := c.pollError(code); got != "No authed oidc is found" {
			t.Errorf("answer %q: second poll = %q, want the keep-polling phrase", answer, got)
		}
	}
}

// What the app says about itself is text on the page, the page is in the
// browser's language and no other site can frame it.
func TestClientSignInPage(t *testing.T) {
	c := newClientSignIn(t)
	rec := c.callback(c.start("<b>\"PC\"</b>\u202e\n{account}"), "de-DE,de;q=0.9,en;q=0.5")
	page := rec.Body.String()
	if !strings.Contains(page, "<bdi>&lt;b&gt;&#34;PC&#34;&lt;/b&gt; {account}</bdi>") {
		t.Errorf("the computer's name: %s", page)
	}
	if !strings.Contains(page, `<html lang="de" dir="ltr">`) || !strings.Contains(page, ">Erlauben<") || !strings.Contains(page, "mit deinem Konto <bdi>sso-alice</bdi>") {
		t.Errorf("not the German page: %s", page)
	}
	policy := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(policy, "frame-ancestors 'none'") || !strings.Contains(policy, "style-src 'unsafe-inline'") ||
		rec.Header().Get("X-Frame-Options") != "DENY" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("headers: %v", rec.Header())
	}
	if page = c.callback(c.start("PC"), "ar").Body.String(); !strings.Contains(page, `<html lang="ar" dir="rtl">`) {
		t.Errorf("not the Arabic page: %s", page)
	}
}

// failingKV is a store of the sign-ins in progress that fails at one of its
// steps.
type failingKV struct {
	cluster.KV
	step string
}

var errKVDown = errors.New("the store does not answer")

func (f *failingKV) Set(ctx context.Context, key, value string, ttl time.Duration) error {
	if f.step == "set" {
		return errKVDown
	}
	return f.KV.Set(ctx, key, value, ttl)
}

func (f *failingKV) Get(ctx context.Context, key string) (string, bool, error) {
	if f.step == "get" {
		return "", false, errKVDown
	}
	return f.KV.Get(ctx, key)
}

func (f *failingKV) Take(ctx context.Context, key string) (string, bool, error) {
	if f.step == "take" {
		return "", false, errKVDown
	}
	return f.KV.Take(ctx, key)
}

// Without the sign-in settings nobody is asked, and an answer that can't be
// read or stored signs nobody in. An answer needs no settings.
func TestClientSignInWhenSomethingCannotBeRead(t *testing.T) {
	c := newClientSignIn(t)
	kv := &failingKV{KV: cluster.NewMemKV()}
	c.srv.oidcProvider.SetKV(kv)
	database := c.srv.db

	code := c.start("Office PC")
	c.srv.db = unreadSettings{database}
	page := c.callback(code, "").Body.String()
	c.srv.db = database
	if confirmField.MatchString(page) || !strings.Contains(page, "Sign-in failed") {
		t.Errorf("callback without the settings: %s", page)
	}
	if name := c.poll(code); name != "" {
		t.Errorf("signed in as %q without the settings", name)
	}

	for _, step := range []string{"take", "get", "set"} {
		code := c.start("Office PC")
		answer := url.Values{"confirm": {confirmOf(t, c.callback(code, "").Body.String())}, "answer": {"allow"}}
		kv.step = step
		done := c.browser(answer, "").Body.String()
		kv.step = ""
		if !strings.Contains(done, "This sign-in has ended") {
			t.Errorf("Allow while %s fails: %s", step, done)
		}
		if name := c.poll(code); name != "" {
			t.Errorf("Allow while %s fails signed in %q", step, name)
		}
	}

	code = c.start("Office PC")
	answer := url.Values{"confirm": {confirmOf(t, c.callback(code, "").Body.String())}, "answer": {"allow"}}
	c.srv.db = unreadSettings{database}
	c.browser(answer, "")
	if name := c.poll(code); name != "sso-alice" {
		t.Errorf("Allow while the settings can't be read: the app is %q", name)
	}
}
