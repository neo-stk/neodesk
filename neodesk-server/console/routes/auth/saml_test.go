package auth_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/saml"
	"github.com/neodeskapp/neodesk/neodesk-server/console/saml/samltest"
)

// samlWorld turns SAML on with a test identity provider that trusts this
// console.
func samlWorld(t *testing.T, w *world, signup bool) *samltest.IdP {
	t.Helper()
	idp, err := samltest.New("idp.example.com")
	if err != nil {
		t.Fatal(err)
	}
	meta, err := idp.MetadataXML()
	if err != nil {
		t.Fatal(err)
	}
	w.exec(`CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT)`)
	if err := saml.New(w.db, nil, nil).Save(context.Background(), saml.Config{
		Enabled: true, DisplayName: "Test IdP", MetadataXML: meta, AttrUsername: "uid", AttrEmail: "mail", AttrName: "cn",
		AttrGroups: "eduPersonAffiliation", DefaultRole: "viewer", GroupRoleMap: "neodesk-admins=server_admin|staff=operator",
		AllowSignup: signup,
	}); err != nil {
		t.Fatal(err)
	}
	res := w.agent().get("/api/auth/saml/metadata")
	if res.status != http.StatusOK || !strings.Contains(res.body, "AssertionConsumerService") {
		t.Fatalf("metadata: %d %s", res.status, res.body)
	}
	if err := idp.Trust([]byte(res.body)); err != nil {
		t.Fatal(err)
	}
	return idp
}

// samlSignIn starts at path, lets the identity provider answer and posts
// its response to the ACS address; it returns that answer.
func samlSignIn(t *testing.T, a *agent, idp *samltest.IdP, path string) answer {
	t.Helper()
	start := a.get(path)
	if start.status != http.StatusFound && start.status != http.StatusSeeOther {
		t.Fatalf("start: %d %s", start.status, start.body)
	}
	response := idp.Answer(start.header.Get("Location"))
	if response == "" {
		t.Fatalf("the identity provider answered nothing for %s", start.header.Get("Location"))
	}
	return a.do("POST", "/api/auth/saml/acs", url.Values{"SAMLResponse": {response}}.Encode(), "Content-Type", "application/x-www-form-urlencoded")
}

// A SAML sign-in makes the account with the mapped role and signs it in;
// the response goes to the browser that started it, once; without
// sign-up a person without an account is refused, and an account of
// another provider is never taken over.
func TestSAMLSignIn(t *testing.T) {
	eachWorld(t, setup{}, func(t *testing.T, w *world) {
		idp := samlWorld(t, w, true)
		if res := w.agent().get("/api/auth/saml/status"); !strings.Contains(res.body, `"enabled":true,"display_name":"Test IdP","password_signin":true`) {
			t.Fatalf("status: %s", res.body)
		}
		a := w.agent()
		res := samlSignIn(t, a, idp, "/api/auth/saml/login?return=/devices")
		if res.status != http.StatusFound || res.header.Get("Location") != "/devices" {
			t.Fatalf("ACS: %d %s %s", res.status, res.header.Get("Location"), res.body)
		}
		if got := a.get("/api/auth/verify"); got.status != http.StatusOK || !strings.Contains(got.body, `"username":"ada"`) {
			t.Fatalf("signed in: %d %s", got.status, got.body)
		}
		if got := w.text(`SELECT auth_provider || '|' || role || '|' || COALESCE(email, '') FROM users WHERE username = 'ada'`); got != "saml|server_admin|ada@example.com" {
			t.Errorf("account: %s", got)
		}
		if rows := w.audit(); !strings.HasPrefix(rows[len(rows)-1], "login|User logged in via SAML") {
			t.Errorf("audit: %v", rows)
		}

		// A response posted in another browser: no request started there
		b := w.agent()
		start := a.get("/api/auth/saml/login")
		response := idp.Answer(start.header.Get("Location"))
		post := func(c *agent) answer {
			return c.do("POST", "/api/auth/saml/acs", url.Values{"SAMLResponse": {response}}.Encode(), "Content-Type", "application/x-www-form-urlencoded")
		}
		if res := post(b); res.header.Get("Location") != "/login?error=saml_failed" {
			t.Errorf("another browser: %d %s", res.status, res.header.Get("Location"))
		}
		// In the right browser it works, once
		if res := post(a); res.header.Get("Location") != "/" {
			t.Errorf("own browser: %d %s", res.status, res.header.Get("Location"))
		}
		if res := post(a); res.header.Get("Location") != "/login?error=saml_failed" {
			t.Errorf("used request: %d %s", res.status, res.header.Get("Location"))
		}

		// A password sign-in of a SAML account is refused
		want(t, "password of a SAML account", w.agent().post("/api/auth/login", login("ada", password)), http.StatusUnauthorized, invalidCredentials)

		// An account of another provider with the name
		w.addUser(user{name: "bob"})
		idp.Session.UserName = "bob"
		if res := samlSignIn(t, w.agent(), idp, "/api/auth/saml/login"); res.header.Get("Location") != "/login?error=username_collision" {
			t.Errorf("collision: %s", res.header.Get("Location"))
		}
	})
}

