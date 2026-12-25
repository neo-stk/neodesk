package auth_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/passkeys/passkeytest"
)

// The console behind a proxy at https://console.example.com, where a
// browser offers passkeys.
const passkeyOrigin = "https://console.example.com"

var behindProxy = setup{trustProxy: "loopback"}

func (w *world) passkeyAgent() *agent {
	return w.agent("X-Forwarded-Host", "console.example.com", "X-Forwarded-Proto", "https")
}

// options returns the "options" of an answer of the options routes.
func options(t *testing.T, what string, res answer) []byte {
	t.Helper()
	var out struct {
		Options json.RawMessage `json:"options"`
	}
	if err := json.Unmarshal([]byte(res.body), &out); res.status != http.StatusOK || err != nil || len(out.Options) == 0 {
		t.Fatalf("%s: %d %s", what, res.status, res.body)
	}
	return out.Options
}

// addPasskey adds the authenticator's passkey to the signed-in account of
// the agent and returns the answer of the registration.
func addPasskey(t *testing.T, a *agent, key *passkeytest.Authenticator, name, body string) answer {
	t.Helper()
	opts := options(t, "registration options", a.post("/api/auth/passkeys/register/options", body))
	cred, err := key.Create(opts)
	if err != nil {
		t.Fatal(err)
	}
	return a.post("/api/auth/passkeys/register", fmt.Sprintf(`{"name":%q,"credential":%s}`, name, cred))
}

// passkeyStep runs a ceremony of a sign-in route: its options, then the
// authenticator's answer.
func passkeyStep(t *testing.T, a *agent, key *passkeytest.Authenticator, optionsPath, finishPath, extra string) answer {
	t.Helper()
	body := "{}"
	if extra != "" {
		body = "{" + extra + "}"
	}
	opts := options(t, optionsPath, a.post(optionsPath, body))
	cred, err := key.Get(opts)
	if err != nil {
		t.Fatal(err)
	}
	sep := ""
	if extra != "" {
		sep = ","
	}
	return a.post(finishPath, fmt.Sprintf(`{%s%s"credential":%s}`, extra, sep, cred))
}

func setConfig(w *world, key, value string) {
	w.exec(`CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT)`)
	w.exec(`DELETE FROM server_config WHERE key = ?`, key)
	w.exec(`INSERT INTO server_config (key, value) VALUES (?, ?)`, key, value)
}

