package devices

import (
	"context"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// The devices of a strategy are all of them or an error. The list also says
// whether an account sees everything the strategy applies to.
func TestTheDevicesOfAStrategyAreAllOrAnError(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		ctx := context.Background()
		exec := func(query string) {
			t.Helper()
			if _, err := db.Exec(ctx, query); err != nil {
				t.Fatal(err)
			}
		}
		exec(`INSERT INTO strategies (guid, name) VALUES ('st-1', 'Field staff')`)
		exec(`INSERT INTO peers (id, uuid, guid) VALUES ('900100001', 'u-1', 'guid-1'), ('900100002', 'u-2', 'guid-2')`)
		exec(`INSERT INTO strategy_assignments (target_type, target_key, strategy_guid) VALUES ('peer', 'guid-1', 'st-1'), ('peer', 'guid-2', 'st-1'), ('peer', 'guid-gone', 'st-1')`)
		refs, err := assignmentDisplayRefs(ctx, db, "st-1")
		if err != nil {
			t.Fatal(err)
		}
		if ids, _ := refs.Get("peer_ids").([]any); len(ids) != 2 {
			t.Fatalf("devices %v, want the two that exist", ids)
		}
		exec(`ALTER TABLE peers RENAME TO peers_away`)
		if refs, err := assignmentDisplayRefs(ctx, db, "st-1"); err == nil {
			t.Errorf("the devices can't be read, and the list is %v", refs.Get("peer_ids"))
		}
	})
}
