package console

import (
	"context"
	"errors"
	"io/fs"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
)

// A console whose account may not make its folder starts without it. Any other
// reason stops the start, so nothing makes the folder with other rights.
func TestAConsoleWithoutItsFolder(t *testing.T) {
	defer func(f func(string) error) { makeDefault = f }(makeDefault)
	reason := error(&fs.PathError{Op: "mkdir", Path: "the folder", Err: fs.ErrPermission})
	asked := ""
	makeDefault = func(dir string) error {
		asked = dir
		return reason
	}
	w := newWorld(t, setup{configure: func(c *config.Config) { c.ConsoleDir = "the folder" }})
	if asked != "the folder" {
		t.Errorf("asked for %q", asked)
	}
	reason = errors.New("the disk is full")
	if _, err := New(context.Background(), Options{Config: w.s.cfg, Store: w.db}); !errors.Is(err, reason) {
		t.Errorf("got %v, want %v", err, reason)
	}
}
