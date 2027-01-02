package console

import (
	"context"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// A table can change while the server runs: an update's migration does it, or
// another server on the same PostgreSQL. The next device that gets another ID
// takes its rows along in a table that is new, and a table or a column that is
// gone doesn't stop it.
func TestDeviceIDsWhenATableChangesWhileTheServerRuns(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		gdb := storetest.GoServer(t, sdb)
		if err := gdb.UpsertPeer(&db.Peer{ID: "SCHEMA0", UUID: "u", Status: "ONLINE"}); err != nil {
			t.Fatal(err)
		}
		// The other connection changes the tables
		do := func(query string, args ...any) {
			t.Helper()
			if _, err := sdb.Exec(context.Background(), query, args...); err != nil {
				t.Fatal(err)
			}
		}
		id := "SCHEMA0"
		change := func(to string) {
			t.Helper()
			if err := gdb.ChangePeerID(id, to, "test"); err != nil {
				t.Fatalf("%s to %s: %v", id, to, err)
			}
			id = to
		}
		device := func(column, want string) {
			t.Helper()
			var got string
			if err := sdb.QueryRow(context.Background(), `SELECT `+column+` FROM dlp_events`).Scan(&got); err != nil || got != want {
				t.Errorf("the event is of %q (%v), want %q", got, err, want)
			}
		}

		do(`DROP TABLE dlp_events`)
		change("SCHEMA1")

		do(`CREATE TABLE dlp_events (device_id TEXT)`)
		do(`INSERT INTO dlp_events (device_id) VALUES (?)`, id)
		change("SCHEMA2")
		device("device_id", "SCHEMA2")

		do(`ALTER TABLE dlp_events RENAME COLUMN device_id TO computer`)
		change("SCHEMA3")
		device("computer", "SCHEMA2")

		do(`ALTER TABLE dlp_events ADD COLUMN device_id TEXT`)
		do(`UPDATE dlp_events SET device_id = ?`, id)
		change("SCHEMA4")
		device("device_id", "SCHEMA4")

		// So do a registration and a final delete
		do(`DROP TABLE dlp_events`)
		if err := gdb.UpsertPeer(&db.Peer{ID: "SCHEMA9", UUID: "u", Status: "ONLINE"}); err != nil {
			t.Error(err)
		}
		do(`CREATE TABLE dlp_events (device_id TEXT)`)
		do(`INSERT INTO dlp_events (device_id) VALUES (?)`, id)
		if err := gdb.HardDeletePeer(id); err != nil {
			t.Error(err)
		}
		var left int
		if err := sdb.QueryRow(context.Background(), `SELECT COUNT(*) FROM dlp_events`).Scan(&left); err != nil || left != 0 {
			t.Errorf("%d events of the deleted device are left (%v)", left, err)
		}
		do(`DROP TABLE dlp_events`)
		if err := gdb.HardDeletePeer("SCHEMA9"); err != nil {
			t.Error(err)
		}
	})
}
