package auth_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/passkeys/passkeytest"
)

// The answer to a sign-in from outside the console network restriction:
// the same for every account, known or not.
const outsideNetwork = `{"success":false,"error":"You can't sign in to this console from your network.","code":"network_not_allowed"}`

// allowFrom saves the allowed networks of Settings, Sign-in.
func (w *world) allowFrom(list string) {
	w.t.Helper()
	if err := w.s.Deps().Network.Save(context.Background(), list); err != nil {
		w.t.Fatal(err)
	}
}

// refusedFromOutside lists the audit entries of refused sign-ins by method.
func (w *world) refusedFromOutside() []string {
	w.t.Helper()
	var out []string
	for _, row := range w.audit() {
		if strings.HasPrefix(row, "login_network_refused|") {
			out = append(out, row)
		}
	}
	return out
}

func refusedEntry(method, ip string) string {
	return "login_network_refused|Sign-in from outside the console network restriction; method=" + method + "; ip=" + ip + "|" + ip + "|0"
}

// A password sign-in from outside the list is refused before the
// password is looked at: the same answer for a known and an unknown
// account, no sign-in attempt, an audit entry. Inside the list it works.
func TestPasswordSignInOutsideTheNetwork(t *testing.T) {
	eachWorld(t, setup{}, func(t *testing.T, w *world) {
		w.addUser(user{name: "alice"})
		w.allowFrom("192.0.2.0/24\n2001:db8::/32")
		a := w.agent()
		want(t, "right password", a.post("/api/auth/login", login("alice", password)), http.StatusForbidden, outsideNetwork)
		want(t, "wrong password", a.post("/api/auth/login", login("alice", "wrong")), http.StatusForbidden, outsideNetwork)
		want(t, "unknown account", a.post("/api/auth/login", login("nobody", "x")), http.StatusForbidden, outsideNetwork)
		want(t, "not signed in", a.get("/api/auth/verify"), http.StatusUnauthorized, notSignedIn)
		equal(t, "attempts", w.attempts(), nil)
		equal(t, "audit", w.refusedFromOutside(), []string{
			refusedEntry("password", "127.0.0.1"), refusedEntry("password", "127.0.0.1"), refusedEntry("password", "127.0.0.1"),
		})

		w.allowFrom("192.0.2.0/24, 127.0.0.1")
		want(t, "inside the list", a.post("/api/auth/login", login("alice", password)), http.StatusOK, signedInAlice)

		w.allowFrom("")
		want(t, "empty list", w.agent().post("/api/auth/login", login("alice", password)), http.StatusOK, signedInAlice)
	})
}

// A directory (LDAP) sign-in from outside the list never reaches the
// directory.
func TestDirectorySignInOutsideTheNetwork(t *testing.T) {
	eachWorld(t, setup{}, func(t *testing.T, w *world) {
		w.api.json("GET /api/auth/sso/status", 200, `{"ldap_enabled":true,"oidc_enabled":false,"any_enabled":true}`)
		w.api.json("POST /api/auth/login", 200, `{"token":"jwt","role":"operator","auth_provider":"ldap"}`)
		w.addUser(user{name: "dora", provider: "ldap", role: "viewer", hash: "$2b$04$unusableunusableunusableunusableunusableunusableunusab"})
		w.allowFrom("192.0.2.0/24")
		want(t, "outside", w.agent().post("/api/auth/login", login("dora", "dir-pass")), http.StatusForbidden, outsideNetwork)
		if calls := w.api.seen("POST /api/auth/login"); len(calls) != 0 {
			t.Fatalf("the directory was asked: %+v", calls)
		}
		w.allowFrom("127.0.0.0/8")
		if res := w.agent().post("/api/auth/login", login("dora", "dir-pass")); res.status != http.StatusOK {
			t.Fatalf("inside: %d %s", res.status, res.body)
		}
		if calls := w.api.seen("POST /api/auth/login"); len(calls) != 1 {
			t.Fatalf("calls to the directory: %+v", calls)
		}
	})
}

