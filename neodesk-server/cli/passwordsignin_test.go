package cli

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// password-sign-in on turns password sign-in back on in the database the
// server uses, writes the audit entry and leaves the note the console
// mails the super admins from; status says how it is; on when it is on
// already changes nothing.
func TestPasswordSignIn(t *testing.T) {
	onBothDatabases(t, "nd_password_signin", checkPasswordSignIn)
}

// onBothDatabases runs check on a SQLite file and, with a PostgreSQL to
// test on, on a schema named after prefix, both as a server start makes
// them. check gets the database's name, the environment and the folder the
// command runs with, how to open the database and what its placeholders
// begin with.
func onBothDatabases(t *testing.T, prefix string, check func(t *testing.T, name string, env map[string]string, cwd string, open func() *sql.DB, mark string)) {
	t.Helper()
	root := t.TempDir()
	file := filepath.Join(root, "db_v2.sqlite3")
	startServerSchema(t, file)
	open := func() *sql.DB {
		d, err := sql.Open("sqlite", "file:"+file)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	check(t, "SQLite", map[string]string{"DB_PATH": file, "CONSOLE_DIR": root}, root, open, "?")

	dsn := os.Getenv(storetest.PostgresEnv)
	if dsn == "" {
		t.Logf("no %s: PostgreSQL is left out", storetest.PostgresEnv)
		return
	}
	pgDSN, _, drop := freshSchema(t, dsn, prefix)
	defer drop()
	startServerSchema(t, pgDSN)
	openPG := func() *sql.DB {
		cfg, err := pgx.ParseConfig(pgDSN)
		if err != nil {
			t.Fatal(err)
		}
		return stdlib.OpenDB(*cfg)
	}
	check(t, "PostgreSQL", map[string]string{"DB_TYPE": "postgres", "DATABASE_URL": pgDSN, "CONSOLE_DIR": root}, root, openPG, "$")
}

// In a shell without the server's settings the commands find no database, or
// one that is not the server's: they say where they looked, change nothing
// and leave no file behind.
func TestSettingsCommandsNeedTheServersDatabase(t *testing.T) {
	root := t.TempDir()
	missing, other := filepath.Join(root, "missing.sqlite3"), filepath.Join(root, "other.sqlite3")
	d, err := sql.Open("sqlite", "file:"+other)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`CREATE TABLE notes (id INTEGER)`); err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	opts := resetOptions{exists: func(p string) bool { _, err := os.Stat(p); return err == nil }, cwd: root}
	for _, file := range []string{missing, other} {
		env := map[string]string{"DB_PATH": file, "CONSOLE_DIR": root}
		for name, run := range map[string]func(Env) int{
			"password-sign-in on":      func(e Env) int { return passwordSignIn([]string{"on"}, e, opts) },
			"console-allow-from clear": func(e Env) int { return consoleAllowFrom([]string{"clear"}, e, opts) },
		} {
			var out bytes.Buffer
			status := run(Env{Stdout: &out, Stderr: &out, Getenv: func(k string) string { return env[k] }})
			if status != 1 || !strings.Contains(out.String(), file) {
				t.Errorf("%s with %s: %d %q", name, filepath.Base(file), status, out.String())
			}
		}
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Errorf("a database was made at the missing path: %v", err)
	}
}

// A command that works on another database than DATABASE_URL names says so.
func TestCommandsWarnAboutTheDatabaseSettings(t *testing.T) {
	root := t.TempDir()
	env := map[string]string{"DATABASE_URL": "postgres://neodesk@db.example/neodesk", "DB_TYPE": "sqlite", "DB_PATH": filepath.Join(root, "db.sqlite3"), "CONSOLE_DIR": root}
	opts := resetOptions{exists: func(p string) bool { _, err := os.Stat(p); return err == nil }, cwd: root,
		random: rand.Reader, terminal: func(io.Reader) bool { return false }}
	for name, run := range map[string]func(Env) int{
		"password-sign-in":   func(e Env) int { return passwordSignIn([]string{"status"}, e, opts) },
		"console-allow-from": func(e Env) int { return consoleAllowFrom([]string{"status"}, e, opts) },
		"reset-password":     func(e Env) int { return resetPassword([]string{"admin"}, e, opts) },
	} {
		var out, stderr bytes.Buffer
		run(Env{Stdin: strings.NewReader("a-long-new-password-77\n"), Stdout: &out, Stderr: &stderr, Now: time.Now, GOOS: "linux", Getenv: func(k string) string { return env[k] }})
		if n := strings.Count(stderr.String(), "Warning: DATABASE_URL names a PostgreSQL database but DB_TYPE=sqlite"); n != 1 {
			t.Errorf("%s: %d warnings on standard error: %q", name, n, stderr.String())
		}
		if strings.Contains(out.String(), "Warning") {
			t.Errorf("%s: a warning on standard output: %q", name, out.String())
		}
	}
}

func checkPasswordSignIn(t *testing.T, name string, env map[string]string, cwd string, open func() *sql.DB, mark string) {
	t.Helper()
	q := func(query string) string {
		if mark == "$" {
			return strings.Replace(strings.Replace(query, "?", "$1", 1), "?", "$2", 1)
		}
		return query
	}
	run := func(args ...string) (int, string) {
		var out bytes.Buffer
		e := Env{Stdout: &out, Stderr: &out, Getenv: func(k string) string { return env[k] }}
		status := passwordSignIn(args, e, resetOptions{exists: func(p string) bool { _, err := os.Stat(p); return err == nil }, cwd: cwd})
		return status, out.String()
	}
	value := func(key string) string {
		d := open()
		defer d.Close()
		var v string
		_ = d.QueryRow(q(`SELECT value FROM server_config WHERE key = ?`), key).Scan(&v)
		return v
	}
	d := open()
	if _, err := d.Exec(q(`INSERT INTO server_config (key, value) VALUES (?, ?)`), "password_signin_off", "true"); err != nil {
		t.Fatal(err)
	}
	_ = d.Close()

	if status, out := run("status"); status != 0 || !strings.Contains(out, "Password sign-in is off") {
		t.Errorf("%s: status while off: %d %q", name, status, out)
	}
	if status, out := run("on"); status != 0 || !strings.Contains(out, "Password sign-in is on again") {
		t.Fatalf("%s: on: %d %q", name, status, out)
	}
	if v := value("password_signin_off"); v != "false" {
		t.Errorf("%s: password_signin_off is %q", name, v)
	}
	if v := value(PasswordSignInNoticeKey); !strings.HasPrefix(v, "on:") {
		t.Errorf("%s: the note for the console is %q", name, v)
	}
	d = open()
	var details string
	if err := d.QueryRow(q(`SELECT details FROM audit_log WHERE action = ?`), "password_signin_on").Scan(&details); err != nil || !strings.Contains(details, "command line") {
		t.Errorf("%s: audit entry %q %v", name, details, err)
	}
	_ = d.Close()
	if status, out := run("status"); status != 0 || out != "Password sign-in is on.\n" {
		t.Errorf("%s: status while on: %d %q", name, status, out)
	}
	if status, out := run("on"); status != 0 || !strings.Contains(out, "on already") {
		t.Errorf("%s: on again: %d %q", name, status, out)
	}
	if status, out := run("off"); status != 1 || !strings.Contains(out, passwordSignInUsage) {
		t.Errorf("%s: off from the command line: %d %q", name, status, out)
	}
}
