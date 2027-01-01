package authn

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/passkeys"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// The API server's answer to a password that is right for an account with
// two-factor sign-in, as a server that names no account writes it.
var goAsksSecondFactor = json.RawMessage(`{"status":200,"body":{"requires_2fa":true,"partial_token":"partial"}}`)

// TestLDAPAccountWithTOTPKeepsRoleAndProvider: when the API server asks for
// a second factor, the sign-in writes nothing to the account's row (no
// role, no provider, no hash) and the console asks for its own second
// factor of that row (BUGS.md S3, AN10).
func TestLDAPAccountWithTOTPKeepsRoleAndProvider(t *testing.T) {
	const secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	sso := map[string]json.RawMessage{
		"ldap only":     json.RawMessage(`{"status":200,"body":{"ldap_enabled":true,"oidc_enabled":false,"any_enabled":true}}`),
		"ldap and oidc": json.RawMessage(`{"status":200,"body":{"ldap_enabled":true,"oidc_enabled":true,"any_enabled":true}}`),
		"none":          json.RawMessage(`{"status":200,"body":{"ldap_enabled":false,"oidc_enabled":false,"any_enabled":false}}`),
	}
	accounts := []struct {
		name, provider, password string
	}{
		// A directory account: the API server checks every password.
		{"dir", "ldap", "directory password"},
		// A local account whose local check failed: the API server is asked
		// whether it holds a newer hash.
		{"loc", "local", "another password"},
	}
	for ssoName, status := range sso {
		for _, a := range accounts {
			t.Run(a.provider+", single sign-on "+ssoName, func(t *testing.T) {
				db := storetest.Migrated(t)
				ctx := context.Background()
				now := time.UnixMilli(1794287700123)
				s, stub, _ := testService(t, db, func(o *Options) { o.Now = func() time.Time { return now } })
				id := addUser(t, s, a.name, "the stored password", "viewer", a.provider)
				mustExec(t, db, `UPDATE users SET totp_secret = ?, totp_enabled = `+db.Pick("1", "TRUE")+` WHERE id = ?`, secret, id)
				before, _ := getUserByID(ctx, db, id)

				stub.load(&goScript{SSO: status, Login: []json.RawMessage{goAsksSecondFactor}})
				outcome, err := s.Authenticate(ctx, a.name, a.password)
				if err != nil || outcome.User == nil {
					t.Fatalf("sign-in: %+v, %v", outcome, err)
				}
				after, _ := getUserByID(ctx, db, id)
				if after.Role != before.Role || after.AuthProvider != before.AuthProvider || after.PasswordHash != before.PasswordHash {
					t.Errorf("the row changed: role %q to %q, provider %q to %q, hash changed %v",
						before.Role.String, after.Role.String, before.AuthProvider.String, after.AuthProvider.String,
						after.PasswordHash != before.PasswordHash)
				}
				if outcome.User.Role.String != "viewer" || !outcome.User.TOTPRequired {
					t.Errorf("answer: role %q, second factor due %v; want viewer and true", outcome.User.Role.String, outcome.User.TOTPRequired)
				}
				code, _ := totpCode(secret, now)
				if ok, err := s.VerifyTOTPCode(ctx, id, code); err != nil || !ok {
					t.Errorf("the code of the row's own secret: %v, %v", ok, err)
				}
			})
		}
	}
}

// A sign-in whose second factor is due belongs to the account the API
// server names, whatever was typed; it makes no account, also when the
// answer names none or one that does not exist here.
func TestSecondFactorIsAskedOfTheNamedAccount(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s, stub, _ := testService(t, db, func(o *Options) { o.Settings = Settings{AutoCreate: true} })
		alice := addUser(t, s, "alice", "pw", "operator", "ldap")
		// A directory account under the mail address, made by an older server
		addUser(t, s, "alice@old.example", "pw", "viewer", "ldap")
		addUser(t, s, "bob", "pw", "operator", "local")
		named := func(name string) json.RawMessage {
			return json.RawMessage(`{"status":200,"body":{"requires_2fa":true,"partial_token":"p","username":"` + name + `","auth_provider":"ldap"}}`)
		}
		for _, sso := range []string{ldapOn, `{"status":200,"body":{"ldap_enabled":true,"oidc_enabled":true,"any_enabled":true}}`} {
			for _, typed := range []string{"alice@example.org", "alice@old.example", "alice"} {
				stub.load(&goScript{SSO: json.RawMessage(sso), Login: []json.RawMessage{named("alice")}})
				outcome, err := s.Authenticate(ctx, typed, "pw")
				if err != nil || outcome.User == nil || outcome.User.ID.V != alice || !outcome.User.TOTPRequired {
					t.Errorf("%q: %+v, %v; want the second factor of alice", typed, outcome.User, err)
				}
			}
			for name, answer := range map[string]json.RawMessage{
				"no name": goAsksSecondFactor, "an unknown name": named("carol"), "a local account's name": named("bob"),
			} {
				stub.load(&goScript{SSO: json.RawMessage(sso), Login: []json.RawMessage{answer}})
				if outcome, err := s.Authenticate(ctx, "newcomer", "pw"); err != nil || outcome.User != nil {
					t.Errorf("%s in the answer: %+v, %v; want a refusal", name, outcome.User, err)
				}
			}
		}
		var n int
		if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM users`).Scan(&n); err != nil || n != 3 {
			t.Errorf("%d accounts afterwards, want 3: %v", n, err)
		}
	})
}

// An account whose role must use a passkey gets in with the app's code only
// until it has one. The code is a fresh one: it is right as soon as the
// role may use codes again.
func TestTheAppsCodeStopsWhereAPasskeyIsRequired(t *testing.T) {
	const secret = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		now := time.UnixMilli(1794287700123)
		s, _, _ := testService(t, db, func(o *Options) { o.Now = func() time.Time { return now } })
		mustExec(t, db, `CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT)`)
		mustExec(t, db, `INSERT INTO server_config (key, value) VALUES (?, '["operator"]')`, PasskeyRequiredRolesKey)
		id := addUser(t, s, "olga", "pw", "operator", "local")
		mustExec(t, db, `UPDATE users SET totp_secret = ?, totp_enabled = `+db.Pick("1", "TRUE")+` WHERE id = ?`, secret, id)
		verify := func() bool {
			code, err := totpCode(secret, now)
			if err != nil {
				t.Fatal(err)
			}
			ok, err := s.VerifyTOTPCode(ctx, id, code)
			if err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Minute)
			return ok
		}
		if !verify() {
			t.Error("the code is refused before the account has a passkey")
		}
		if err := passkeys.Ensure(ctx, db); err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, `INSERT INTO passkey_credentials (user_id, credential_id, rp_id, record, created_ms) VALUES (?, 'cred-olga', 'desk.example.test', '{}', 1)`, id)
		if verify() {
			t.Error("the code is accepted though the account has the passkey its role requires")
		}
		mustExec(t, db, `UPDATE server_config SET value = '[]' WHERE key = ?`, PasskeyRequiredRolesKey)
		if !verify() {
			t.Error("the code is refused though the role requires no passkey")
		}
	})
}