// The second step of a password sign-in is refused once the browser is
// outside the list.
func TestSecondFactorOutsideTheNetwork(t *testing.T) {
	eachWorld(t, setup{}, func(t *testing.T, w *world) {
		w.addUser(user{name: "tom", totpSecret: "JBSWY3DPEHPK3PXP", totpEnabled: true})
		a := w.agent()
		want(t, "password step", a.post("/api/auth/login", login("tom", password)), http.StatusOK, `{"success":true,"totp_required":true}`)
		w.allowFrom("192.0.2.0/24")
		want(t, "code step", a.post("/api/auth/totp/verify", `{"code":"000000"}`), http.StatusForbidden, outsideNetwork)
		equal(t, "audit", w.refusedFromOutside(), []string{refusedEntry("second factor", "127.0.0.1")})
	})
}

// A passkey sign-in from outside the list gets no ceremony.
func TestPasskeySignInOutsideTheNetwork(t *testing.T) {
	eachWorld(t, behindProxy, func(t *testing.T, w *world) {
		w.addUser(user{name: "ada"})
		a := w.passkeyAgent()
		a.signIn("ada")
		key := passkeytest.New(passkeyOrigin)
		if res := addPasskey(t, a, key, "Laptop", `{"password":"`+password+`"}`); res.status != http.StatusOK {
			t.Fatalf("add: %d %s", res.status, res.body)
		}
		w.allowFrom("192.0.2.0/24")
		b := w.passkeyAgent()
		want(t, "options", b.post("/api/auth/passkeys/signin/options", `{}`), http.StatusForbidden, outsideNetwork)
		want(t, "answer", b.post("/api/auth/passkeys/signin", `{"credential":{}}`), http.StatusForbidden, outsideNetwork)
		want(t, "not signed in", b.get("/api/auth/verify"), http.StatusUnauthorized, notSignedIn)

		// Behind the trusted proxy the forwarded client counts
		w.allowFrom("192.0.2.0/24")
		c := w.passkeyAgent()
		c.header = append(c.header, "X-Forwarded-For", "192.0.2.44")
		res := passkeyStep(t, c, key, "/api/auth/passkeys/signin/options", "/api/auth/passkeys/signin", "")
		if res.status != http.StatusOK || !strings.Contains(res.body, `"username":"ada"`) {
			t.Fatalf("inside the list: %d %s", res.status, res.body)
		}
		equal(t, "audit", w.refusedFromOutside(), []string{refusedEntry("passkey", "127.0.0.1"), refusedEntry("passkey", "127.0.0.1")})
	})
}