// With a persistent NameID the account a person signed in to stays theirs
// when their name changes, and another person who gets the name is refused.
// Any other NameID leaves it at the name.
func TestSAMLFindsTheAccountOfItsPerson(t *testing.T) {
	eachWorld(t, setup{}, func(t *testing.T, w *world) {
		idp := samlWorld(t, w, true)
		signsIn := func(format, nameID, name, where, account string) {
			t.Helper()
			idp.Session.NameIDFormat, idp.Session.NameID, idp.Session.UserName = "urn:oasis:names:tc:SAML:2.0:nameid-format:"+format, nameID, name
			a := w.agent()
			if got := samlSignIn(t, a, idp, "/api/auth/saml/login").header.Get("Location"); got != where {
				t.Errorf("%s %s as %s: %s, want %s", format, nameID, name, got, where)
			}
			if got := a.get("/api/auth/verify"); account != "" && !strings.Contains(got.body, `"username":"`+account+`"`) {
				t.Errorf("%s %s as %s: %s, want %s", format, nameID, name, got.body, account)
			}
		}
		signsIn("transient", "t1", "ada", "/", "ada")
		signsIn("persistent", "p1", "ada", "/", "ada")
		signsIn("persistent", "p1", "ada.berg", "/", "ada")
		signsIn("persistent", "p2", "ada", "/login?error=sso_linked", "")
		if rows := w.audit(); !strings.HasPrefix(rows[len(rows)-1], "login_failed|Account linked to another id at the provider (SAML)") {
			t.Errorf("audit: %v", rows)
		}
		signsIn("transient", "t2", "ada", "/", "ada")
	})
}

// A console without a set address can be open at several. They are one
// console: the link of a person made at one address counts at the others.
func TestSAMLPersonAtTwoAddressesOfTheConsole(t *testing.T) {
	eachWorld(t, setup{trustProxy: "1"}, func(t *testing.T, w *world) {
		idp := samlWorld(t, w, true)
		idp.Session.NameIDFormat = "urn:oasis:names:tc:SAML:2.0:nameid-format:persistent"
		for i, step := range []struct{ host, person, where string }{
			{"one.example", "p1", "/"}, {"two.example", "p1", "/"}, {"two.example", "p2", "/login?error=sso_linked"}, {"one.example", "p2", "/login?error=sso_linked"},
		} {
			a := w.agent("X-Forwarded-Host", step.host)
			if err := idp.Trust([]byte(a.get("/api/auth/saml/metadata").body)); err != nil {
				t.Fatal(err)
			}
			idp.Session.NameID = step.person
			if got := samlSignIn(t, a, idp, "/api/auth/saml/login").header.Get("Location"); got != step.where {
				t.Errorf("%d: %s at %s: %s, want %s", i, step.person, step.host, got, step.where)
			}
		}
	})
}

