package updater

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The files the updater writes as root, the SSH keys and the sudo rule among
// them, never go through a link somebody put in their place.
func TestWriteRootFileRefusesALink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a right of their own there")
	}
	dir := t.TempDir()
	target, link := filepath.Join(dir, "target"), filepath.Join(dir, "link")
	if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := writeRootFile(link, "new", 0o644); err == nil {
		t.Error("the link was written")
	}
	if err := writeJSONAtomic(link, "new", 0o644); err == nil {
		t.Error("the link was written as JSON")
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "old" {
		t.Errorf("the link's target: %q %v", got, err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link is gone: %v %v", info, err)
	}
}
