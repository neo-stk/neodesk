package cli

import (
	"bytes"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

// The first usual folder that is there is the server's. Its database is
// asked about where it has one, and when that may not be used, the
// commands stop and name DATA_DIR instead of taking another folder.
func TestFindDataDir(t *testing.T) {
	database := filepath.Join(`C:\RustDesk`, "db_v2.sqlite3")
	defer func(f func(string, string) bool) { usable = f }(usable)
	for _, c := range []struct {
		name    string
		there   []string
		refused string
		want    string
	}{
		{"a setting", []string{"/mine", `C:\RustDesk`}, `C:\RustDesk`, "/mine"},
		{"a usual folder", []string{`C:\RustDesk`}, "", `C:\RustDesk`},
		{"none", nil, "", filepath.Join("/work", "data")},
		{"a folder that may not be used", []string{`C:\RustDesk`}, `C:\RustDesk`, ""},
		{"a database that may not be used", []string{`C:\RustDesk`, database}, database, ""},
		{"a Linux name on Windows", []string{"/opt/rustdesk", `C:\RustDesk`}, "/opt/rustdesk", `C:\RustDesk`},
	} {
		usable = func(path, setting string) bool { return path != c.refused && setting == "DATA_DIR" }
		env := func(name string) string {
			if name == "RUSTDESK_DATA" && c.name == "a setting" {
				return "/mine"
			}
			return ""
		}
		opts := resetOptions{cwd: "/work", terminal: func(io.Reader) bool { return false }, exists: func(p string) bool {
			for _, there := range c.there {
				if p == there {
					return true
				}
			}
			return false
		}}
		got, err := findDataDir(env, opts)
		if got != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%s: %q, %v, want %q", c.name, got, err, c.want)
		}
		if err == nil {
			continue
		}
		var out, errOut bytes.Buffer
		e := Env{Stdin: strings.NewReader("a-Long-passw0rd\n"), Stdout: &out, Stderr: &errOut, Getenv: env}
		if status := resetPassword([]string{"admin"}, e, opts); status != 1 || !strings.Contains(errOut.String(), "Set DATA_DIR") {
			t.Errorf("%s: reset-password ends with %d: %s", c.name, status, errOut.String())
		}
		errOut.Reset()
		if status := passwordSignIn([]string{"on"}, e, opts); status != 1 || !strings.Contains(errOut.String(), "Set DATA_DIR") {
			t.Errorf("%s: password-sign-in ends with %d: %s", c.name, status, errOut.String())
		}
	}
}
