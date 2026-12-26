package webui

import (
	"io"
	"log"
	"os"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/testlog"
)

// The host logs every error it answers. Tests keep the log quiet and read
// it through captureLog when the lines matter.
func TestMain(m *testing.M) {
	log.SetOutput(io.Discard)
	os.Exit(m.Run())
}

// captureLog collects what is logged until the test ends.
func captureLog(t *testing.T) *testlog.Buffer {
	t.Helper()
	out := &testlog.Buffer{}
	log.SetOutput(out)
	t.Cleanup(func() { log.SetOutput(io.Discard) })
	return out
}
