package authn

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// TestFailureLimitIsTold: a failed sign-in that leaves an account name at
// MaxFailedAttempts failures (from any addresses), or an address at
// IPRateLimit failures (for any names), within the window tells
// OnFailureLimit; failures below the limits and successes tell nothing.
// The console's security alert for repeated failed sign-ins hangs on it.
func TestFailureLimitIsTold(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s, _, _ := testService(t, db, func(o *Options) {
			o.Settings = Settings{MaxFailedAttempts: 3, LockoutMinutes: 15, IPRateLimit: 5, AttemptWindowMinutes: 15}
		})
		var mu sync.Mutex
		var told []FailureLimit
		s.OnFailureLimit(func(_ context.Context, l FailureLimit) {
			mu.Lock()
			defer mu.Unlock()
			told = append(told, l)
		})
		record := func(name, ip string, success bool) {
			t.Helper()
			if err := s.RecordAttempt(ctx, name, ip, success); err != nil {
				t.Fatal(err)
			}
		}
		take := func() []FailureLimit {
			mu.Lock()
			defer mu.Unlock()
			out := told
			told = nil
			return out
		}

		// Two failures of alice from two addresses and a success: below
		record("alice", "198.51.100.1", false)
		record("alice", "198.51.100.2", false)
		record("alice", "198.51.100.2", true)
		if got := take(); len(got) != 0 {
			t.Fatalf("below the limits: told %+v", got)
		}
		// The third failure of the name, from a third address, reaches it
		record("alice", "198.51.100.3", false)
		got := take()
		if len(got) != 1 || got[0].Account != "alice" || got[0].Address != "" || got[0].Failures != 3 || got[0].WindowMinutes != 15 {
			t.Fatalf("alice at the limit: told %+v", got)
		}

		// Five failures for five names from one address reach its limit
		for i := 0; i < 4; i++ {
			record(fmt.Sprintf("user%d", i), "203.0.113.9", false)
		}
		if got := take(); len(got) != 0 {
			t.Fatalf("four failures from the address: told %+v", got)
		}
		record("user4", "203.0.113.9", false)
		got = take()
		if len(got) != 1 || got[0].Address != "203.0.113.9" || got[0].Account != "" || got[0].Failures != 5 {
			t.Fatalf("the address at its limit: told %+v", got)
		}
	})
}