// A single sign-on (OIDC) from outside the list: authorize, the callback
// of a sign-in this browser started and the session step are refused
// before the signal server is asked. NeoDesk Desktop's callbacks, which
// this browser did not start, still go to the signal server.
func TestSingleSignOnOutsideTheNetwork(t *testing.T) {
	eachWorld(t, setup{}, func(t *testing.T, w *world) {
		w.provider(`"token":"t","username":"sso-user","role":"viewer"`)
		w.allowFrom("192.0.2.0/24")
		a := w.agent()
		res := a.get("/api/auth/oidc/authorize")
		if res.status != http.StatusFound || res.header.Get("Location") != "/login?error=network_not_allowed" {
			t.Fatalf("authorize: %d %q", res.status, res.header.Get("Location"))
		}
		if calls := w.api.seen("GET /api/auth/oidc/authorize"); len(calls) != 0 {
			t.Fatalf("the signal server was asked to authorize: %+v", calls)
		}

		// Started inside the list, back from the provider outside it
		w.allowFrom("")
		res = a.get("/api/auth/oidc/authorize")
		state, _ := url.Parse(res.header.Get("Location"))
		w.allowFrom("192.0.2.0/24")
		res = a.get("/api/auth/oidc/callback?code=from-the-provider&state=" + state.Query().Get("state"))
		if res.status != http.StatusFound || res.header.Get("Location") != "/login?error=network_not_allowed" {
			t.Fatalf("callback: %d %q", res.status, res.header.Get("Location"))
		}
		if calls := w.api.seen("GET /api/auth/oidc/callback"); len(calls) != 0 {
			t.Fatalf("the code was exchanged: %+v", calls)
		}
		if a.cookies["nd.oidc"] != "" {
			t.Error("the refused callback must clear the sign-in's cookie")
		}

		// The session step with a code the browser holds
		res = w.agent().holdsCode("once-1").get("/api/auth/oidc/session?code=once-1")
		if res.status != http.StatusFound || res.header.Get("Location") != "/login?error=network_not_allowed" {
			t.Fatalf("session: %d %q", res.status, res.header.Get("Location"))
		}
		if calls := w.api.seen("POST /api/auth/oidc/exchange"); len(calls) != 0 {
			t.Fatalf("the code was exchanged: %+v", calls)
		}

		// A callback this browser did not start (NeoDesk Desktop's) goes on
		res = w.agent().get("/api/oidc/callback?code=c&state=desktop-state")
		if res.status != http.StatusBadRequest || res.body != "invalid or expired state\n" {
			t.Fatalf("desktop callback: %d %s", res.status, res.body)
		}
		if calls := w.api.seen("GET /api/auth/oidc/callback"); len(calls) != 1 {
			t.Fatalf("calls to the signal server: %+v", calls)
		}
		equal(t, "audit", w.refusedFromOutside(), []string{refusedEntry("oidc", "127.0.0.1"), refusedEntry("oidc", "127.0.0.1"), refusedEntry("oidc", "127.0.0.1")})
		if n := w.int(`SELECT COUNT(*) FROM panel_sessions WHERE user_id IS NOT NULL`); n != 0 {
			t.Errorf("%d signed-in sessions", n)
		}

		// Inside the list the single sign-on works
		w.allowFrom("127.0.0.1")
		if res := singleSignOn(t, w.agent(), ""); res.status != http.StatusFound || res.header.Get("Location") != "/" {
			t.Fatalf("inside: %d %q", res.status, res.header.Get("Location"))
		}
	})
}

// A SAML sign-in from outside the list: the start and the response the
// identity provider posts are refused before the response is checked.
func TestSAMLSignInOutsideTheNetwork(t *testing.T) {
	eachWorld(t, setup{}, func(t *testing.T, w *world) {
		idp := samlWorld(t, w, true)
		w.allowFrom("192.0.2.0/24")
		a := w.agent()
		if res := a.get("/api/auth/saml/login"); res.header.Get("Location") != "/login?error=network_not_allowed" {
			t.Fatalf("start: %d %q", res.status, res.header.Get("Location"))
		}
		// Started inside the list, posted back from outside it
		w.allowFrom("")
		start := a.get("/api/auth/saml/login")
		response := idp.Answer(start.header.Get("Location"))
		w.allowFrom("192.0.2.0/24")
		res := a.do("POST", "/api/auth/saml/acs", url.Values{"SAMLResponse": {response}}.Encode(), "Content-Type", "application/x-www-form-urlencoded")
		if res.status != http.StatusFound || res.header.Get("Location") != "/login?error=network_not_allowed" {
			t.Fatalf("ACS: %d %q", res.status, res.header.Get("Location"))
		}
		want(t, "not signed in", a.get("/api/auth/verify"), http.StatusUnauthorized, notSignedIn)
		for _, row := range w.audit() {
			if strings.HasPrefix(row, "login_failed|") || strings.HasPrefix(row, "login|") {
				t.Errorf("the response was looked at: %s", row)
			}
		}
		if n := w.int(`SELECT COUNT(*) FROM users WHERE username = 'ada'`); n != 0 {
			t.Error("a refused SAML sign-in made the account")
		}
		equal(t, "audit", w.refusedFromOutside(), []string{refusedEntry("saml", "127.0.0.1"), refusedEntry("saml", "127.0.0.1")})

		w.allowFrom("127.0.0.1")
		if res := samlSignIn(t, w.agent(), idp, "/api/auth/saml/login"); res.header.Get("Location") != "/" {
			t.Fatalf("inside: %d %q", res.status, res.header.Get("Location"))
		}
	})
}

