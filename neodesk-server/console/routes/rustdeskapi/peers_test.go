package rustdeskapi

import (
	"context"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// TestTheListLeavesRowsToTheirDevice: a device that has an ID another one
// had before keeps its rows when the apps read their list, also in the bin.
func TestTheListLeavesRowsToTheirDevice(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		ctx := context.Background()
		gdb := storetest.GoServer(t, sdb)
		list := func() {
			t.Helper()
			s := &clientStore{db: sdb, now: time.Now}
			if _, err := s.allPeers(ctx); err != nil {
				t.Fatal(err)
			}
		}
		for name, id := range map[string]string{"first": "DEVICEA", "second": "DEVICEC"} {
			if err := gdb.UpsertPeer(&db.Peer{ID: id, UUID: name, Status: "ONLINE"}); err != nil {
				t.Fatal(err)
			}
			if _, err := sdb.Exec(ctx, `INSERT INTO peer_sysinfo (peer_id, hostname) VALUES (?, ?)`, id, name); err != nil {
				t.Fatal(err)
			}
		}
		list()
		for _, change := range [][2]string{{"DEVICEA", "DEVICEB"}, {"DEVICEC", "DEVICEA"}} {
			if err := gdb.ChangePeerID(change[0], change[1], "panel"); err != nil {
				t.Fatal(err)
			}
		}
		check := func(when string) {
			t.Helper()
			for id, want := range map[string]string{"DEVICEA": "second", "DEVICEB": "first"} {
				var got string
				var listed int
				if err := sdb.QueryRow(ctx, `SELECT hostname, (SELECT COUNT(*) FROM peer WHERE id = ?) FROM peer_sysinfo WHERE peer_id = ?`, id, id).Scan(&got, &listed); err != nil || got != want || listed != 1 {
					t.Errorf("%s, under %s stands %q with %d rows in the console's list, %v; want %q with 1", when, id, got, listed, err, want)
				}
			}
		}
		list()
		check("after the changes")
		if err := gdb.DeletePeer("DEVICEA"); err != nil {
			t.Fatal(err)
		}
		list()
		check("with one in the bin")
	})
}
