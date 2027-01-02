package rustdeskapi_test

import (
	"context"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// With two-factor sign-in mandatory, the client sign-in refuses a local
// account that has none yet, with a clear answer and no token (A153).
func TestClientSignInWhileTheSetUpIsDue(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db, Env: map[string]string{"RATE_LIMIT_MAX": "1000", "LOGIN_RATE_LIMIT_MAX": "1000"}})
		hash, err := w.Server.Deps().Authn.HashPassword(context.Background(), "A153-Test-1!x")
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, `CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT)`)
		mustExec(t, db, `INSERT INTO server_config (key, value) VALUES ('require_two_factor', 'true')`)
		mustExec(t, db, `UPDATE users SET password_hash = ? WHERE id = 6`, hash)
		got := w.SignedOut().Do("POST", "/api/login", `{"username":"e2e_viewer","password":"A153-Test-1!x","id":"900400003"}`)
		if got.Status != 403 || got.Body != `{"error":"Two-factor sign-in is required for this account. Sign in to the web console once to set it up.","code":"totp_setup_required"}` {
			t.Errorf("client sign-in: %d %s", got.Status, got.Body)
		}
	})
}

// The client's password sign-in can't ask for a passkey: an account whose
// only second factor is a passkey, or whose role must use one, is refused
// with the answer that names the web console, and gets no token. The
// app's code still works for an account that has it and no passkey rule.
func TestClientSignInOfPasskeyAccounts(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := routetest.New(t, routetest.Options{DB: db, Env: map[string]string{"RATE_LIMIT_MAX": "1000", "LOGIN_RATE_LIMIT_MAX": "1000"}})
		ctx := context.Background()
		hash, err := w.Server.Deps().Authn.HashPassword(ctx, "Passkey-Test-1!x")
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, `UPDATE users SET password_hash = ? WHERE id = 6`, hash)
		const due = `{"error":"This account signs in with a passkey or security key. Sign in through the web console instead (Sign in with NeoDesk in the desktop app).","code":"passkey_required"}`
		signIn := func() (int, string) {
			got := w.SignedOut().Do("POST", "/api/login", `{"username":"e2e_viewer","password":"Passkey-Test-1!x","id":"900400003"}`)
			return got.Status, got.Body
		}
		if status, body := signIn(); status != 200 {
			t.Fatalf("before any passkey: %d %s", status, body)
		}
		mustExec(t, db, `INSERT INTO passkey_credentials (user_id, credential_id, rp_id, name, record, passwordless, created_ms) VALUES (6, 'cred-6', 'console.example.com', 'Key', '{}', 1, 1)`)
		if status, body := signIn(); status != 403 || body != due {
			t.Errorf("passkey as the only second factor: %d %s", status, body)
		}
		mustExec(t, db, `DELETE FROM passkey_credentials`)
		mustExec(t, db, `CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT)`)
		mustExec(t, db, `INSERT INTO server_config (key, value) VALUES ('passkey_required_roles', '["viewer"]')`)
		if status, body := signIn(); status != 403 || body != due {
			t.Errorf("a role that must add a passkey: %d %s", status, body)
		}
	})
}