// A SAML sign-in the console refuses is a failed sign-in in the audit log,
// the name masked.
func TestSAMLRefusalsAreAudited(t *testing.T) {
	eachWorld(t, setup{}, func(t *testing.T, w *world) {
		idp := samlWorld(t, w, true)
		w.addUser(user{name: "carol"})
		w.addUser(user{name: "erika", provider: "saml"})
		w.exec(`UPDATE users SET disabled = ` + w.db.Pick("1", "TRUE") + ` WHERE username = 'erika'`)
		// The map gives everyone else in these groups the desktop's role
		w.exec(`UPDATE server_config SET value = 'neodesk-admins=pro' WHERE key = 'saml.group_role_map'`)
		for _, c := range []struct{ user, location, details string }{
			{"carol", "/login?error=username_collision", "SAML username collision: c***l"},
			{"erika", "/login?error=account_disabled", "Account disabled (SAML): e***a"},
			{"paula", "/login?error=saml_failed", "Account for the desktop app only (SAML): p***a"},
		} {
			idp.Session.UserName = c.user
			if res := samlSignIn(t, w.agent(), idp, "/api/auth/saml/login"); res.header.Get("Location") != c.location {
				t.Errorf("%s: %d %s, want %s", c.user, res.status, res.header.Get("Location"), c.location)
			}
			rows := w.audit()
			if len(rows) == 0 || !strings.HasPrefix(rows[len(rows)-1], "login_failed|"+c.details+"; ip=") {
				t.Errorf("%s: audit %v, want login_failed with %q", c.user, rows, c.details)
			}
		}
	})
}

func TestSAMLWithoutSignUp(t *testing.T) {
	eachWorld(t, setup{}, func(t *testing.T, w *world) {
		idp := samlWorld(t, w, false)
		if res := samlSignIn(t, w.agent(), idp, "/api/auth/saml/login"); res.header.Get("Location") != "/login?error=saml_no_account" {
			t.Fatalf("no account: %s", res.header.Get("Location"))
		}
		if n := w.int(`SELECT COUNT(*) FROM users WHERE username = 'ada'`); n != 0 {
			t.Fatal("an account was made without sign-up")
		}
	})
}

// An administrator's test shows the attributes and signs nobody in; it
// lets a super admin turn password sign-in off, which refuses every
// password sign-in and leaves SAML; a server admin may not.
func TestSAMLTestAndPasswordSignInOff(t *testing.T) {
	eachWorld(t, setup{}, func(t *testing.T, w *world) {
		idp := samlWorld(t, w, true)
		w.addUser(user{name: "root", role: "super_admin"})
		w.addUser(user{name: "sam", role: "server_admin"})
		root := w.agent()
		root.signIn("root")

		put := func(a *agent, body string) answer {
			return a.do("PUT", "/api/settings/password-signin", body, "Content-Type", "application/json", "X-CSRF-Token", a.csrf())
		}
		// On while it is on: nothing to write down
		if res := put(root, `{"off":false}`); res.status != http.StatusOK || strings.Contains(strings.Join(w.audit(), "\n"), "password_signin_on|") {
			t.Fatalf("on while on: %d %s %v", res.status, res.body, w.audit())
		}
		if res := put(root, `{"off":true}`); res.status != http.StatusConflict || !strings.Contains(res.body, "password_signin_no_test") {
			t.Fatalf("off before a test: %d %s", res.status, res.body)
		}
		res := samlSignIn(t, root, idp, "/api/auth/saml/test")
		if res.header.Get("Location") != "/settings?tab=sso#saml-test" {
			t.Fatalf("test ACS: %s", res.header.Get("Location"))
		}
		if n := w.int(`SELECT COUNT(*) FROM users WHERE username = 'ada'`); n != 0 {
			t.Fatal("the test made an account")
		}
		if got := root.get("/api/settings/saml/test"); !strings.Contains(got.body, `"ok":true`) || !strings.Contains(got.body, `"username":"ada"`) || !strings.Contains(got.body, `"eduPersonAffiliation":["staff","neodesk-admins"]`) {
			t.Fatalf("test result: %s", got.body)
		}
		if got := root.get("/api/auth/verify"); !strings.Contains(got.body, `"username":"root"`) {
			t.Fatalf("the test changed who is signed in: %s", got.body)
		}

		sam := w.agent()
		sam.signIn("sam")
		if res := put(sam, `{"off":true}`); res.status != http.StatusConflict || !strings.Contains(res.body, "password_signin_role") {
			t.Fatalf("a server admin turned it off: %d %s", res.status, res.body)
		}
		if res := put(root, `{"off":true}`); res.status != http.StatusOK {
			t.Fatalf("off: %d %s", res.status, res.body)
		}
		want(t, "password sign-in while off", w.agent().post("/api/auth/login", login("sam", password)), http.StatusForbidden,
			`{"success":false,"error":"Password sign-in is turned off on this server. Sign in with single sign-on or a passkey.","code":"password_signin_off"}`)
		if res := w.agent().get("/api/auth/saml/status"); !strings.Contains(res.body, `"password_signin":false`) {
			t.Errorf("status while off: %s", res.body)
		}
		if res := samlSignIn(t, w.agent(), idp, "/api/auth/saml/login"); res.header.Get("Location") != "/" {
			t.Errorf("SAML while password sign-in is off: %s", res.header.Get("Location"))
		}
		if res := put(sam, `{"off":false}`); res.status != http.StatusOK {
			t.Fatalf("back on: %d %s", res.status, res.body)
		}
		w.agent().signIn("sam")
		rows := strings.Join(w.audit(), "\n")
		for _, a := range []string{"saml_test|", "password_signin_off|", "password_signin_on|"} {
			if !strings.Contains(rows, a) {
				t.Errorf("no %s entry in %s", a, rows)
			}
		}
	})
}