// A passkey is added on Your account with the password, signs in without
// a user name or password, and is the second factor of the password
// sign-in from then on. The first passkey brings recovery codes.
func TestPasskeySignIn(t *testing.T) {
	eachWorld(t, behindProxy, func(t *testing.T, w *world) {
		ada := w.addUser(user{name: "ada"})
		a := w.passkeyAgent()
		a.signIn("ada")
		if res := a.get("/api/auth/passkeys"); res.status != http.StatusOK ||
			!strings.Contains(res.body, `"available":true,"rp_id":"console.example.com","passkeys":[]`) ||
			!strings.Contains(res.body, `"needs_password":true`) {
			t.Fatalf("list: %d %s", res.status, res.body)
		}
		want(t, "no password", a.post("/api/auth/passkeys/register/options", `{}`), http.StatusBadRequest,
			`{"success":false,"error":"Password is required","code":"password_required"}`)
		want(t, "wrong password", a.post("/api/auth/passkeys/register/options", `{"password":"nope"}`), http.StatusBadRequest,
			`{"success":false,"error":"Current password is incorrect","code":"wrong_password"}`)

		key := passkeytest.New(passkeyOrigin)
		res := addPasskey(t, a, key, "Laptop", fmt.Sprintf(`{"password":%q}`, password))
		var added struct {
			Data struct {
				Name         string `json:"name"`
				Passwordless bool   `json:"passwordless"`
			} `json:"data"`
			RecoveryCodes []string `json:"recovery_codes"`
		}
		if err := json.Unmarshal([]byte(res.body), &added); res.status != http.StatusOK || err != nil || added.Data.Name != "Laptop" || !added.Data.Passwordless || len(added.RecoveryCodes) != 8 {
			t.Fatalf("add: %d %s", res.status, res.body)
		}
		if rows := w.audit(); len(rows) == 0 || !strings.HasPrefix(rows[len(rows)-1], "passkey_added|Passkey added: Laptop|") {
			t.Errorf("audit: %v", rows)
		}

		// Without a user name or password
		b := w.passkeyAgent()
		res = passkeyStep(t, b, key, "/api/auth/passkeys/signin/options", "/api/auth/passkeys/signin", "")
		if res.status != http.StatusOK || !strings.Contains(res.body, `"username":"ada"`) {
			t.Fatalf("passkey sign-in: %d %s", res.status, res.body)
		}
		if got := b.get("/api/auth/verify"); got.status != http.StatusOK {
			t.Errorf("signed in: %d %s", got.status, got.body)
		}
		if rows := w.audit(); !strings.HasPrefix(rows[len(rows)-1], "login|User logged in (passkey: Laptop)") {
			t.Errorf("audit: %v", rows)
		}

		// The password alone no longer signs in: the passkey is the second factor
		c := w.passkeyAgent()
		want(t, "password step", c.post("/api/auth/login", login("ada", password)), http.StatusOK,
			`{"success":true,"totp_required":true,"methods":["passkey","recovery"]}`)
		want(t, "not signed in yet", c.get("/api/auth/verify"), http.StatusUnauthorized, notSignedIn)
		res = passkeyStep(t, c, key, "/api/auth/passkeys/signin/options", "/api/auth/passkeys/signin", `"step":"second"`)
		if res.status != http.StatusOK || !strings.Contains(res.body, `"username":"ada"`) {
			t.Fatalf("second step: %d %s", res.status, res.body)
		}
		if rows := w.audit(); !strings.HasPrefix(rows[len(rows)-1], "login|User logged in (2FA: passkey)") {
			t.Errorf("audit: %v", rows)
		}

		// An admin turns the sign-in without a password off: the passkey
		// stays the second factor
		setConfig(w, "passkey_signin", "false")
		want(t, "sign-in off", w.passkeyAgent().post("/api/auth/passkeys/signin/options", `{}`), http.StatusForbidden,
			`{"success":false,"error":"Signing in with a passkey alone is turned off on this server. Sign in with your password.","code":"passkey_signin_off"}`)
		d := w.passkeyAgent()
		d.post("/api/auth/login", login("ada", password))
		if res := passkeyStep(t, d, key, "/api/auth/passkeys/signin/options", "/api/auth/passkeys/signin", `"step":"second"`); res.status != http.StatusOK {
			t.Fatalf("second step with the sign-in off: %d %s", res.status, res.body)
		}

		// Rename and remove
		var list struct {
			Data struct {
				Passkeys []struct {
					ID int64 `json:"id"`
				} `json:"passkeys"`
			} `json:"data"`
		}
		_ = json.Unmarshal([]byte(a.get("/api/auth/passkeys").body), &list)
		if len(list.Data.Passkeys) != 1 {
			t.Fatalf("list: %+v", list)
		}
		id := list.Data.Passkeys[0].ID
		if res := a.do("PATCH", fmt.Sprintf("/api/auth/passkeys/%d", id), `{"name":"Work laptop"}`, "Content-Type", "application/json", "X-CSRF-Token", a.csrf()); res.status != http.StatusOK || !strings.Contains(res.body, `"name":"Work laptop"`) {
			t.Fatalf("rename: %d %s", res.status, res.body)
		}
		other := w.addUser(user{name: "bob"})
		bob := w.passkeyAgent()
		bob.signIn("bob")
		if res := bob.do("DELETE", fmt.Sprintf("/api/auth/passkeys/%d", id), "", "X-CSRF-Token", bob.csrf()); res.status != http.StatusNotFound {
			t.Fatalf("another account removed it: %d %s", res.status, res.body)
		}
		_ = other
		// Removing it asks the password again, or a passkey in its place
		remove := func(body string) answer {
			return a.do("DELETE", fmt.Sprintf("/api/auth/passkeys/%d", id), body, "Content-Type", "application/json", "X-CSRF-Token", a.csrf())
		}
		want(t, "remove without the password", remove(""), http.StatusBadRequest,
			`{"success":false,"error":"Password is required","code":"password_required"}`)
		want(t, "remove with a wrong password", remove(`{"password":"nope"}`), http.StatusBadRequest,
			`{"success":false,"error":"Current password is incorrect","code":"wrong_password"}`)
		want(t, "remove with a made-up proof", remove(`{"code":"passkey:made-up"}`), http.StatusBadRequest,
			`{"success":false,"error":"The passkey was not accepted. Try again, or use another way to sign in.","code":"wrong_code"}`)
		if n := w.int(`SELECT COUNT(*) FROM passkey_credentials WHERE user_id = ?`, ada); n != 1 {
			t.Fatalf("a refused removal took the passkey: %d left", n)
		}
		if res := remove(fmt.Sprintf(`{"password":%q}`, password)); res.status != http.StatusOK {
			t.Fatalf("remove: %d %s", res.status, res.body)
		}
		if n := w.int(`SELECT COUNT(*) FROM passkey_credentials WHERE user_id = ?`, ada); n != 0 {
			t.Fatalf("%d left", n)
		}
		if rows := w.audit(); !strings.HasPrefix(rows[len(rows)-1], "passkey_removed|Passkey removed: Work laptop|") {
			t.Errorf("audit: %v", rows)
		}
		w.passkeyAgent().signIn("ada")
	})
}

