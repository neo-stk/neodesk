package files

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func names(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func holds(t *testing.T, path, want string, mode fs.FileMode) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Errorf("%s holds %q (%v), want %q", filepath.Base(path), data, err, want)
	}
	if info, err := os.Stat(path); err == nil && runtime.GOOS != "windows" && info.Mode().Perm() != mode {
		t.Errorf("%s has mode %o, want %o", filepath.Base(path), info.Mode().Perm(), mode)
	}
}

func TestReplace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	if err := Replace(path, []byte("one"), 0o666); err != nil {
		t.Fatal(err)
	}
	holds(t, path, "one", 0o666) // 0644 if the umask counted
	old, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		old.Close() // an open file can't be replaced there
	}
	if err := Replace(path, []byte("second"), 0o600); err != nil {
		t.Fatal(err)
	}
	holds(t, path, "second", 0o600)
	if runtime.GOOS != "windows" {
		defer old.Close()
		if data, _ := io.ReadAll(old); string(data) != "one" {
			t.Errorf("who had the old file open reads %q", data)
		}
	}
	if got := names(t, dir); len(got) != 1 {
		t.Errorf("the folder holds %v", got)
	}
}

func TestReplaceThatFailsLeavesNothingBehind(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "folder")
	if err := os.MkdirAll(filepath.Join(path, "inside"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Replace(path, []byte("x"), 0o600); err == nil {
		t.Error("a file took the place of a folder")
	}
	if got := names(t, dir); len(got) != 1 || got[0] != "folder" {
		t.Errorf("the folder holds %v", got)
	}
	if err := Replace(filepath.Join(dir, "missing", "x"), nil, 0o600); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("into a missing folder: %v", err)
	}
}

func TestCopy(t *testing.T) {
	dir := t.TempDir()
	from, to := filepath.Join(dir, "from"), filepath.Join(dir, "to")
	if err := os.WriteFile(from, []byte("new"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Copy(from, to, os.O_EXCL, 0o600); err != nil {
		t.Fatal(err)
	}
	holds(t, to, "new", 0o600)
	if err := os.WriteFile(to, []byte("longer than new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Copy(from, to, os.O_EXCL, 0o600); !errors.Is(err, fs.ErrExist) {
		t.Errorf("over a file that is there: %v", err)
	}
	holds(t, to, "longer than new", 0o600)
	if err := Copy(from, to, os.O_TRUNC, 0o644); err != nil {
		t.Fatal(err)
	}
	holds(t, to, "new", 0o600)
	if err := Copy(filepath.Join(dir, "missing"), filepath.Join(dir, "other"), os.O_EXCL, 0o600); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing source: %v", err)
	}
	if got := names(t, dir); len(got) != 2 {
		t.Errorf("the folder holds %v", got)
	}
}
