package cli

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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
	for name, provider := range map[string]string{"anna": "oidc", "bert": "scim", "carl": "local", "dora": "ldap", "emil": "saml", "fred": "oidc", "gina": "scim"} {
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
		{[]string{"anna", "ANNA@one.example"}, 0, "already. Its console sessions and app sign-ins were ended"},
		{[]string{"bert", "Anna@One.example"}, 1, "anna has this email address already"},
		{[]string{"bert"}, 0, "bert has no confirmed email address"},
		{[]string{"anna", "anna@two.example"}, 0, "anna has the email address anna@two.example now"},
		{[]string{"bert", "anna@one.example"}, 0, "bert has the email address anna@one.example now"},
		{[]string{"gina", "anna@one.example"}, 1, "bert has this email address already"},
		{[]string{"fred", "anna@two.example"}, 1, "anna has this email address already"},
		{[]string{"anna", "anna@one.example"}, 0, "anna has the email address anna@one.example now"},
		{[]string{"anna", "anna@two.example"}, 0, "anna has the email address anna@two.example now"},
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
	if console && (err != nil || entries != 5) {
		t.Errorf("%d audit entries (%v), want 5", entries, err)
	}

	// A run that could not end the sign-ins says so, and the next one ends them
	exec := func(query string) {
		t.Helper()
		if _, err := users.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE users SET credentials_changed_at = 0`)
	exec(`ALTER TABLE users RENAME COLUMN credentials_changed_at TO away`)
	if status, out := run("anna", "anna@four.example"); status != 1 || !strings.Contains(out, "Run the command again") {
		t.Errorf("while the sign-ins can't be ended: %d %q", status, out)
	}
	exec(`ALTER TABLE users RENAME COLUMN away TO credentials_changed_at`)
	started := time.Now().Unix()
	if status, out := run("anna", "anna@four.example"); status != 0 {
		t.Errorf("the second run: %d %q", status, out)
	}
	var from int64
	if err := users.QueryRow(`SELECT credentials_changed_at FROM users WHERE username = 'anna'`).Scan(&from); err != nil || from <= started {
		t.Errorf("sign-ins count from %d (%v), want after %d", from, err, started)
	}

	if _, out := run("anna", "anna@three.example"); console == strings.Contains(out, "This server has no audit log") {
		t.Errorf("with the console %v: %q", console, out)
	}

	checkSignOnLinks(t, users, console, exec, run)

	exec(`DELETE FROM users`)
	if console {
		exec(`DELETE FROM audit_log`)
	}
	checkSignOnDomain(t, users, postgres, console, exec, run)
}

// An address entered clears the link of the account to its person at the
// provider, --domain does not. --clear-link clears it for one account, of
// SAML too, or with --all for every one, and ends their sign-ins.
func checkSignOnLinks(t *testing.T, users *sql.DB, console bool, exec func(string), run func(...string) (int, string)) {
	t.Helper()
	// state names the accounts with a link, and those whose sign-ins ended
	state := func() string {
		t.Helper()
		var parts []string
		for _, condition := range []string{`sso_issuer IS NOT NULL AND sso_subject IS NOT NULL`, `credentials_changed_at > 0`} {
			rows, err := users.Query(`SELECT username FROM users WHERE ` + condition + ` ORDER BY username`)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for rows.Next() {
				var name string
				if err := rows.Scan(&name); err != nil {
					t.Fatal(err)
				}
				names = append(names, name)
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				t.Fatal(err)
			}
			parts = append(parts, strings.Join(names, " "))
		}
		return strings.Join(parts, ", ended: ")
	}
	const linked = "anna bert emil fred"
	usage, entries := signOnAddressUsage, 0
	for _, step := range []struct {
		args    []string
		status  int
		out     string
		state   string
		cleared int
	}{
		{[]string{"anna", "anna@five.example"}, 0, "It is no longer linked to the person who signed in to it.", "bert emil fred, ended: anna", 1},
		{[]string{"anna", "ANNA@five.example"}, 0, "It is no longer linked to the person who signed in to it.", "bert emil fred, ended: anna", 1},
		{[]string{"--domain", "one.example"}, 0, "Entered: 2 at one.example.", linked + ", ended: ", 0},
		{[]string{"--clear-link"}, 1, usage, linked + ", ended: ", 0},
		{[]string{"--clear-link", "anna", "anna@one.example"}, 1, usage, linked + ", ended: ", 0},
		{[]string{"--clear-link", "--domain", "one.example"}, 1, usage, linked + ", ended: ", 0},
		{[]string{"--clear-link", "--all", "anna"}, 1, usage, linked + ", ended: ", 0},
		{[]string{"--all"}, 1, usage, linked + ", ended: ", 0},
		{[]string{"--clear-link", "anna"}, 0, "anna is no longer linked to a person at the provider. Its console sessions", "bert emil fred, ended: anna", 1},
		{[]string{"--clear-link", "emil"}, 0, "emil is no longer linked to a person at the provider. Its console sessions", "anna bert fred, ended: emil", 1},
		{[]string{"--clear-link", "gina"}, 0, "gina was linked to nobody at the provider. Its console sessions", linked + ", ended: gina", 0},
		{[]string{"--clear-link", "carl"}, 1, "carl is no account of single sign-on. Nothing was changed.", linked + ", ended: ", 0},
		{[]string{"--clear-link", "--all", "--dry-run"}, 0, "anna\nbert\nemil\nfred\nAccounts linked to a person at the provider: 4. Nothing was changed.\n", linked + ", ended: ", 0},
		{[]string{"--clear-link", "--all"}, 0, "Links cleared: 4. The console sessions and app sign-ins of these accounts were ended.", ", ended: " + linked, 4},
	} {
		exec(`UPDATE users SET credentials_changed_at = 0`)
		exec(`UPDATE users SET sso_issuer = 'idp', sso_subject = username WHERE username IN ('anna', 'bert', 'emil', 'fred')`)
		status, out := run(step.args...)
		if got := state(); status != step.status || !strings.Contains(out, step.out) || got != step.state {
			t.Errorf("%q: %d %q, linked: %s\nwant %d %q, linked: %s", step.args, status, out, got, step.status, step.out, step.state)
		}
		entries += step.cleared
		var n int
		err := users.QueryRow(`SELECT COUNT(*) FROM audit_log a JOIN users u ON u.id = a.target_user_id WHERE a.action = 'signon_link_cleared' AND a.details LIKE '%command line%'`).Scan(&n)
		if console && (err != nil || n != entries) {
			t.Errorf("%q: %d audit entries about links (%v), want %d", step.args, n, err, entries)
		}
	}
}

// --domain enters NAME@domain on the accounts without an address and leaves
// every other one, and one whose address isn't clear, as it is.
func checkSignOnDomain(t *testing.T, users *sql.DB, postgres, console bool, exec func(string), run func(...string) (int, string)) {
	t.Helper()
	addresses := func() map[string]string {
		t.Helper()
		all, err := db.SignOnAddressesIn(context.Background(), users, postgres)
		if err != nil {
			t.Fatal(err)
		}
		maps.DeleteFunc(all, func(_, address string) bool { return address == "" })
		return all
	}
	count := func(query string) (n int) {
		t.Helper()
		if err := users.QueryRow(query).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, account := range [][3]string{
		{"anna", "oidc"}, {"Bert@One.example", "oidc"}, {"cora@two.example", "scim"}, {"carl", "local"},
		{"dora", "oidc", "dora@two.example"},
		{"emil", "oidc"}, {"emil@one.example", "oidc"},
		{"fred", "oidc"}, {"fred@one.example", "scim"},
		{"gina", "scim"}, {"g", "oidc", "gina@one.example"},
		{"hugo", "oidc"}, {"h", "scim", "Hugo@one.example"},
		{"ida", "oidc"}, {"jan berg", "oidc"},
	} {
		exec(`INSERT INTO users (username, password_hash, role, auth_provider) VALUES ('` + account[0] + `', 'x', 'viewer', '` + account[1] + `')`)
		if account[2] != "" {
			if status, out := run(account[0], account[2]); status != 0 {
				t.Fatalf("%q: %d %q", account, status, out)
			}
		}
	}
	profile := ""
	if console {
		profile = "ida@one.example"
		exec(`UPDATE users SET email = '` + profile + `' WHERE username = 'ida'`)
		exec(`DELETE FROM audit_log`)
	}
	exec(`INSERT INTO server_config (key, value) SELECT 'signon_address_' || CAST(id AS TEXT), '{"profile":"` + profile + `","verified":""}' FROM users WHERE username = 'ida'`)
	disabled := "1"
	if postgres {
		disabled = "TRUE"
	}
	exec(`UPDATE users SET disabled = ` + disabled + ` WHERE username IN ('hugo', 'jan berg')`)
	exec(`UPDATE users SET credentials_changed_at = 0`)
	before := addresses()

	list := []string{
		`"Bert@One.example": Bert@One.example`,
		`"anna": anna@one.example`,
		`"cora@two.example": skipped, its name gives no address of one.example`,
		`"emil": skipped, "emil@one.example" would get the address emil@one.example too`,
		`"emil@one.example": skipped, "emil" would get the address emil@one.example too`,
		`"fred": fred@one.example`,
		`"fred@one.example": fred@one.example`,
		`"gina": skipped, "g" has the address gina@one.example`,
		`"hugo" (disabled): hugo@one.example`,
		`"ida": skipped, it has an address the provider did not confirm`,
		`"jan berg" (disabled): skipped, its name gives no address of one.example`,
	}
	check := func(what string, want []string, last string, args ...string) {
		t.Helper()
		status, out := run(args...)
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if n := len(lines); n > 0 && lines[n-1] == "This server has no audit log, so there is no entry about it." && !console {
			lines = lines[:n-1]
		}
		end := lines[len(lines)-1]
		lines = lines[:len(lines)-1]
		slices.Sort(lines)
		if status != 1 || end != last || !slices.Equal(lines, want) {
			t.Errorf("%s: %d\n%s", what, status, out)
		}
	}
	check("the dry run", list, "To enter: 5 at one.example. To skip: 6. Nothing was changed.", "--domain", "one.example", "--dry-run")
	if console {
		// Without a place for the audit entry none of the addresses is entered
		exec(`ALTER TABLE audit_log RENAME COLUMN details TO away`)
		if status, out := run("--domain", "one.example"); status != 1 || !strings.HasPrefix(out, "Error: ") {
			t.Errorf("without a place for the audit entry: %d %q", status, out)
		}
		exec(`ALTER TABLE audit_log RENAME COLUMN away TO details`)
	}
	// A domain nobody has yet is taken for a slip
	for _, args := range [][]string{{"--domain", "one.exmaple"}, {"--domain", "one.exmaple", "--dry-run"}} {
		if status, out := run(args...); status != 1 || !strings.Contains(out, `no account has an address at one.exmaple yet, the others are at ["one.example" "two.example"]. Nothing was changed`) {
			t.Errorf("%q: %d %q", args, status, out)
		}
	}
	if _, out := run("--domain", "three.example", "--new-domain", "--dry-run"); !strings.Contains(out, "To enter: 5 at three.example.") {
		t.Errorf("a new domain: %q", out)
	}
	if now := addresses(); !maps.Equal(now, before) {
		t.Errorf("the dry run or the broken off one changed %v to %v", before, now)
	}

	check("the command", list, `Entered: 5 at one.example. Skipped: 6. A wrong address is changed with "signon-address ACCOUNT ADDRESS".`, "--domain", "ONE.example")
	want := maps.Clone(before)
	for name, address := range map[string]string{"anna": "anna@one.example", "Bert@One.example": "Bert@One.example", "fred": "fred@one.example", "fred@one.example": "fred@one.example", "hugo": "hugo@one.example"} {
		want[name] = address
	}
	if now := addresses(); !maps.Equal(now, want) {
		t.Errorf("the addresses are %v, want %v", now, want)
	}
	if n := count(`SELECT COUNT(*) FROM users WHERE credentials_changed_at > 0`); n != 0 {
		t.Errorf("the sign-ins of %d accounts were ended", n)
	}
	if console {
		if n := count(`SELECT COUNT(*) FROM audit_log a JOIN users u ON u.id = a.target_user_id WHERE a.action = 'email_changed' AND a.details LIKE '%from (none) to %'`); n != 5 {
			t.Errorf("%d audit entries, want 5", n)
		}
	}
	for want, args := range map[string][]string{
		"is no mail domain":  {"--domain", "@one.example"},
		signOnAddressUsage:   {"--domain", "one.example", "anna"},
		"Usage: neodesk-ser": {"--dry-run", "anna"},
	} {
		if status, out := run(args...); status != 1 || !strings.Contains(out, want) {
			t.Errorf("%q: %d %q", args, status, out)
		}
	}
}
