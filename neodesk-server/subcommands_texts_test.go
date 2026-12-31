package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRunTextsWithinAndPrefix(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := runTexts([]string{"--lang", "de", "--within", "en,de", "errors"}, nil, &out, &errBuf)
	if code != 0 {
		t.Fatalf("runTexts de failed: code=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "server_error\t") {
		t.Fatalf("expected server_error tab line, got:\n%s", out.String())
	}

	// Language outside --within falls back to en.
	out.Reset()
	errBuf.Reset()
	code = runTexts([]string{"--lang", "ja", "--within", "en,de", "errors"}, nil, &out, &errBuf)
	if code != 0 {
		t.Fatalf("runTexts fallback failed: code=%d stderr=%s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "server_error\t") {
		t.Fatalf("expected English fallback line, got:\n%s", out.String())
	}
}

// Settings that disagree about the database are named on standard error, and
// the lines on standard output stay as they are for the scripts that read them.
func TestRunTextsWarnsAboutDatabaseSettings(t *testing.T) {
	t.Setenv("DATABASE_URL", "postgres://neodesk:hidden@db.example/neodesk")
	t.Setenv("DB_TYPE", "sqlite")
	t.Setenv("DB_PATH", t.TempDir()+"/none.sqlite3")
	var out, errBuf bytes.Buffer
	if code := runTexts([]string{"errors"}, nil, &out, &errBuf); code != 0 {
		t.Fatalf("code %d, stderr %s", code, errBuf.String())
	}
	if n := strings.Count(errBuf.String(), "DB_TYPE=sqlite"); n != 1 || strings.Contains(errBuf.String(), "hidden") {
		t.Errorf("stderr %q, want the warning once and no password", errBuf.String())
	}
	if !strings.Contains(out.String(), "server_error\t") || strings.Contains(out.String(), "Warning") {
		t.Errorf("stdout %q", out.String())
	}
}
