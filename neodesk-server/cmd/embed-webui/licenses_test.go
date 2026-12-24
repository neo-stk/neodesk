package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The server's own modules: a new one without a license we know fails here,
// not only in the build.
func TestTheServersModulesHaveLicensesWeShip(t *testing.T) {
	dist := t.TempDir()
	file := filepath.Join(dist, "licenses.txt")
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	if err := os.WriteFile(file, []byte("the npm packages\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(file, at, at); err != nil {
		t.Fatal(err)
	}
	if _, err := addLicenses(dist, filepath.Join("..", "..")); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{
		"GNU AFFERO GENERAL PUBLIC LICENSE", "github.com/jackc/pgx/v5 v", "modernc.org/sqlite v",
		"Go, its standard library and runtime go", "the npm packages",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("licenses.txt lacks %q", want)
		}
	}
	if info, err := os.Stat(file); err != nil || !info.ModTime().Equal(at) {
		t.Errorf("licenses.txt has the time %v, want the web app's %v (%v)", info.ModTime(), at, err)
	}
}

func TestAModuleWithoutAKnownLicenseIsRefused(t *testing.T) {
	for name, files := range map[string]map[string]string{
		"no file":         {"README.md": "hello"},
		"another license": {"LICENSE": "You may not pass this on."},
		"only below":      {"vendored/LICENSE": "Permission is hereby granted, free of charge, to any person obtaining a copy"},
	} {
		dir := t.TempDir()
		for file, content := range files {
			path := filepath.Join(dir, filepath.FromSlash(file))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err := licenseText(module{"example.com/m", "v1.0.0", dir}); err == nil || !strings.Contains(err.Error(), "example.com/m v1.0.0") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
