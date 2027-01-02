package devicegroups_test

import (
	"context"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/devicegroups"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// The online status sync runs every 15 seconds. With no stale device it
// leaves the console's write connection alone, so a lock another
// connection holds on the SQLite file doesn't park it and every other
// write behind it (#1123). With a stale device it still sets it offline.
func TestStaleSweepWithNothingStaleLeavesTheWriterAlone(t *testing.T) {
	db := storetest.Migrated(t)
	exec(t, db, `INSERT INTO peer (id, status_online, last_online) VALUES ('fresh', 1, datetime('now'))`)
	s := devicegroups.New(devicegroups.Options{DB: db})
	ctx := context.Background()

	release := storetest.HoldFile(t, db)
	storetest.AtOnce(t, "the stale device sweep", func() error {
		_, err := s.CleanupStaleOnlinePeers(ctx, 90)
		return err
	})
	release()

	exec(t, db, `INSERT INTO peer (id, status_online, last_online) VALUES ('stale', 1, datetime('now', '-1000 seconds'))`)
	changed, err := s.CleanupStaleOnlinePeers(ctx, 90)
	if err != nil || changed != 1 {
		t.Fatalf("sweep with a stale device: %d changed, %v; want 1", changed, err)
	}
}