// What does not pass at the routes: an answer used twice, an answer of
// one step sent to another, a page without HTTPS and a host name.
func TestPasskeyRouteRefusals(t *testing.T) {
	eachWorld(t, behindProxy, func(t *testing.T, w *world) {
		w.addUser(user{name: "ada"})
		a := w.passkeyAgent()
		a.signIn("ada")
		key := passkeytest.New(passkeyOrigin)
		if res := addPasskey(t, a, key, "Laptop", fmt.Sprintf(`{"password":%q}`, password)); res.status != http.StatusOK {
			t.Fatalf("add: %d %s", res.status, res.body)
		}
		const notAccepted = `{"success":false,"error":"The passkey was not accepted. Try again, or use another way to sign in.","code":"passkey_not_accepted"}`

		// A replay of an answer that signed in once
		b := w.passkeyAgent()
		opts := options(t, "options", b.post("/api/auth/passkeys/signin/options", `{}`))
		cred, _ := key.Get(opts)
		if res := b.post("/api/auth/passkeys/signin", fmt.Sprintf(`{"credential":%s}`, cred)); res.status != http.StatusOK {
			t.Fatalf("first use: %d %s", res.status, res.body)
		}
		c := w.passkeyAgent()
		c.post("/api/auth/passkeys/signin/options", `{}`)
		want(t, "replayed answer", c.post("/api/auth/passkeys/signin", fmt.Sprintf(`{"credential":%s}`, cred)), http.StatusUnauthorized, notAccepted)
		want(t, "not signed in", c.get("/api/auth/verify"), http.StatusUnauthorized, notSignedIn)

		// The same answer again on the session that started it: the ceremony is gone
		d := w.passkeyAgent()
		opts = options(t, "options", d.post("/api/auth/passkeys/signin/options", `{}`))
		cred, _ = key.Get(opts)
		d.post("/api/auth/passkeys/signin", fmt.Sprintf(`{"credential":%s}`, cred))
		want(t, "second use of a ceremony", d.post("/api/auth/passkeys/signin", fmt.Sprintf(`{"credential":%s}`, cred)), http.StatusUnauthorized, notAccepted)

		// The confirmation of a signed-in person is no sign-in
		opts = options(t, "confirm options", a.post("/api/auth/passkeys/confirm/options", `{}`))
		cred, _ = key.Get(opts)
		f := w.passkeyAgent()
		f.post("/api/auth/passkeys/signin/options", `{}`)
		want(t, "confirmation answer as a sign-in", f.post("/api/auth/passkeys/signin", fmt.Sprintf(`{"credential":%s}`, cred)), http.StatusUnauthorized, notAccepted)

		// No HTTPS or no host name: browsers offer no passkeys there
		const unavailable = `{"success":false,"error":"Passkeys need the console at a host name over HTTPS. Open it at its HTTPS address to use them.","code":"passkey_unavailable"}`
		want(t, "plain HTTP on an address", w.agent().post("/api/auth/passkeys/signin/options", `{}`), http.StatusConflict, unavailable)
		g := w.agent("X-Forwarded-Host", "console.example.com", "X-Forwarded-Proto", "http")
		want(t, "plain HTTP on a name", g.post("/api/auth/passkeys/signin/options", `{}`), http.StatusConflict, unavailable)
	})
}

