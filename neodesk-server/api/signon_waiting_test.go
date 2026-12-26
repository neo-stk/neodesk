package api

import (
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// The server counts the accounts without a confirmed address while its
// provider sends no user names, and says so in its log.
func TestSignOnWaitingFollowsTheProvider(t *testing.T) {
	eachSignOnServer(t, func(t *testing.T, srv *Server, add func(name, provider, address string) int64) {
		if err := srv.db.SetConfig("oidc.enabled", "true"); err != nil {
			t.Fatal(err)
		}
		anna := add("anna", db.AuthProviderOIDC, "")
		add("bert", db.AuthProviderSCIM, "")
		add("cleo", db.AuthProviderOIDC, "cleo@one.example")
		add("dora", db.AuthProviderLocal, "")
		if err := srv.db.SetUserDisabled(add("emil", db.AuthProviderOIDC, ""), true); err != nil {
			t.Fatal(err)
		}
		count := func(when string, want int, line string) {
			t.Helper()
			waiting, err := db.SignOnWaiting(srv.db)
			if err != nil || len(waiting) != want {
				t.Errorf("%s: %d accounts, %v, want %d", when, len(waiting), err, want)
			}
			if logged := captureLog(t, srv.LogSignOnWaiting); (line == "") != (logged == "") || !strings.Contains(logged, line) {
				t.Errorf("%s: the log says %q, want %q", when, logged, line)
			}
		}
		withName := &auth.OIDCResult{Username: "cleo", Email: "cleo@one.example", EmailVerified: true}

		count("before a sign-on", 0, "")
		srv.ensureOIDCUser(withName, signupOff)
		count("after a sign-on with a name", 0, "")
		srv.ensureOIDCUser(byAddress("anna", "anna@one.example"), signupOff)
		count("after a sign-on without a name", 2, "2 accounts need an email address")
		if logged := captureLog(t, srv.LogSignOnWaiting); !strings.Contains(logged, `"neodesk-server signon-address --domain DOMAIN --dry-run"`) {
			t.Errorf("the log names no way to enter the addresses: %q", logged)
		}
		if err := srv.db.StoreSignOn(anna, "anna@one.example", true, ""); err != nil {
			t.Fatal(err)
		}
		count("with an address entered", 1, "1 account needs an email address")
		if err := srv.db.SetConfig("oidc.enabled", "false"); err != nil {
			t.Fatal(err)
		}
		count("with single sign-on off", 0, "")
		if err := srv.db.SetConfig("oidc.enabled", "true"); err != nil {
			t.Fatal(err)
		}
		srv.ensureOIDCUser(withName, signupOff)
		count("after a name again", 0, "")
	})
}
