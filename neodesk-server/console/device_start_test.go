package console

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// startWorld is the server and the console on one database.
type startWorld struct {
	t   *testing.T
	db  *store.DB
	gdb db.Database
}

func eachStartWorld(t *testing.T, fn func(w *startWorld)) {
	t.Helper()
	storetest.EachMigrated(t, func(t *testing.T, sdb *store.DB) {
		_, gdb, _ := apiWorld(t, sdb, true)
		fn(&startWorld{t: t, db: sdb, gdb: gdb})
	})
}

func (w *startWorld) join(id, uuid string) {
	w.t.Helper()
	if err := w.gdb.UpsertPeer(&db.Peer{ID: id, UUID: uuid, Hostname: uuid, Status: "ONLINE"}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *startWorld) exec(query string, args ...any) {
	w.t.Helper()
	if _, err := w.db.Exec(context.Background(), query, args...); err != nil {
		w.t.Fatalf("%s: %v", query, err)
	}
}

func (w *startWorld) want(what string, want int, query string, args ...any) {
	w.t.Helper()
	var n int
	if err := w.db.QueryRow(context.Background(), query, args...).Scan(&n); err != nil || n != want {
		w.t.Errorf("%s: %d, %v; want %d", what, n, err, want)
	}
}

// TestASignInOwnsItsOwnComputer: the account signed in on a computer is the
// owner of its device.
func TestASignInOwnsItsOwnComputer(t *testing.T) {
	const machine = "0123456789abcdef"
	stored, sent := hex.EncodeToString([]byte(machine)), base64.StdEncoding.EncodeToString([]byte(machine))
	eachStartWorld(t, func(w *startWorld) {
		for id, c := range map[string]struct{ signedIn, owner string }{
			"SAMEMACH": {sent, "e2e_operator"}, "OTHERMAC": {base64.StdEncoding.EncodeToString([]byte("fedcba9876543210")), ""}, "NOUUIDID": {"", "e2e_operator"},
		} {
			w.exec(`INSERT INTO client_sessions (token_hash, user_id, client_id, client_uuid, expires_at) VALUES (?, 5, ?, ?, '2099-01-01 00:00:00')`, id, id, c.signedIn)
			w.join(id, stored)
			db.ApplyActiveSessionOwner(w.gdb, id, stored)
			if p, err := w.gdb.GetPeer(id); err != nil || p == nil || p.User != c.owner {
				t.Errorf("%s belongs to %+v, %v; want %q", id, p, err, c.owner)
			}
		}
	})
}

// TestTheSameComputerIsTheUsersAgain: a device that was deleted for good and
// registers again from the same computer belongs to the account that is still
// signed in there. Another computer with the ID belongs to nobody, and a new
// sign-in ends the one from before.
func TestTheSameComputerIsTheUsersAgain(t *testing.T) {
	machine, other := "0123456789abcdef", "fedcba9876543210"
	sent := base64.StdEncoding.EncodeToString([]byte(machine))
	eachStartWorld(t, func(w *startWorld) {
		for id, c := range map[string]struct {
			machine, owner string
			known          bool
		}{
			"SAME_ONE": {machine, "e2e_operator", false}, "OTHERONE": {other, "", false}, "KNOWNONE": {machine, "e2e_operator", true},
		} {
			w.join(id, hex.EncodeToString([]byte(machine)))
			// The other one is from before too, and its ID only looks alike
			for _, client := range []string{id, "old:" + strings.ReplaceAll(id, "_", "X") + "2:1"} {
				w.exec(`INSERT INTO client_sessions (token_hash, user_id, client_id, client_uuid, expires_at) VALUES (?, 5, ?, ?, '2099-01-01 00:00:00')`, client, client, sent)
			}
			if err := w.gdb.HardDeletePeer(id); err != nil {
				t.Fatal(err)
			}
			if c.known {
				w.exec(`INSERT INTO peer (id, uuid) VALUES (?, 'u')`, id)
			}
			stored := hex.EncodeToString([]byte(c.machine))
			w.join(id, stored)
			again := 0
			if c.owner != "" {
				again = 1
			}
			w.want("sign-ins with the ID "+id, again, `SELECT COUNT(*) FROM client_sessions WHERE client_id = ?`, id)
			db.ApplyActiveSessionOwner(w.gdb, id, stored)
			if p, err := w.gdb.GetPeer(id); err != nil || p == nil || p.User != c.owner {
				t.Errorf("%s belongs to %+v, %v; want %q", id, p, err, c.owner)
			}
			if err := w.gdb.RevokeClientSessionsForDevice(5, id, sent); err != nil {
				t.Fatal(err)
			}
			w.want("sign-ins from before on "+id, 0, `SELECT COUNT(*) FROM client_sessions WHERE token_hash = ? AND revoked = `+w.db.Pick("0", "FALSE"), id)
		}
		w.want("sign-ins of the other IDs", 3, `SELECT COUNT(*) FROM client_sessions WHERE token_hash LIKE '%2:1' AND client_id = token_hash AND revoked = `+w.db.Pick("0", "FALSE"))
	})
}

// TestWhatAnEnrollmentWroteStays: the folder, the groups and the approval a
// device got before it first connects are its own, and so are the tickets of
// one that registered with the console first.
func TestWhatAnEnrollmentWroteStays(t *testing.T) {
	eachStartWorld(t, func(w *startWorld) {
		w.exec(`INSERT INTO folders (id, name) VALUES (1, 'Lab')`)
		w.exec(`INSERT INTO device_folder_assignments (device_id, folder_id) VALUES ('NEWDEVICE', 1)`)
		w.exec(`INSERT INTO pending_registrations (device_id, status) VALUES ('NEWDEVICE', 'approved')`)
		w.join("NEWDEVICE", "first")
		w.want("folders of the new device", 1, `SELECT COUNT(*) FROM device_folder_assignments WHERE device_id = 'NEWDEVICE'`)
		w.want("approvals of the new device", 1, `SELECT COUNT(*) FROM pending_registrations WHERE device_id = 'NEWDEVICE'`)

		w.exec(`INSERT INTO peer (id, uuid) VALUES ('CONSOLE1', 'u')`)
		w.exec(`INSERT INTO tickets (title, created_by, device_id) VALUES ('Help', 'x', 'CONSOLE1')`)
		w.join("CONSOLE1", "u")
		w.want("tickets of the device the console knew", 1, `SELECT COUNT(*) FROM tickets WHERE device_id = 'CONSOLE1'`)
	})
}

// TestJoinRequestsOfADeletedDevice: a decision to take a device goes with it
// when it is deleted for good, a refusal holds.
func TestJoinRequestsOfADeletedDevice(t *testing.T) {
	eachStartWorld(t, func(w *startWorld) {
		for id, left := range map[string]int{"approved": 0, "pending": 0, "rejected": 1} {
			device := strings.ToUpper(id)
			w.join(device, "u")
			w.exec(`INSERT INTO pending_registrations (device_id, status) VALUES (?, ?)`, device, id)
			for _, status := range []string{"approved", "rejected"} {
				if status == id {
					if err := w.gdb.SetConfig("enrollment_decision_"+device, `{"device_id":"`+device+`","status":"`+status+`"}`); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := w.gdb.HardDeletePeer(device); err != nil {
				t.Fatal(err)
			}
			w.want("registrations "+id, left, `SELECT COUNT(*) FROM pending_registrations WHERE device_id = ?`, device)
			w.want("decisions "+id, left, `SELECT COUNT(*) FROM server_config WHERE key = ?`, "enrollment_decision_"+device)
		}
	})
}

// TestAListOfDevicesMeansTheDevice: a fleet task is for the device it was
// made for, not for the next one with its ID.
func TestAListOfDevicesMeansTheDevice(t *testing.T) {
	eachStartWorld(t, func(w *startWorld) {
		w.join("DEVICEA", "first")
		w.join("DEVICEC", "other")
		w.exec(`INSERT INTO fleet_tasks (name, type, targets, created_at, updated_at) VALUES ('Clean', 'script', 'DEVICEA, DEVICEC', '2026-12-01T00:00:00Z', '2026-12-01T00:00:00Z')`)
		if err := w.gdb.HardDeletePeer("DEVICEA"); err != nil {
			t.Fatal(err)
		}
		w.join("DEVICEA", "second")
		var targets string
		if err := w.db.QueryRow(context.Background(), `SELECT targets FROM fleet_tasks WHERE name = 'Clean'`).Scan(&targets); err != nil {
			t.Fatal(err)
		}
		if parts := db.SplitFleetTargets(targets); len(parts) != 2 || parts[0] == "DEVICEA" || parts[1] != "DEVICEC" {
			t.Errorf("the task is for %q", targets)
		}
	})
}

// TestFormerIDsAreClearedOnce: the first start with this version clears what
// earlier ones left under an ID that no device has since a delete or a
// change. What was made later, or may belong to a device, stays, and so does
// what people read.
func TestFormerIDsAreClearedOnce(t *testing.T) {
	const before, gone, after = "2026-12-01 10:00:00", "2026-12-10 10:00:00", "2026-12-20 10:00:00"
	eachStartWorld(t, func(w *startWorld) {
		w.exec(`INSERT INTO device_groups (id, guid, name) VALUES (900, 'g900', 'Lab')`)
		left := map[string]int{"CHANGED": 0, "DELETED": 0, "MADELATE": 1, "NOTIME": 1, "LETIN": 1, "WAITS": 1, "INBIN": 1, "NOTHING": 1}
		for id := range left {
			made := any(before)
			switch id {
			case "MADELATE":
				made = after
			case "NOTIME":
				made = w.db.Pick("some day", "infinity")
			case "LETIN":
				w.exec(`INSERT INTO device_tokens (token_hash, peer_id, status, created_by, created_at) VALUES (?, ?, 'active', 'admin', ?)`, id, id, after)
			case "WAITS":
				w.exec(`INSERT INTO server_config (key, value) VALUES (?, '{}')`, "pending_device_"+id)
			case "INBIN":
				w.join(id, "u")
				if err := w.gdb.DeletePeer(id); err != nil {
					t.Fatal(err)
				}
			}
			switch id {
			case "CHANGED":
				w.exec(`INSERT INTO id_change_history (old_id, new_id, changed_at) VALUES (?, 'ANOTHER', ?)`, id, gone)
			case "NOTHING":
			default:
				w.exec(`INSERT INTO server_events (action, target, created_at) VALUES ('peer_deleted', ?, ?)`, id, gone)
			}
			w.exec(`INSERT INTO device_group_members (device_group_id, peer_id, created_at) VALUES (900, ?, ?)`, id, made)
			w.exec(`INSERT INTO tickets (title, created_by, device_id) VALUES ('Help', 'x', ?)`, id)
			w.exec(`INSERT INTO client_sessions (token_hash, user_id, client_id, client_uuid, expires_at, created_at) VALUES (?, 5, ?, 'u', '2099-01-01 00:00:00', ?)`, id, id, before)
		}
		members := `SELECT COUNT(*) FROM device_group_members WHERE peer_id = ?`
		noted := `SELECT COUNT(*) FROM server_config WHERE key = 'former_ids_cleared'`
		start := func() {
			t.Helper()
			if err := w.gdb.Migrate(); err != nil {
				t.Fatalf("the server doesn't start: %v", err)
			}
		}

		// A start at which it fails changes nothing
		w.exec(`DELETE FROM server_config WHERE key = 'former_ids_cleared'`)
		if w.db.IsPostgres() {
			w.exec(`CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN RAISE EXCEPTION ''refused''; END'`)
			w.exec(`CREATE TRIGGER refuse BEFORE DELETE ON device_group_members FOR EACH ROW EXECUTE FUNCTION refuse()`)
		} else {
			w.exec(`CREATE TRIGGER refuse BEFORE DELETE ON device_group_members BEGIN SELECT RAISE(ABORT, 'refused'); END`)
		}
		start()
		w.want("rows of CHANGED after the failure", 1, members, "CHANGED")
		w.want("sign-ins that name CHANGED after the failure", 1, `SELECT COUNT(*) FROM client_sessions WHERE client_id = 'CHANGED'`)
		w.want("notes that it ran after the failure", 0, noted)
		w.exec(w.db.Pick(`DROP TRIGGER refuse`, `DROP TRIGGER refuse ON device_group_members`))

		start()
		for id, want := range left {
			w.want("rows of "+id, want, members, id)
			w.want("tickets of "+id, 1, `SELECT COUNT(*) FROM tickets WHERE device_id = ?`, id)
		}
		w.want("sign-ins that go on", len(left), `SELECT COUNT(*) FROM client_sessions WHERE revoked = `+w.db.Pick("0", "FALSE"))
		w.want("sign-ins that name CHANGED", 0, `SELECT COUNT(*) FROM client_sessions WHERE client_id = 'CHANGED'`)
		w.want("notes that it ran", 1, noted)

		w.exec(`INSERT INTO device_group_members (device_group_id, peer_id, created_at) VALUES (900, 'CHANGED', ?)`, before)
		start()
		w.want("rows of CHANGED after another start", 1, members, "CHANGED")
	})
}
