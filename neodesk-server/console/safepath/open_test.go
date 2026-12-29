package safepath

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestOpenRegular(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("text"), 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := OpenRegular(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if text, err := io.ReadAll(f); err != nil || string(text) != "text" {
		t.Errorf("read %q %v", text, err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(file, link); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	for _, path := range []string{link, dir, filepath.Join(dir, "missing"), ""} {
		if f, err := OpenRegular(path); err == nil {
			f.Close()
			t.Errorf("%q was opened", path)
		}
	}
}
