package console

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
)

// A port of the console that is taken stops the start with
// ErrDefaultPortTaken only when CONSOLE_PORT was not set: the server then
// runs without its console, next to an older console that still holds the
// port (DECISIONS A62). With CONSOLE_PORT set it is the ordinary error.
func TestATakenPortGivesWayOnlyWithoutConsolePort(t *testing.T) {
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	port := held.Addr().(*net.TCPAddr).Port

	for _, unset := range []bool{true, false} {
		s := newWorld(t, setup{configure: func(c *config.Config) {
			c.Port, c.PortUnset, c.EnvPath, c.Getenv = port, unset, filepath.Join(c.DataDir, ".env"), testEnv
		}}).s
		err := s.Start(context.Background())
		s.Stop()
		if err == nil {
			t.Fatalf("PortUnset %v: the console started on a taken port", unset)
		}
		if errors.Is(err, ErrDefaultPortTaken) != unset {
			t.Errorf("PortUnset %v: error %v, ErrDefaultPortTaken %v", unset, err, errors.Is(err, ErrDefaultPortTaken))
		}
		if s.Addr() != "" {
			t.Errorf("PortUnset %v: still listening on %s", unset, s.Addr())
		}
	}
}
