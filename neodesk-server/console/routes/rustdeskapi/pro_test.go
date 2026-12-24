package rustdeskapi_test

import (
	"context"
	"encoding/json"
	"regexp"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

const proSignIn = `{"username":"e2e_pro","password":"Pro-Test-1!x","id":"900400008","uuid":"u-8"}`

// proWorld is a console whose pro account (id 8) has a password.
func proWorld(t *testing.T, db *store.DB) *routetest.World {
	t.Helper()
	w := routetest.New(t, routetest.Options{DB: db, Env: map[string]string{"RATE_LIMIT_MAX": "100000", "LOGIN_RATE_LIMIT_MAX": "1000"}})
	hash, err := w.Server.Deps().Authn.HashPassword(context.Background(), "Pro-Test-1!x")
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `UPDATE users SET password_hash = ? WHERE id = 8`, hash)
	return w
}

// A pro account signs in to the client API, as on the signal server's port,
// and still not to the console. The rules that make an account set up a
// second factor in the console leave it out; a password it must change, its
// second factor, a disabled account, password sign-in switched off and the
// lockout count (#1369).
func TestAProAccountSignsInToTheClientAPIOnly(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := proWorld(t, db)
		check := func(what, path, body string, status int, pattern string) string {
			t.Helper()
			got := w.SignedOut().Do("POST", path, body)
			if got.Status != status || !regexp.MustCompile(pattern).MatchString(got.Body) {
				t.Errorf("%s: %d %s, want %d %s", what, got.Status, got.Body, status, pattern)
			}
			return got.Body
		}
		const token = `^{"type":"access_token","access_token":"[0-9a-f]{64}","user":{"name":"e2e_pro",.*"is_admin":false}}$`
		mustExec(t, db, `CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT)`)

		check("the client API", "/api/login", proSignIn, 200, token)
		check("the console", "/api/auth/login", proSignIn, 403, `pro_only_account|desktop client only`)
		check("a wrong password", "/api/login", `{"username":"e2e_pro","password":"wrong"}`, 401, `Invalid credentials`)

		mustExec(t, db, `INSERT INTO server_config (key, value) VALUES ('require_two_factor', 'true'), ('passkey_required_roles', '["pro"]')`)
		check("a second factor to set up in the console", "/api/login", proSignIn, 200, token)
		mustExec(t, db, `DELETE FROM server_config`)

		mustExec(t, db, `INSERT INTO server_config (key, value) VALUES ('password_signin_off', 'true')`)
		check("password sign-in switched off", "/api/login", proSignIn, 403, `"password_signin_off"`)
		mustExec(t, db, `DELETE FROM server_config`)

		mustExec(t, db, `INSERT INTO account_security (user_id, must_change_password) VALUES (8, 1)`)
		check("a password to change", "/api/login", proSignIn, 403, `"password_change_required"`)
		mustExec(t, db, `DELETE FROM account_security`)

		mustExec(t, db, `UPDATE users SET totp_enabled = `+db.Pick("1", "TRUE")+`, totp_secret = ? WHERE id = 8`, totpSecret)
		var due struct{ Secret string }
		if err := json.Unmarshal([]byte(check("its second factor", "/api/login", proSignIn, 200, `^{"type":"email_check",`)), &due); err != nil || due.Secret == "" {
			t.Fatalf("no secret for the second step: %v", err)
		}
		check("a wrong code", "/api/login", `{"tfaCode":"`+wrongCode(t, totpSecret)+`","secret":"`+due.Secret+`"}`, 401, `Invalid verification code`)
		check("the right code", "/api/login", `{"tfaCode":"`+currentCode(t, totpSecret)+`","secret":"`+due.Secret+`"}`, 200, token)
		mustExec(t, db, `UPDATE users SET totp_enabled = `+db.Pick("0", "FALSE")+`, totp_secret = NULL WHERE id = 8`)

		mustExec(t, db, `UPDATE users SET disabled = `+db.Pick("1", "TRUE")+` WHERE id = 8`)
		check("a disabled account", "/api/login", proSignIn, 403, `"account_disabled"`)
		mustExec(t, db, `UPDATE users SET disabled = `+db.Pick("0", "FALSE")+` WHERE id = 8`)

		for range 10 {
			w.SignedOut().Do("POST", "/api/login", `{"username":"e2e_pro","password":"wrong"}`)
		}
		check("a locked account", "/api/login", proSignIn, 429, `temporarily locked`)
	})
}

// The token of a pro account opens no page and no API of the console: on
// every route of the console's own table it gets what a request without a
// session gets. The client API is a table of its own (Early).
func TestAProTokenOpensNothingOfTheConsole(t *testing.T) {
	w := proWorld(t, storetest.Migrated(t))
	var signedIn struct {
		Token string `json:"access_token"`
	}
	if got := w.SignedOut().Do("POST", "/api/login", proSignIn); json.Unmarshal([]byte(got.Body), &signedIn) != nil || signedIn.Token == "" {
		t.Fatalf("sign-in: %d %s", got.Status, got.Body)
	}
	early := map[string]bool{}
	for _, r := range w.Server.Early().Routes() {
		early[r.Path] = true
	}
	param := regexp.MustCompile(`\{[^}]*\}`)
	asked := 0
	for _, r := range w.Server.Router().Routes() {
		if early[r.Path] {
			continue
		}
		method, body := r.Method, ""
		if method == "" {
			method = "GET"
		}
		if method != "GET" && method != "HEAD" {
			body = "{}"
		}
		path := param.ReplaceAllString(r.Path, "1")
		without := w.SignedOut().Do(method, path, body)
		with := w.SignedOut().Do(method, path, body, "Authorization", "Bearer "+signedIn.Token)
		if with.Status != without.Status {
			t.Errorf("%s %s: %d with the token, %d without: %.120s", method, path, with.Status, without.Status, with.Body)
		}
		asked++
	}
	if asked < 500 {
		t.Errorf("only %d routes asked", asked)
	}
	if got := w.SignedOut().Do("GET", "/api/currentUser", "", "Authorization", "Bearer "+signedIn.Token); got.Status != 200 {
		t.Errorf("the token itself: %d %s", got.Status, got.Body)
	}
}
