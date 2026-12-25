package api

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// TestMandatoryTwoFactorAtTheAPI: with two-factor sign-in mandatory, the
// API's sign-in and the desktop client's refuse a local account that has
// none yet, with a clear answer and no token, since they have no step for
// the set-up. An account that has it and a directory account are not
// refused for it (A153).
func TestMandatoryTwoFactorAtTheAPI(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetJWTManager(auth.NewJWTManager("required-2fa-test-secret", time.Hour))
	if err := database.CreateUser(&db.User{Username: "sam", PasswordHash: mustHash(t, "sam-pass-1"), Role: auth.RoleOperator}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateUser(&db.User{Username: "tia", PasswordHash: mustHash(t, "tia-pass-1"), Role: auth.RoleOperator,
		TOTPSecret: auth.GenerateTOTPSecret(), TOTPEnabled: true}); err != nil {
		t.Fatal(err)
	}
	const due = `{"code":"totp_setup_required","error":"Two-factor sign-in is required for this account. Sign in to the web console once to set it up."}`
	if status, body := listenerCall(t, srv, http.MethodPost, "/api/auth/login", `{"username":"sam","password":"sam-pass-1"}`, nil); status != http.StatusOK {
		t.Fatalf("switch off: %d %s", status, body)
	}
	if err := database.SetConfig(configRequireTwoFactor, "true"); err != nil {
		t.Fatal(err)
	}
	if status, body := listenerCall(t, srv, http.MethodPost, "/api/auth/login", `{"username":"sam","password":"sam-pass-1"}`, nil); status != http.StatusForbidden || body != due {
		t.Errorf("API sign-in: %d %s", status, body)
	}
	if status, body := listenerCall(t, srv, http.MethodPost, "/api/login", `{"username":"sam","password":"sam-pass-1","id":"DEVSAM1","uuid":"uuid-sam"}`, nil); status != http.StatusForbidden || body != due {
		t.Errorf("client sign-in: %d %s", status, body)
	}
	if status, body := listenerCall(t, srv, http.MethodPost, "/api/auth/login", `{"username":"tia","password":"tia-pass-1"}`, nil); status != http.StatusOK {
		t.Errorf("account with two-factor sign-in: %d %s", status, body)
	}
	if due, err := srv.twoFactorSetupDue(&db.User{Username: "dir", AuthProvider: db.AuthProviderLDAP}); err != nil || due {
		t.Error("a directory account is held to the switch")
	}
}

// TestMandatoryTwoFactorLeavesProAccounts: a Pro license account signs in
// only through this API and the desktop client; the web console, where
// two-factor sign-in is set up, refuses it. The switch leaves it alone, as
// it leaves directory and single sign-on accounts to their provider, so it
// is not locked out (BUGS L222).
func TestMandatoryTwoFactorLeavesProAccounts(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetJWTManager(auth.NewJWTManager("required-2fa-pro-test-secret", time.Hour))
	if err := database.CreateUser(&db.User{Username: "lic", PasswordHash: mustHash(t, "lic-pass-1"), Role: auth.RolePro}); err != nil {
		t.Fatal(err)
	}
	if err := database.SetConfig(configRequireTwoFactor, "true"); err != nil {
		t.Fatal(err)
	}
	if status, body := listenerCall(t, srv, http.MethodPost, "/api/auth/login", `{"username":"lic","password":"lic-pass-1"}`, nil); status != http.StatusOK {
		t.Errorf("API sign-in of the Pro account: %d %s", status, body)
	}
	if status, body := listenerCall(t, srv, http.MethodPost, "/api/login", `{"username":"lic","password":"lic-pass-1","id":"DEVLIC1","uuid":"uuid-lic"}`, nil); status != http.StatusOK {
		t.Errorf("client sign-in of the Pro account: %d %s", status, body)
	}
}

// rulesDB is a database whose accounts have the sign-in rules of rules,
// as the web console's table would give them.
type rulesDB struct {
	db.Database
	rules map[string]db.AccountSignInRules
}

func (r rulesDB) AccountSignInRules(userID int64) (db.AccountSignInRules, error) {
	users, err := r.ListUsers()
	if err != nil {
		return db.AccountSignInRules{}, err
	}
	for _, u := range users {
		if u.ID == userID {
			return r.rules[u.Username], nil
		}
	}
	return db.AccountSignInRules{}, nil
}

// TestAccountRulesAtTheAPI: an account the web console's admin required a
// new password of, or two-factor sign-in of, cannot sign in through the
// API or the desktop client until it did that in the web console: the
// answer says so with its own code and carries no token. A directory
// account is left to its directory.
func TestAccountRulesAtTheAPI(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetJWTManager(auth.NewJWTManager("account-rules-test-secret", time.Hour))
	for _, name := range []string{"pat", "quin", "ron"} {
		if err := database.CreateUser(&db.User{Username: name, PasswordHash: mustHash(t, name+"-pass-1"), Role: auth.RoleOperator}); err != nil {
			t.Fatal(err)
		}
	}
	srv.db = rulesDB{Database: database, rules: map[string]db.AccountSignInRules{
		"pat":  {MustChangePassword: true},
		"quin": {TwoFactorRequired: true},
	}}
	const change = `{"code":"password_change_required","error":"This account must choose a new password. Sign in to the web console once to set it."}`
	const setup = `{"code":"totp_setup_required","error":"Two-factor sign-in is required for this account. Sign in to the web console once to set it up."}`
	for _, c := range []struct{ name, want string }{{"pat", change}, {"quin", setup}} {
		if status, body := listenerCall(t, srv, http.MethodPost, "/api/auth/login", `{"username":"`+c.name+`","password":"`+c.name+`-pass-1"}`, nil); status != http.StatusForbidden || body != c.want {
			t.Errorf("API sign-in of %s: %d %s", c.name, status, body)
		}
		if status, body := listenerCall(t, srv, http.MethodPost, "/api/login", `{"username":"`+c.name+`","password":"`+c.name+`-pass-1","id":"DEV`+c.name+`1","uuid":"uuid-`+c.name+`"}`, nil); status != http.StatusForbidden || body != c.want {
			t.Errorf("client sign-in of %s: %d %s", c.name, status, body)
		}
	}
	if status, body := listenerCall(t, srv, http.MethodPost, "/api/auth/login", `{"username":"ron","password":"ron-pass-1"}`, nil); status != http.StatusOK {
		t.Errorf("an account without rules: %d %s", status, body)
	}
	if due, err := srv.passwordChangeDue(&db.User{Username: "pat", AuthProvider: db.AuthProviderLDAP}); err != nil || due {
		t.Error("a directory account is held to the rule")
	}
}

// TestPasskeyAccountsAtTheAPI: an account whose only second factor is a
// passkey, or whose role must use one, can't sign in through the API or
// the desktop client's password sign-in, which can't ask for a passkey:
// the answer names the web console (Sign in with NeoDesk). An account
// with the app's code as well signs in with it as before; required
// two-factor sign-in counts a passkey as the account's second factor.
func TestPasskeyAccountsAtTheAPI(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetJWTManager(auth.NewJWTManager("passkey-rules-test-secret", time.Hour))
	for _, name := range []string{"pia", "otto", "ron"} {
		role := auth.RoleViewer
		if name == "otto" {
			role = auth.RoleOperator
		}
		if err := database.CreateUser(&db.User{Username: name, PasswordHash: mustHash(t, name+"-pass-1"), Role: role}); err != nil {
			t.Fatal(err)
		}
	}
	srv.db = rulesDB{Database: database, rules: map[string]db.AccountSignInRules{
		"pia": {Passkeys: 1},
		// A passkey is the second factor where two-factor sign-in is required
		"ron": {Passkeys: 1, TwoFactorRequired: false},
	}}
	// The answer names the account the passkey is asked of
	due := func(name string) string {
		return `{"auth_provider":"local","code":"passkey_required","error":"This account signs in with a passkey or security key. Sign in through the web console instead (Sign in with NeoDesk in the desktop app).","username":"` + name + `"}`
	}
	check := func(name string, wantStatus int, want string) {
		t.Helper()
		status, body := listenerCall(t, srv, http.MethodPost, "/api/auth/login", `{"username":"`+name+`","password":"`+name+`-pass-1"}`, nil)
		if status != wantStatus || (want != "" && body != want) {
			t.Errorf("API sign-in of %s: %d %s", name, status, body)
		}
		status, body = listenerCall(t, srv, http.MethodPost, "/api/login", `{"username":"`+name+`","password":"`+name+`-pass-1","id":"DEV`+name+`1","uuid":"uuid-`+name+`"}`, nil)
		if status != wantStatus || (want != "" && body != want) {
			t.Errorf("client sign-in of %s: %d %s", name, status, body)
		}
	}
	check("pia", http.StatusForbidden, due("pia"))
	check("otto", http.StatusOK, "")
	if err := database.SetConfig(configPasskeyRoles, `["operator"]`); err != nil {
		t.Fatal(err)
	}
	check("otto", http.StatusForbidden, due("otto"))
	if err := database.SetConfig(configRequireTwoFactor, "true"); err != nil {
		t.Fatal(err)
	}
	if due, err := srv.twoFactorSetupDue(&db.User{ID: mustUserID(t, database, "ron"), Username: "ron", Role: auth.RoleViewer}); err != nil || due {
		t.Error("an account with a passkey must set up the app where two-factor sign-in is required")
	}
}

// unreadRulesDB is a database that fails to give one thing a sign-in must
// follow: the account's rules, or the setting named config.
type unreadRulesDB struct {
	db.Database
	rules  bool
	config string
}

func (u unreadRulesDB) AccountSignInRules(id int64) (db.AccountSignInRules, error) {
	if u.rules {
		return db.AccountSignInRules{}, errors.New("database is locked")
	}
	return u.Database.AccountSignInRules(id)
}

func (u unreadRulesDB) GetConfig(key string) (string, error) {
	if key == u.config {
		return "", errors.New("database is locked")
	}
	return u.Database.GetConfig(key)
}

// Nobody signs in with a password while the server can't read a rule the
// sign-in must follow; it works again as soon as the rules can be read.
func TestSignInWaitsForItsRules(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetJWTManager(auth.NewJWTManager("unread-rules-test-secret", time.Hour))
	// Every client sign-in counts against its limit; not what this is about
	srv.loginLimiter = nil
	if err := database.CreateUser(&db.User{Username: "uma", PasswordHash: mustHash(t, "uma-pass-1"), Role: auth.RoleOperator}); err != nil {
		t.Fatal(err)
	}
	uma, err := database.GetUser("uma")
	if err != nil {
		t.Fatal(err)
	}
	signIns := map[string]string{
		"/api/auth/login": `{"username":"uma","password":"uma-pass-1"}`,
		"/api/login":      `{"username":"uma","password":"uma-pass-1","id":"DEVUMA1","uuid":"uuid-uma"}`,
	}
	for name, broken := range map[string]unreadRulesDB{
		"account rules":     {Database: database, rules: true},
		"two-factor switch": {Database: database, config: configRequireTwoFactor},
		"passkey roles":     {Database: database, config: configPasskeyRoles},
		"password switch":   {Database: database, config: configPasswordSignInOff},
	} {
		srv.db = broken
		for path, body := range signIns {
			if status, answer := listenerCall(t, srv, http.MethodPost, path, body, nil); status != http.StatusServiceUnavailable || !strings.Contains(answer, signInRulesUnreadCode) {
				t.Errorf("%s unread, %s: %d %s", name, path, status, answer)
			}
		}
	}
	srv.db = unreadRulesDB{Database: database, rules: true}
	if refuse, err := srv.consoleLoginRefusal(uma); err == nil {
		t.Errorf("sign-in through the console with unread rules: %v", refuse)
	}
	srv.db = database
	for path, body := range signIns {
		if status, answer := listenerCall(t, srv, http.MethodPost, path, body, nil); status != http.StatusOK {
			t.Errorf("rules read again, %s: %d %s", path, status, answer)
		}
	}
}

func mustUserID(t *testing.T, database db.Database, name string) int64 {
	t.Helper()
	u, err := database.GetUser(name)
	if err != nil || u == nil {
		t.Fatalf("user %s: %v", name, err)
	}
	return u.ID
}
