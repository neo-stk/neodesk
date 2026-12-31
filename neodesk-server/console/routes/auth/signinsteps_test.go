package auth_test

import (
	"strings"
	"testing"
)

// A single sign-on the console refuses after the provider let it through
// is an audit entry, so it reaches the audit log's forwarding. The password
// step before a second factor is in TestSecondFactor.
func TestSignInStepsAreAudited(t *testing.T) {
	eachWorld(t, setup{}, func(t *testing.T, w *world) {
		w.addUser(user{name: "carol", role: "operator", provider: "ldap"})
		w.api.json("POST /api/auth/oidc/exchange", 200, `{"token":"t","username":"carol","role":"viewer"}`)
		w.agent().holdsCode("c").get("/api/auth/oidc/session?code=c")
		w.api.json("POST /api/auth/oidc/exchange", 200, `{"username":"x"}`)
		w.agent().holdsCode("c").get("/api/auth/oidc/session?code=c")
		rows := w.audit()
		if len(rows) != 2 || rows[0] != "login_failed|OIDC username collision: c***l; ip=127.0.0.1|127.0.0.1|0" ||
			!strings.HasPrefix(rows[1], "login_failed|OIDC sign-in refused: the code was not accepted; ip=127.0.0.1|") {
			t.Fatalf("audit after refused single sign-ons: %q", rows)
		}
	})
}