// A role an admin requires a passkey of: an account without one adds one
// during its sign-in, after its password and its app's code; then the
// app's code no longer counts, and its last passkey stays.
func TestPasskeyRequiredForRole(t *testing.T) {
	eachWorld(t, behindProxy, func(t *testing.T, w *world) {
		setConfig(w, "passkey_required_roles", `["operator"]`)
		w.addUser(user{name: "olga", role: "operator", totpSecret: totpSecret, totpEnabled: true})
		a := w.passkeyAgent()
		want(t, "password step", a.post("/api/auth/login", login("olga", password)), http.StatusOK,
			`{"success":true,"totp_required":true}`)
		want(t, "app code", a.post("/api/auth/totp/verify", fmt.Sprintf(`{"code":%q}`, currentCode(t, totpSecret))), http.StatusOK,
			`{"success":true,"passkey_setup_required":true}`)
		want(t, "not signed in yet", a.get("/api/auth/verify"), http.StatusUnauthorized, notSignedIn)
		key := passkeytest.New(passkeyOrigin)
		res := addPasskey(t, a, key, "Phone", `{}`)
		if res.status != http.StatusOK || !strings.Contains(res.body, `"username":"olga"`) {
			t.Fatalf("passkey at sign-in: %d %s", res.status, res.body)
		}
		if got := a.get("/api/auth/verify"); got.status != http.StatusOK {
			t.Fatalf("signed in after adding the passkey: %d %s", got.status, got.body)
		}

		b := w.passkeyAgent()
		want(t, "next password step", b.post("/api/auth/login", login("olga", password)), http.StatusOK,
			`{"success":true,"totp_required":true,"methods":["passkey"]}`)
		want(t, "app code refused", b.post("/api/auth/totp/verify", fmt.Sprintf(`{"code":%q}`, currentCode(t, totpSecret))), http.StatusUnauthorized, invalidCode)

		var list struct {
			Data struct {
				Required bool `json:"required"`
				Passkeys []struct {
					ID int64 `json:"id"`
				} `json:"passkeys"`
			} `json:"data"`
		}
		_ = json.Unmarshal([]byte(a.get("/api/auth/passkeys").body), &list)
		if !list.Data.Required || len(list.Data.Passkeys) != 1 {
			t.Fatalf("list: %+v", list)
		}
		want(t, "last passkey", a.do("DELETE", fmt.Sprintf("/api/auth/passkeys/%d", list.Data.Passkeys[0].ID), "", "X-CSRF-Token", a.csrf()), http.StatusConflict,
			`{"success":false,"error":"Your role must sign in with a passkey, so your last one can't be removed. Add another one first.","code":"passkey_last_required"}`)

		// An account of the role without any second factor adds the passkey right after its password
		w.addUser(user{name: "otto", role: "operator"})
		c := w.passkeyAgent()
		want(t, "password step without a factor", c.post("/api/auth/login", login("otto", password)), http.StatusOK,
			`{"success":true,"passkey_setup_required":true}`)
		if res := addPasskey(t, c, passkeytest.New(passkeyOrigin), "Key", `{}`); res.status != http.StatusOK || !strings.Contains(res.body, `"recovery_codes":[`) {
			t.Fatalf("passkey at sign-in: %d %s", res.status, res.body)
		}
	})
}

