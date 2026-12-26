package cli

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestApplyEnvDefaultsAddsTheTemplatesNewKeys: the start after an update
// from the console gives the env file the template's keys it lacks, as
// the installers' update does, but none the installers fill in or
// upgrade-env decides; the file's own lines stay as they were, and a
// second start writes nothing (L93).
func TestApplyEnvDefaultsAddsTheTemplatesNewKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	before := "# my settings\nSESSION_SECRET=kept-as-it-is\nLOG_LEVEL=info\nCONSOLE_PORT=5000\n"
	if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	added, err := ApplyEnvDefaults(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"SMTP_PORT", "TRUST_PROXY", "SESSION_MAX_PER_USER", "GUACD_ADDRESS"} {
		if !slices.Contains(added, want) {
			t.Errorf("%s not added: %v", want, added)
		}
	}
	for _, never := range []string{"PORT", "HOST", "WEB_UI_DIR", "DEFAULT_ADMIN_PASSWORD", "DATA_DIR", "LOG_LEVEL", "SESSION_SECRET", "CONSOLE_PORT"} {
		if slices.Contains(added, never) {
			t.Errorf("%s added: %v", never, added)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if !strings.HasPrefix(text, before) || !strings.Contains(text, "\nSMTP_PORT=587\n") || strings.Contains(text, "__") {
		t.Fatalf("the file after the update:\n%s", text)
	}

	again, err := ApplyEnvDefaults(path)
	if err != nil || again != nil {
		t.Fatalf("a second start added %v, %v", again, err)
	}
	if raw2, _ := os.ReadFile(path); string(raw2) != text {
		t.Error("a second start changed the file")
	}
}

// A disk that fills up while a start adds the new keys costs the env file
// nothing: it keeps its old content, and when even that can't be written
// back, a copy beside it has it and the error says where.
func TestApplyEnvDefaultsKeepsTheFileWhenTheDiskIsFull(t *testing.T) {
	const before = "SESSION_SECRET=kept-as-it-is\n"
	write := setContent
	t.Cleanup(func() { setContent = write })
	full := errors.New("no space left on device")
	// fail is which writes find no room: the copy, the new content, the
	// old content again
	start := func(fail ...bool) (dir string, err error) {
		dir = t.TempDir()
		path := filepath.Join(dir, ".env")
		if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
			t.Fatal(err)
		}
		setContent = func(f *os.File, content []byte) error {
			failed := fail[0]
			fail = fail[1:]
			if failed {
				_ = f.Truncate(0)
				return full
			}
			return write(f, content)
		}
		_, err = ApplyEnvDefaults(path)
		if !errors.Is(err, full) {
			t.Errorf("error %v, want the full disk", err)
		}
		return dir, err
	}
	for name, fail := range map[string][]bool{"no room for the copy": {true}, "no room for the new file": {false, true, false}} {
		dir, _ := start(fail...)
		if raw, err := os.ReadFile(filepath.Join(dir, ".env")); err != nil || string(raw) != before {
			t.Errorf("%s: the file holds %q, %v", name, raw, err)
		}
		if files, _ := os.ReadDir(dir); len(files) != 1 {
			t.Errorf("%s: files left behind: %v", name, files)
		}
	}
	dir, err := start(false, true, true)
	copies, _ := filepath.Glob(filepath.Join(dir, ".env.old-*"))
	if len(copies) != 1 || !strings.Contains(err.Error(), copies[0]) {
		t.Fatalf("copies %v, error %v", copies, err)
	}
	if raw, err := os.ReadFile(copies[0]); err != nil || string(raw) != before {
		t.Errorf("the copy holds %q, %v", raw, err)
	}
}

// The first start after an update from a version that had
// BILLING_TIMEZONE carries its zone over to SERVER_TIMEZONE instead of
// adding the template's UTC, and a later start changes nothing (#741).
func TestApplyEnvDefaultsCarriesTheBillingZoneOver(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("PORT=5000\nBILLING_TIMEZONE=Europe/Berlin\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	added, err := ApplyEnvDefaults(path)
	if err != nil || !slices.Contains(added, "SERVER_TIMEZONE") {
		t.Fatalf("added %q, %v: want SERVER_TIMEZONE among them", added, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "# Carried over from BILLING_TIMEZONE, which is no longer read\nSERVER_TIMEZONE=Europe/Berlin\n") ||
		strings.Contains(string(raw), "SERVER_TIMEZONE=UTC") {
		t.Fatalf("env file after the start:\n%s", raw)
	}
	if again, err := ApplyEnvDefaults(path); err != nil || len(again) != 0 {
		t.Fatalf("second start added %q, %v", again, err)
	}
}
