package session

import (
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// The session clean-up with nothing past a limit and nothing old leaves
// the console's write connection alone, so a lock another connection
// holds on the SQLite file doesn't park it (#1123). A session that goes
// idle is still ended at the next run.
func TestCleanupWithNothingStaleLeavesTheWriterAlone(t *testing.T) {
	db := storetest.SQLite(t)
	f := newFixture(t, db)
	now := f.clock.Now().UnixMilli()
	f.mustSet("live", record{json: `{"cookie":{}}`, expiresAt: now + 3_600_000, createdAt: now - 1000, lastActivityAt: now - 1000, userID: int64(1)})

	release := storetest.HoldFile(t, db)
	storetest.AtOnce(t, "the session clean-up", func() error { return f.m.Cleanup(ctx) })
	release()

	f.clock.Advance(time.Duration(f.m.policy.IdleTimeoutMs+60_000) * time.Millisecond)
	if err := f.m.Cleanup(ctx); err != nil {
		t.Fatal(err)
	}
	if row := f.row("live"); row == nil || row.active || row.reason.String != ReasonIdle {
		t.Fatalf("the idle session after the clean-up: %+v, want ended as idle", row)
	}
}