// With TRUST_PROXY the forwarded client is checked, as the sign-in limits
// count it; without it the forwarded header counts for nothing.
func TestSignInNetworkHonoursTrustProxy(t *testing.T) {
	for _, c := range []struct {
		trust   string
		from    string
		allowed bool
	}{
		{"loopback", "192.0.2.44", true},
		{"loopback", "198.51.100.7", false},
		{"", "192.0.2.44", false},
	} {
		t.Run(c.trust+" "+c.from, func(t *testing.T) {
			w := newWorld(t, nil, setup{trustProxy: c.trust})
			w.addUser(user{name: "alice"})
			w.allowFrom("192.0.2.0/24")
			res := w.agent("X-Forwarded-For", c.from).post("/api/auth/login", login("alice", password))
			if c.allowed {
				want(t, "allowed", res, http.StatusOK, signedInAlice)
				return
			}
			want(t, "refused", res, http.StatusForbidden, outsideNetwork)
			ip := "127.0.0.1"
			if c.trust != "" {
				ip = c.from
			}
			equal(t, "audit", w.refusedFromOutside(), []string{refusedEntry("password", ip)})
		})
	}
}

// CONSOLE_ALLOW_FROM decides over the saved list.
func TestSignInNetworkFromTheEnvironment(t *testing.T) {
	eachWorld(t, setup{env: map[string]string{"CONSOLE_ALLOW_FROM": "192.0.2.0/24"}}, func(t *testing.T, w *world) {
		w.addUser(user{name: "alice"})
		w.allowFrom("127.0.0.1")
		want(t, "outside the environment's list", w.agent().post("/api/auth/login", login("alice", password)), http.StatusForbidden, outsideNetwork)
	})
	eachWorld(t, setup{env: map[string]string{"CONSOLE_ALLOW_FROM": "127.0.0.0/8, 192.0.2.0/24"}}, func(t *testing.T, w *world) {
		w.addUser(user{name: "alice"})
		w.allowFrom("192.0.2.0/24")
		want(t, "inside the environment's list", w.agent().post("/api/auth/login", login("alice", password)), http.StatusOK, signedInAlice)
	})
}

// A browser signed in inside the list that turns up outside it is signed
// out at its next request: the API says why, the page goes to the
// sign-in page with the reason.
func TestRunningSessionOutsideTheNetwork(t *testing.T) {
	eachWorld(t, setup{trustProxy: "loopback", build: true}, func(t *testing.T, w *world) {
		alice := w.addUser(user{name: "alice"})
		a := w.agent()
		a.signIn("alice")
		b := w.agent()
		b.signIn("alice")
		w.allowFrom("127.0.0.1, 192.0.2.0/24")
		if res := a.get("/api/auth/verify"); res.status != http.StatusOK {
			t.Fatalf("inside the list: %d %s", res.status, res.body)
		}
		want(t, "API outside", a.get("/api/auth/verify", "X-Forwarded-For", "198.51.100.7"), http.StatusUnauthorized,
			`{"success":false,"error":"You were signed out because this console can't be used from your network.","code":"session_outside_network"}`)
		// Back inside the list the session stays ended
		if res := a.get("/api/auth/verify"); res.status != http.StatusUnauthorized {
			t.Fatalf("back inside: %d %s", res.status, res.body)
		}
		res := b.get("/devices", "X-Forwarded-For", "198.51.100.7")
		if res.status != http.StatusFound || !strings.HasPrefix(res.header.Get("Location"), "/login?expired=1&reason=session_outside_network") {
			t.Fatalf("page outside: %d %q", res.status, res.header.Get("Location"))
		}
		equal(t, "sessions", w.sessions(alice), []string{"outside_network|0", "outside_network|0"})
		found := 0
		for _, row := range w.audit() {
			if strings.HasPrefix(row, "session_outside_network|Signed out: the address 198.51.100.7 is outside the console network restriction|198.51.100.7|") {
				found++
			}
		}
		if found != 2 {
			t.Errorf("audit: %v", w.audit())
		}
	})
}
