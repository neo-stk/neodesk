package main

import (
	"os"
	"path/filepath"
	"testing"
)

// auth.db beside the database or in a folder a setting names is taken as
// it is, one in a usual folder only when it may be used.
func TestResolveAuthDBPath(t *testing.T) {
	for _, name := range []string{"CONSOLE_DATA_DIR", "DATA_DIR", "NEODESK_AUTH_DB_PATH"} {
		t.Setenv(name, "")
	}
	root := t.TempDir()
	file := func(folder string) string {
		path := filepath.Join(root, folder, "auth.db")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	database := filepath.Join(root, "server", "db_v2.sqlite3")
	usual := file("data")
	defer func(f func(string, string) bool) { usable = f }(usable)
	allowed := true
	usable = func(path, setting string) bool { return allowed && path == usual && setting == "AUTH_DB_PATH" }
	expect := func(what, want string) {
		t.Helper()
		if got := resolveAuthDBPath("", database); got != want {
			t.Errorf("%s: %q, want %q", what, got, want)
		}
	}
	expect("a usual folder", usual)
	allowed = false
	expect("a usual folder that may not be used", "")
	beside := file("server")
	expect("beside the database", beside)
	named := file("named")
	t.Setenv("DATA_DIR", filepath.Dir(named))
	expect("a setting", named)
}
