package serverinfo

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A disk that fills up while the env file is written costs it nothing:
// it keeps its old content, and when even that can't be written back, a
// copy beside it has it and the error says where.
func TestWriteEnvFileKeepsTheFileWhenTheDiskIsFull(t *testing.T) {
	const before = "SESSION_SECRET=kept-as-it-is\n"
	write := setContent
	t.Cleanup(func() { setContent = write })
	full := errors.New("no space left on device")
	// fail is which writes find no room: the copy, the new content, the
	// old content again
	run := func(fail ...bool) (dir string, err error) {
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
		err = WriteEnvFile(path, []byte("SESSION_SECRET=new\n"))
		if err == nil || !strings.Contains(err.Error(), full.Error()) {
			t.Errorf("error %v, want the full disk", err)
		}
		return dir, err
	}
	for name, fail := range map[string][]bool{"no room for the copy": {true}, "no room for the new file": {false, true, false}} {
		dir, _ := run(fail...)
		if raw, err := os.ReadFile(filepath.Join(dir, ".env")); err != nil || string(raw) != before {
			t.Errorf("%s: the file holds %q, %v", name, raw, err)
		}
		if files, _ := os.ReadDir(dir); len(files) != 1 {
			t.Errorf("%s: files left behind: %v", name, files)
		}
	}
	dir, err := run(false, true, true)
	copies, _ := filepath.Glob(filepath.Join(dir, ".env.old-*"))
	if len(copies) != 1 || !strings.Contains(err.Error(), copies[0]) {
		t.Fatalf("copies %v, error %v", copies, err)
	}
	if raw, err := os.ReadFile(copies[0]); err != nil || string(raw) != before {
		t.Errorf("the copy holds %q, %v", raw, err)
	}
}
