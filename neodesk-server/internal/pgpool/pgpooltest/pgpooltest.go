// Package pgpooltest runs the tests of the packages that import it with
// one PostgreSQL connection per server when NEODESK_TEST_POSTGRES_ONE_CONN
// is set. Code that queries while its rows are open, or asks the pool for
// a connection within a transaction, then stands still at its first call
// instead of on a busy server only, and the test binary ends with the
// stacks of all goroutines.
package pgpooltest

import (
	"fmt"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/pgpool"
)

// Env is the environment variable that asks for one connection.
const Env = "NEODESK_TEST_POSTGRES_ONE_CONN"

func init() {
	if os.Getenv(Env) == "" {
		return
	}
	pgpool.DefaultConns = func() int32 { return 1 }
	pgpool.WaitLimit = 15 * time.Second
	pgpool.Late = func(line, _ string) {
		stacks := make([]byte, 4<<20)
		stacks = stacks[:runtime.Stack(stacks, true)]
		fmt.Fprintf(os.Stderr, "%s\nThe only connection is held by one of these, most likely by the one that waits:\n\n%s\n", line, stacks)
		os.Exit(2)
	}
}

// NeedsTwo skips a test that needs two connections at once when the run
// has one. why says what for.
func NeedsTwo(t testing.TB, why string) {
	t.Helper()
	if os.Getenv(Env) != "" {
		t.Skip("needs two connections: " + why)
	}
}
