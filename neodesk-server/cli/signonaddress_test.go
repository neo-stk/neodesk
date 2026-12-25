package cli

import (
	"bytes"
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// signon-address enters and prints the address of a single sign-on account,
// on both databases, with the console's tables and without them.
func TestSignOnAddress(t *testing.T) {
	serverOnly := func(t *testing.T, dsn string) {
		database, err := db.Open(dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer database.Close()
		if err := database.Migrate(); err != nil {
			t.Fatal(err)
		}
	}
	for name, schema := range map[string]func(*testing.T, string){"with the console": startServerSchema, "without it": serverOnly} {
		console := name == "with the console"
		t.Run("SQLite "+name, func(t *testing.T) {
			root := t.TempDir()
			file := filepath.Join(root, "db_v2.sqlite3")
			schema(t, file)
			users, err := sql.Open("sqlite", "file:"+file)
			if err != nil {
				t.Fatal(err)
			}
			defer users.Close()
			checkSignOnAddress(t, users, false, console, root, map[string]string{"DB_PATH": file, "CONSOLE_DIR": root})
		})
		t.Run("PostgreSQL "+name, func(t *testing.T) {
			dsn := os.Getenv(storetest.PostgresEnv)
			if dsn == "" {
				t.Skipf("no %s", storetest.PostgresEnv)
			}
			root := t.TempDir()
			pgDSN, _, drop := freshSchema(t, dsn, "nd_signon_address")
			defer drop()
			schema(t, pgDSN)
			cfg, err := pgx.ParseConfig(pgDSN)
			if err != nil {
				t.Fatal(err)
			}
			users := stdlib.OpenDB(*cfg)
			defer users.Close()
			checkSignOnAddress(t, users, true, console, root, map[string]string{"DATABASE_URL": pgDSN, "CONSOLE_DIR": root})
		})
	}
}

func checkSignOnAddress(t *testing.T, users *sql.DB, postgres, console bool, cwd string, env map[string]string) {
	t.Helper()
	run := func(args ...string) (int, string) {
		var out bytes.Buffer
		status := signOnAddress(args, Env{Stdout: &out, Stderr: &out, Getenv: func(k string) string { return env[k] }},
			resetOptions{exists: func(p string) bool { _, err := os.Stat(p); return err == nil }, cwd: cwd})
		return status, out.String()
	}
	for name, provider := range map[string]string{"anna": "oidc", "bert": "scim", "carl": "local", "dora": "ldap", "emil": "saml"} {
		if _, err := users.Exec(`INSERT INTO users (username, password_hash, role, auth_provider) VALUES ('` + name + `', 'x', 'viewer', '` + provider + `')`); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []struct {
		args   []string
		status int
		out    string
	}{
		{nil, 1, signOnAddressUsage},
		{[]string{"--help"}, 1, signOnAddressUsage},
		{[]string{"anna"}, 0, "anna has no confirmed email address"},
		{[]string{"nobody", "anna@one.example"}, 1, "There is no account nobody"},
		{[]string{"carl", "carl@one.example"}, 1, "carl is no account of OpenID Connect or SCIM"},
		{[]string{"dora", "dora@one.example"}, 1, "dora is no account of OpenID Connect or SCIM"},
		{[]string{"emil", "emil@one.example"}, 1, "emil is no account of OpenID Connect or SCIM"},
		{[]string{"anna", "Anna <anna@one.example>"}, 1, "is no email address"},
		{[]string{"anna", "anna@one.example"}, 0, "anna has the email address anna@one.example now"},
		{[]string{"anna"}, 0, "anna@one.example\n"},
		{[]string{"anna", "ANNA@one.example"}, 0, "Nothing was changed"},
		{[]string{"bert", "Anna@One.example"}, 1, "anna has this email address already"},
		{[]string{"bert"}, 0, "bert has no confirmed email address"},
		{[]string{"anna", "anna@two.example"}, 0, "anna has the email address anna@two.example now"},
		{[]string{"bert", "anna@one.example"}, 0, "bert has the email address anna@one.example now"},
	} {
		if status, out := run(step.args...); status != step.status || !strings.Contains(out, step.out) {
			t.Errorf("%q: %d %q, want %d %q", step.args, status, out, step.status, step.out)
		}
	}
	addresses, err := db.SignOnAddressesIn(context.Background(), users, postgres)
	if err != nil || addresses["anna"] != "anna@two.example" || addresses["bert"] != "anna@one.example" {
		t.Errorf("the addresses are %v, %v", addresses, err)
	}
	var ended int
	if err := users.QueryRow(`SELECT COUNT(*) FROM users WHERE credentials_changed_at > 0`).Scan(&ended); err != nil || ended != 2 {
		t.Errorf("the sign-ins of %d accounts were ended (%v), want 2", ended, err)
	}
	var entries int
	err = users.QueryRow(`SELECT COUNT(*) FROM audit_log a JOIN users u ON u.id = a.target_user_id WHERE a.action = 'email_changed' AND a.details LIKE '%command line%'`).Scan(&entries)
	if console && (err != nil || entries != 3) {
		t.Errorf("%d audit entries (%v), want 3", entries, err)
	}
	if _, out := run("anna", "anna@three.example"); console == strings.Contains(out, "This server has no audit log") {
		t.Errorf("with the console %v: %q", console, out)
	}
}
