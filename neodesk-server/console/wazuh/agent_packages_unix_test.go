//go:build unix

package wazuh

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// The hand-written list is read only as a small regular file with one
// link that the server's own account alone can write.
func TestHandListMustBeTheServersOwn(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.json")
	if err := os.WriteFile(good, []byte("[]"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readHandFile(good, 100); err != nil {
		t.Fatalf("a good file: %v", err)
	}
	wide := filepath.Join(dir, "wide.json")
	_ = os.WriteFile(wide, []byte("[]"), 0o600)
	_ = os.Chmod(wide, 0o666)
	target := filepath.Join(dir, "target.json")
	_ = os.WriteFile(target, []byte("[]"), 0o600)
	link := filepath.Join(dir, "link.json")
	_ = os.Symlink(target, link)
	hard := filepath.Join(dir, "hard.json")
	_ = os.Link(good, hard)
	big := filepath.Join(dir, "big.json")
	_ = os.WriteFile(big, make([]byte, 200), 0o600)
	fifo := filepath.Join(dir, "fifo.json")
	_ = syscall.Mkfifo(fifo, 0o600)
	for name, path := range map[string]string{"writable by others": wide, "a link": link, "two links": hard, "too large": big, "a FIFO": fifo} {
		if _, err := readHandFile(path, 100); err == nil {
			t.Errorf("%s was read", name)
		}
	}
}