// The SAML settings say where the console's addresses come from: the
// Console address of Single sign-on before the server's configuration,
// that before the request; and they give the configured address, so the
// panel can warn when the Console address differs from it (#692).
func TestSAMLSettingsSayWhereTheAddressesComeFrom(t *testing.T) {
	type settings struct {
		Console struct {
			EntityID string `json:"entity_id"`
		} `json:"console"`
		ConsoleURL  string `json:"console_url"`
		ConsoleFrom string `json:"console_from"`
		PublicURL   string `json:"public_url"`
		PublicFrom  string `json:"public_from"`
	}
	read := func(t *testing.T, w *world) settings {
		t.Helper()
		w.exec(`CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT)`)
		w.addUser(user{name: "root", role: "super_admin"})
		root := w.agent()
		root.signIn("root")
		res := root.get("/api/settings/saml")
		var got struct{ Data settings }
		if err := json.Unmarshal([]byte(res.body), &got); err != nil || res.status != http.StatusOK {
			t.Fatalf("settings: %d %s", res.status, res.body)
		}
		return got.Data
	}
	t.Run("console address first", func(t *testing.T) {
		w := newWorld(t, nil, setup{env: map[string]string{"PANEL_PUBLIC_URL": "https://desk.example.com/"}})
		setConfig(w, "oidc.panel_url", "http://10.10.10.74:5000/")
		got := read(t, w)
		if got.ConsoleFrom != "oidc_panel_url" || got.ConsoleURL != "http://10.10.10.74:5000" || got.Console.EntityID != "http://10.10.10.74:5000/api/auth/saml/metadata" ||
			got.PublicURL != "https://desk.example.com" || got.PublicFrom != "PANEL_PUBLIC_URL" {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("the server's configuration", func(t *testing.T) {
		got := read(t, newWorld(t, nil, setup{env: map[string]string{"PUBLIC_URL": "https://desk.example.com"}}))
		if got.ConsoleFrom != "PUBLIC_URL" || got.Console.EntityID != "https://desk.example.com/api/auth/saml/metadata" ||
			got.PublicURL != "https://desk.example.com" || got.PublicFrom != "PUBLIC_URL" {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("the request", func(t *testing.T) {
		got := read(t, newWorld(t, nil, setup{}))
		if got.ConsoleFrom != "request" || got.PublicURL != "" || got.PublicFrom != "" {
			t.Fatalf("got %+v", got)
		}
	})
}