// A directory account that must use a passkey adds its first one after its
// password and then signs in with it, under the name the server gives it;
// the server's answer changes nothing on the account.
func TestPasskeyOfADirectoryAccount(t *testing.T) {
	eachWorld(t, behindProxy, func(t *testing.T, w *world) {
		setConfig(w, "passkey_required_roles", `["operator"]`)
		w.api.json("GET /api/auth/sso/status", 200, `{"ldap_enabled":true,"oidc_enabled":false,"any_enabled":true}`)
		w.api.json("POST /api/auth/login", http.StatusForbidden, `{"error":"x","code":"passkey_required","username":"dora","auth_provider":"ldap"}`)
		dora := w.addUser(user{name: "dora", provider: "ldap", role: "operator"})
		a := w.passkeyAgent()
		want(t, "without a passkey", a.post("/api/auth/login", login("dora@example.org", "dir-pass")), http.StatusOK,
			`{"success":true,"passkey_setup_required":true}`)
		want(t, "not signed in yet", a.get("/api/auth/verify"), http.StatusUnauthorized, notSignedIn)
		if res := addPasskey(t, a, passkeytest.New(passkeyOrigin), "Key", `{}`); res.status != http.StatusOK || !strings.Contains(res.body, `"username":"dora"`) {
			t.Fatalf("passkey at sign-in: %d %s", res.status, res.body)
		}
		b := w.passkeyAgent()
		if res := b.post("/api/auth/login", login("dora", "dir-pass")); res.status != http.StatusOK || !strings.Contains(res.body, `"totp_required":true,"methods":["passkey"`) {
			t.Errorf("with a passkey: %d %s", res.status, res.body)
		}
		// The rule went away at this moment: nobody signs in without the
		// passkey the server asked for
		w.exec(`DELETE FROM passkey_credentials`)
		setConfig(w, "passkey_required_roles", `[]`)
		if res := w.agent().post("/api/auth/login", login("dora", "dir-pass")); res.status != http.StatusServiceUnavailable {
			t.Errorf("no passkey due here: %d %s", res.status, res.body)
		}
		if got := w.text(`SELECT role || '|' || auth_provider FROM users WHERE id = ?`, dora); got != "operator|ldap" {
			t.Errorf("the account afterwards: %s", got)
		}
		if n := w.text(`SELECT COUNT(*) FROM users`); n != "1" {
			t.Errorf("%s accounts", n)
		}
	})
}

// A confirmation with a passkey gives a proof that counts once, for its
// account, where the app's code counts: here for new recovery codes.
func TestPasskeyProof(t *testing.T) {
	eachWorld(t, behindProxy, func(t *testing.T, w *world) {
		w.addUser(user{name: "ada"})
		w.addUser(user{name: "bob"})
		a := w.passkeyAgent()
		a.signIn("ada")
		key := passkeytest.New(passkeyOrigin)
		addPasskey(t, a, key, "Laptop", fmt.Sprintf(`{"password":%q}`, password))
		b := w.passkeyAgent()
		b.signIn("bob")
		addPasskey(t, b, passkeytest.New(passkeyOrigin), "Key", fmt.Sprintf(`{"password":%q}`, password))

		proof := func() string {
			t.Helper()
			res := passkeyStep(t, a, key, "/api/auth/passkeys/confirm/options", "/api/auth/passkeys/confirm", "")
			var out struct {
				Data struct {
					Proof     string `json:"proof"`
					ExpiresIn int    `json:"expires_in_seconds"`
				} `json:"data"`
			}
			if err := json.Unmarshal([]byte(res.body), &out); res.status != http.StatusOK || err != nil || !strings.HasPrefix(out.Data.Proof, "passkey:") {
				t.Fatalf("confirm: %d %s", res.status, res.body)
			}
			// the proof's lifetime names its unit (the formats standard)
			if out.Data.ExpiresIn <= 0 {
				t.Fatalf("confirm: %s, want the proof's expires_in_seconds", res.body)
			}
			return out.Data.Proof
		}
		p := proof()
		if res := a.post("/api/auth/totp/recovery-codes", fmt.Sprintf(`{"code":%q}`, p)); res.status != http.StatusOK || !strings.Contains(res.body, `"recovery_codes":[`) {
			t.Fatalf("new codes with a proof: %d %s", res.status, res.body)
		}
		want(t, "the proof again", a.post("/api/auth/totp/recovery-codes", fmt.Sprintf(`{"code":%q}`, p)), http.StatusBadRequest, invalidCode)
		want(t, "Ada's proof for Bob", b.post("/api/auth/totp/recovery-codes", fmt.Sprintf(`{"code":%q}`, proof())), http.StatusBadRequest, invalidCode)
		want(t, "a made-up proof", a.post("/api/auth/totp/recovery-codes", `{"code":"passkey:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}`), http.StatusBadRequest, invalidCode)
		// Bob's passkey does not confirm Ada
		opts := options(t, "confirm options", a.post("/api/auth/passkeys/confirm/options", `{}`))
		var o struct {
			PublicKey struct {
				Challenge string `json:"challenge"`
			} `json:"publicKey"`
		}
		_ = json.Unmarshal(opts, &o)
		bobKey := passkeytest.New(passkeyOrigin)
		cred, _ := bobKey.Sign(o.PublicKey.Challenge, "console.example.com", passkeyOrigin)
		if res := a.post("/api/auth/passkeys/confirm", fmt.Sprintf(`{"credential":%s}`, cred)); res.status != http.StatusBadRequest || !strings.Contains(res.body, "passkey_not_accepted") {
			t.Fatalf("another key: %d %s", res.status, res.body)
		}
	})
}

