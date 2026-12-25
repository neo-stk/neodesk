package remoterelay

import (
	"context"
	"fmt"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// The device a viewer asks for has the tags of the server's table and the
// folder it is assigned to, also when the console's copy is older: the
// account's device scope goes by both.
func TestDeviceHasTheTagsAndFolderInForce(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		storetest.GoServer(t, db)
		s := New(Options{DB: db})
		exec := func(query string) {
			t.Helper()
			if _, err := db.Exec(ctx, query); err != nil {
				t.Fatalf("%s: %v", query, err)
			}
		}
		exec(`INSERT INTO peers (id, tags) VALUES ('dev-1', 'printer')`)
		if _, err := s.Device(ctx, "dev-1"); err != nil {
			t.Fatal(err)
		}
		exec(`UPDATE peers SET tags = 'office' WHERE id = 'dev-1'`)
		exec(`INSERT INTO folders (id, name) VALUES (7, 'Lab')`)
		exec(`INSERT INTO device_folder_assignments (device_id, folder_id) VALUES ('dev-1', 7)`)
		device, err := s.Device(ctx, "dev-1")
		if err != nil || device == nil {
			t.Fatalf("the device: %v, %v", device, err)
		}
		if got := fmt.Sprint(device.Get("tags"), device.Get("folder_id")); got != "[office] 7" {
			t.Errorf("tags and folder: %s, want [office] 7", got)
		}
	})
}
