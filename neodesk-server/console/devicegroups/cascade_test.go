package devicegroups_test

import (
	"context"
	"sync"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// idWorld is the server and the console on one database, with devices that
// have rows of their own in the console's tables.
type idWorld struct {
	t   *testing.T
	db  *store.DB
	gdb db.Database
}

// device lets a device of this name join under id, and the lists show it.
// Its rows name it.
func (w *idWorld) device(name, id string) {
	w.t.Helper()
	if err := w.gdb.UpsertPeer(&db.Peer{ID: id, UUID: name, Hostname: name, Status: "ONLINE"}); err != nil {
		w.t.Fatal(err)
	}
	w.rows(name, id)
	w.lists()
}

// rows writes what the console keeps of a device: a table with one row for
// each, and one with many.
func (w *idWorld) rows(name, id string) {
	w.t.Helper()
	exec(w.t, w.db, `INSERT INTO peer_sysinfo (peer_id, hostname) VALUES (?, ?) ON CONFLICT (peer_id) DO UPDATE SET hostname = excluded.hostname`, id, name)
	exec(w.t, w.db, `INSERT INTO audit_alarms (peer_id, alarm_name, alarm_type) VALUES (?, ?, 1)`, id, name)
}

func (w *idWorld) change(from, to string) {
	w.t.Helper()
	if err := w.gdb.ChangePeerID(from, to, "panel"); err != nil {
		w.t.Fatalf("change %s to %s: %v", from, to, err)
	}
}

// lists reads the device list in four consoles at once, each for the first
// time: so none leaves the copy of the server's devices to another.
func (w *idWorld) lists() {
	w.t.Helper()
	var wg sync.WaitGroup
	for range 4 {
		s := newService(w.t, w.db)
		wg.Go(func() {
			if _, err := s.AllPeers(context.Background()); err != nil {
				w.t.Errorf("read the list: %v", err)
			}
		})
	}
	wg.Wait()
}

// holds checks whose rows stand under id, "" for nobody's.
func (w *idWorld) holds(id, name string) {
	w.t.Helper()
	for _, of := range []string{`SELECT hostname FROM peer_sysinfo WHERE peer_id = ?`, `SELECT alarm_name FROM audit_alarms WHERE peer_id = ?`} {
		rows, err := w.db.Query(context.Background(), of, id)
		if err != nil {
			w.t.Fatal(err)
		}
		got := ""
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				w.t.Fatal(err)
			}
			got += n
		}
		rows.Close()
		if got != name {
			w.t.Errorf("under %s stands %q, want %q (%s)", id, got, name, of)
		}
	}
}