// An account of single sign-on has no console password: it removes a
// passkey after a confirmation with a passkey, and a proof works once.
func TestPasskeyRemovalWithoutAPassword(t *testing.T) {
	eachWorld(t, behindProxy, func(t *testing.T, w *world) {
		// Signed in, the account turns into one of single sign-on
		sso := w.addUser(user{name: "sso"})
		a := w.passkeyAgent()
		a.signIn("sso")
		w.exec(`UPDATE users SET auth_provider = 'oidc' WHERE id = ?`, sso)
		key := passkeytest.New(passkeyOrigin)
		if res := addPasskey(t, a, key, "Laptop", `{}`); res.status != http.StatusOK {
			t.Fatalf("add: %d %s", res.status, res.body)
		}
		addPasskey(t, a, passkeytest.New(passkeyOrigin), "Key", `{}`)
		var list struct {
			Data struct {
				Passkeys []struct {
					ID int64 `json:"id"`
				} `json:"passkeys"`
			} `json:"data"`
		}
		_ = json.Unmarshal([]byte(a.get("/api/auth/passkeys").body), &list)
		if len(list.Data.Passkeys) != 2 {
			t.Fatalf("list: %+v", list)
		}
		remove := func(id int64, body string) answer {
			return a.do("DELETE", fmt.Sprintf("/api/auth/passkeys/%d", id), body, "Content-Type", "application/json", "X-CSRF-Token", a.csrf())
		}
		notAccepted := `{"success":false,"error":"The passkey was not accepted. Try again, or use another way to sign in.","code":"%s"}`
		first, second := list.Data.Passkeys[0].ID, list.Data.Passkeys[1].ID
		want(t, "without a confirmation", remove(first, ""), http.StatusBadRequest, fmt.Sprintf(notAccepted, "code_required"))
		want(t, "a password is no confirmation", remove(first, fmt.Sprintf(`{"password":%q}`, password)), http.StatusBadRequest, fmt.Sprintf(notAccepted, "code_required"))
		res := passkeyStep(t, a, key, "/api/auth/passkeys/confirm/options", "/api/auth/passkeys/confirm", "")
		var out struct {
			Data struct {
				Proof string `json:"proof"`
			} `json:"data"`
		}
		if err := json.Unmarshal([]byte(res.body), &out); res.status != http.StatusOK || err != nil {
			t.Fatalf("confirm: %d %s", res.status, res.body)
		}
		body := fmt.Sprintf(`{"code":%q}`, out.Data.Proof)
		if res := remove(first, body); res.status != http.StatusOK {
			t.Fatalf("remove with the proof: %d %s", res.status, res.body)
		}
		want(t, "the proof again", remove(second, body), http.StatusBadRequest, fmt.Sprintf(notAccepted, "wrong_code"))
		if n := w.int(`SELECT COUNT(*) FROM passkey_credentials WHERE user_id = ?`, sso); n != 1 {
			t.Fatalf("%d left, want 1", n)
		}
	})
}
