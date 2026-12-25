package store_test

import (
	"context"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// TestReferencesTakeTheBestMatch: an account goes by its guid, then its user
// name, then its id; a device group goes by its guid before its name.
func TestReferencesTakeTheBestMatch(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		for _, q := range []string{
			`INSERT INTO users (id, username, password_hash, role, guid) VALUES (100, 'zoe', 'x', 'viewer', 'g-zoe'), (101, 'g-bob', 'x', 'viewer', 'g-other'),
				(200, '100', 'x', 'viewer', 'g-hundred'), (201, 'bob', 'x', 'viewer', 'g-bob')`,
			`INSERT INTO device_groups (id, guid, name) VALUES (1001, 'dg-1', 'dg-2'), (1002, 'dg-2', 'Lab')`,
		} {
			if _, err := db.Exec(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		for ref, want := range map[string]int64{"100": 200, "g-bob": 201, "zoe": 100, "201": 201} {
			if id, _, err := store.UserOfReference(ctx, db, ref); err != nil || id != want {
				t.Errorf("account %q: %d, %v; want %d", ref, id, err, want)
			}
		}
		for ref, want := range map[string]string{"dg-2": "dg-2", "Lab": "dg-2", "dg-1": "dg-1"} {
			if guid, err := store.DeviceGroupOfReference(ctx, db, ref); err != nil || guid != want {
				t.Errorf("device group %q: %s, %v; want %s", ref, guid, err, want)
			}
		}
	})
}