// TestRowsFollowTheirDevice: whatever IDs devices change to and take over,
// the console's rows stay with the device they are of, without a report to
// the console and however often the list is read.
func TestRowsFollowTheirDevice(t *testing.T) {
	for name, run := range map[string]func(w *idWorld){
		"a change": func(w *idWorld) {
			w.device("first", "DEVICEA")
			w.change("DEVICEA", "DEVICEB")
			w.lists()
			w.holds("DEVICEB", "first")
			w.holds("DEVICEA", "")
		},
		"another device takes the old ID": func(w *idWorld) {
			w.device("first", "DEVICEA")
			w.device("second", "DEVICEC")
			w.change("DEVICEA", "DEVICEB")
			w.change("DEVICEC", "DEVICEA")
			w.lists()
			w.holds("DEVICEA", "second")
			w.holds("DEVICEB", "first")
		},
		"the device that took it is gone": func(w *idWorld) {
			w.device("first", "DEVICEA")
			w.device("second", "DEVICEC")
			w.change("DEVICEA", "DEVICEB")
			w.change("DEVICEC", "DEVICEA")
			w.lists()
			w.change("DEVICEA", "DEVICED")
			// What was under way is written after the change
			w.rows("late", "DEVICEA")
			exec(w.t, w.db, `INSERT INTO peer (id) VALUES ('DEVICEA')`)
			w.lists()
			w.holds("DEVICEB", "first")
			w.holds("DEVICED", "second")
			w.holds("DEVICEA", "late")
		},
		"the device that took it is in the bin": func(w *idWorld) {
			w.device("first", "DEVICEA")
			w.device("second", "DEVICEC")
			w.change("DEVICEA", "DEVICEB")
			w.change("DEVICEC", "DEVICEA")
			w.lists()
			if err := w.gdb.DeletePeer("DEVICEA"); err != nil {
				w.t.Fatal(err)
			}
			w.lists()
			w.holds("DEVICEA", "second")
			w.holds("DEVICEB", "first")
			var n int
			if err := w.db.QueryRow(context.Background(), `SELECT COUNT(*) FROM peer WHERE id = 'DEVICEA'`).Scan(&n); err != nil || n != 1 {
				w.t.Errorf("the console has %d rows of the device in the bin, %v; want 1", n, err)
			}
		},
		"a chain": func(w *idWorld) {
			w.device("first", "DEVICEA")
			w.change("DEVICEA", "DEVICEB")
			w.change("DEVICEB", "DEVICEC")
			w.lists()
			w.holds("DEVICEC", "first")
			w.holds("DEVICEA", "")
			w.holds("DEVICEB", "")
		},
		"there and back": func(w *idWorld) {
			w.device("first", "DEVICEA")
			w.change("DEVICEA", "DEVICEB")
			w.lists()
			w.holds("DEVICEB", "first")
			w.change("DEVICEB", "DEVICEA")
			w.lists()
			w.holds("DEVICEA", "first")
			w.holds("DEVICEB", "")
		},
		"two devices swap": func(w *idWorld) {
			w.device("first", "DEVICEA")
			w.device("second", "DEVICEB")
			w.change("DEVICEA", "DEVICET")
			w.change("DEVICEB", "DEVICEA")
			w.change("DEVICET", "DEVICEB")
			w.lists()
			w.holds("DEVICEA", "second")
			w.holds("DEVICEB", "first")
		},
	} {
		t.Run(name, func(t *testing.T) {
			storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
				run(&idWorld{t: t, db: sdb, gdb: storetest.GoServer(t, sdb)})
			})
		})
	}
}

// TestAChangeThatFailsLeavesTheID: when the rows of one table can't move,
// the device keeps its ID and all its rows.
func TestAChangeThatFailsLeavesTheID(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		w := &idWorld{t: t, db: sdb, gdb: storetest.GoServer(t, sdb)}
		w.device("first", "DEVICEA")
		if sdb.IsPostgres() {
			exec(t, sdb, `CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RAISE EXCEPTION ''refused''; END'`)
			exec(t, sdb, `CREATE TRIGGER refuse BEFORE UPDATE ON audit_alarms FOR EACH ROW EXECUTE FUNCTION refuse()`)
		} else {
			exec(t, sdb, `CREATE TRIGGER refuse BEFORE UPDATE ON audit_alarms BEGIN SELECT RAISE(ABORT, 'refused'); END`)
		}
		if err := w.gdb.ChangePeerID("DEVICEA", "DEVICEB", "panel"); err == nil {
			t.Error("the change went through although the rows of a table didn't move")
		}
		for id, want := range map[string]bool{"DEVICEA": true, "DEVICEB": false} {
			if p, err := w.gdb.GetPeer(id); err != nil || (p != nil) != want {
				t.Errorf("device %s: %v, %v", id, p, err)
			}
		}
		if h, err := w.gdb.GetIDChangeHistory("DEVICEA"); err != nil || len(h) != 0 {
			t.Errorf("the history has %d changes, %v", len(h), err)
		}
		w.holds("DEVICEA", "first")
		w.holds("DEVICEB", "")
		exec(t, sdb, sdb.Pick(`DROP TRIGGER refuse`, `DROP TRIGGER refuse ON audit_alarms`))
		w.change("DEVICEA", "DEVICEB")
		w.holds("DEVICEB", "first")
	})
}
