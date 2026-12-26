package cli

import (
	"bytes"
	"database/sql"
	"os"
	"strings"
	"testing"
)

// console-allow-from clear empties the allowed networks saved in the
// database the server uses and writes the audit entry; status says what is
// in force; while CONSOLE_ALLOW_FROM sets the list, clear changes nothing
// and says to edit the environment file.
func TestConsoleAllowFrom(t *testing.T) {
	onBothDatabases(t, "nd_console_allow_from", checkConsoleAllowFrom)
}

func checkConsoleAllowFrom(t *testing.T, name string, env map[string]string, cwd string, open func() *sql.DB, mark string) {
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
		status := consoleAllowFrom(args, e, resetOptions{exists: func(p string) bool { _, err := os.Stat(p); return err == nil }, cwd: cwd})
		return status, out.String()
	}
	value := func() string {
		d := open()
		defer d.Close()
		var v string
		_ = d.QueryRow(q(`SELECT value FROM server_config WHERE key = ?`), "console_allow_from").Scan(&v)
		return v
	}

	if status, out := run("status"); status != 0 || out != "Every network may sign in to the console.\n" {
		t.Errorf("%s: status without a list: %d %q", name, status, out)
	}
	if status, out := run("clear"); status != 0 || !strings.Contains(out, "already. Nothing changed.") {
		t.Errorf("%s: clear without a list: %d %q", name, status, out)
	}

	d := open()
	if _, err := d.Exec(q(`INSERT INTO server_config (key, value) VALUES (?, ?)`), "console_allow_from", "192.0.2.0/24\n2001:db8::/32"); err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	if status, out := run("status"); status != 0 || out != "Only these networks may sign in to the console (Settings, Sign-in): 192.0.2.0/24, 2001:db8::/32\n" {
		t.Errorf("%s: status with a list: %d %q", name, status, out)
	}

	// The environment file's list is not the command's to change
	env["CONSOLE_ALLOW_FROM"] = "198.51.100.0/24"
	if status, out := run("clear"); status != 1 || !strings.Contains(out, "Edit or remove CONSOLE_ALLOW_FROM in the environment file") {
		t.Errorf("%s: clear with CONSOLE_ALLOW_FROM: %d %q", name, status, out)
	}
	if status, out := run("status"); status != 0 || !strings.Contains(out, "CONSOLE_ALLOW_FROM in the environment file sets the allowed networks: 198.51.100.0/24") {
		t.Errorf("%s: status with CONSOLE_ALLOW_FROM: %d %q", name, status, out)
	}
	if v := value(); v != "192.0.2.0/24\n2001:db8::/32" {
		t.Fatalf("%s: clear changed the list while the environment sets it: %q", name, v)
	}
	delete(env, "CONSOLE_ALLOW_FROM")

	if status, out := run("clear"); status != 0 || !strings.Contains(out, "Every network may sign in to the console again") {
		t.Fatalf("%s: clear: %d %q", name, status, out)
	}
	if v := value(); v != "" {
		t.Errorf("%s: the list after clear is %q", name, v)
	}
	d = open()
	var details string
	if err := d.QueryRow(q(`SELECT details FROM audit_log WHERE action = ?`), "console_allow_from_cleared").Scan(&details); err != nil ||
		!strings.Contains(details, "command line") || !strings.HasSuffix(details, ": 192.0.2.0/24, 2001:db8::/32 -> everyone") {
		t.Errorf("%s: audit entry %q %v", name, details, err)
	}
	_ = d.Close()
	if status, out := run("status"); status != 0 || out != "Every network may sign in to the console.\n" {
		t.Errorf("%s: status after clear: %d %q", name, status, out)
	}
	if status, out := run("set", "x"); status != 1 || !strings.Contains(out, consoleAllowFromUsage) {
		t.Errorf("%s: unknown words: %d %q", name, status, out)
	}
}
