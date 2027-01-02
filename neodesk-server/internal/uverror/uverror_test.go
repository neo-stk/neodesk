package uverror

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestMessage(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "x")
	_, statErr := os.Stat(missing)
	for _, c := range []struct {
		err  error
		want string
	}{
		{statErr, "ENOENT: no such file or directory, open '/x'"},
		{&fs.PathError{Op: "open", Path: "/y", Err: syscall.EACCES}, "EACCES: permission denied, open '/x'"},
		{fmt.Errorf("save: %w", &os.LinkError{Op: "rename", Old: "a", New: "b", Err: syscall.ENOTEMPTY}), "ENOTEMPTY: directory not empty, open '/x'"},
		{syscall.EPERM, "EPERM: operation not permitted, open '/x'"},
		{fs.ErrPermission, "EACCES: permission denied, open '/x'"},
		{fs.ErrExist, "EEXIST: file already exists, open '/x'"},
		{errors.New("disk on fire"), "disk on fire"},
	} {
		if got := Message(c.err, "open", "/x"); got != c.want {
			t.Errorf("%v: %q, want %q", c.err, got, c.want)
		}
	}
}
