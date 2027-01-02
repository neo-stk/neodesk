package db

import "testing"

// The one-time backfill writes a former_peer_ids row for every ID no device
// has now — from the rename history and the audit log (a delete, a revoke, a
// change) — holding just the ID and the time it was given up, no key. It runs
// on both databases (the time stays in SQL, so PostgreSQL's TIMESTAMPTZ is
// never scanned into a string) and only once, by its own marker, so a released
// ID does not come back. A failure of the fill shows here, not only in the
// log, because the rows would be missing.
func TestBackfillFillsFreedIDs(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		// The console keeps server_events; in a db-only test we make it.
		execEither(t, store,
			`CREATE TABLE IF NOT EXISTS server_events (id INTEGER PRIMARY KEY, action TEXT NOT NULL, target TEXT NOT NULL DEFAULT '', created_at TEXT)`,
			`CREATE TABLE IF NOT EXISTS server_events (id BIGSERIAL PRIMARY KEY, action TEXT NOT NULL, target TEXT NOT NULL DEFAULT '', created_at TIMESTAMPTZ)`)

		// A change PCERT1 -> QCERT2, QCERT2 a live device now.
		execEither(t, store, `INSERT INTO peers (id, uuid, pk) VALUES ('QCERT2', 'u1', ?)`, `INSERT INTO peers (id, uuid, pk) VALUES ('QCERT2', 'u1', $1)`, []byte("key-cert"))
		execEither(t, store, `INSERT INTO id_change_history (old_id, new_id) VALUES ('PCERT1','QCERT2')`, `INSERT INTO id_change_history (old_id, new_id) VALUES ('PCERT1','QCERT2')`)
		// A chain AUNC1 -> BUNC2 -> CUNC3, then BUNC2 taken again by another device.
		execEither(t, store, `INSERT INTO peers (id, uuid, pk) VALUES ('CUNC3','u1',?),('BUNC2','u2',?)`, `INSERT INTO peers (id, uuid, pk) VALUES ('CUNC3','u1',$1),('BUNC2','u2',$2)`, []byte("key-1"), []byte("key-2"))
		execEither(t, store, `INSERT INTO id_change_history (old_id, new_id) VALUES ('AUNC1','BUNC2'),('BUNC2','CUNC3')`, `INSERT INTO id_change_history (old_id, new_id) VALUES ('AUNC1','BUNC2'),('BUNC2','CUNC3')`)
		// A device deleted for good: only the audit log records DEL9.
		execEither(t, store, `INSERT INTO server_events (action, target, created_at) VALUES ('peer_deleted','DEL9','2027-01-01 00:00:00')`, `INSERT INTO server_events (action, target, created_at) VALUES ('peer_deleted','DEL9','2027-01-01 00:00:00+00')`)

		// Migrate already ran the backfill once on the empty database; clear its
		// marker to stand for a server upgrading with this history.
		execEither(t, store, `DELETE FROM server_config WHERE key = 'former_peer_ids_filled'`, `DELETE FROM server_config WHERE key = 'former_peer_ids_filled'`)
		switch s := store.(type) {
		case *SQLiteDB:
			s.fillFormerPeerIDs()
		case *PostgresDB:
			s.fillFormerPeerIDs()
		}

		// Every freed ID gets a row with a given-up time and nothing else.
		for _, id := range []string{"PCERT1", "AUNC1", "DEL9"} {
			f, err := store.GetFormerPeerID(id)
			if err != nil || f == nil {
				t.Fatalf("%s not backfilled: %v", id, err)
			}
			if f.GivenUpAt.IsZero() {
				t.Errorf("%s has no given-up time: %+v", id, f)
			}
		}
		// BUNC2 is a live device again, so it is not reserved.
		if f, _ := store.GetFormerPeerID("BUNC2"); f != nil {
			t.Errorf("BUNC2 is in use again but was reserved: %+v", f)
		}

		// Once only: a released ID does not come back.
		if err := store.ClearFormerPeerID("PCERT1"); err != nil {
			t.Fatal(err)
		}
		switch s := store.(type) {
		case *SQLiteDB:
			s.fillFormerPeerIDs()
		case *PostgresDB:
			s.fillFormerPeerIDs()
		}
		if got, _ := store.GetFormerPeerID("PCERT1"); got != nil {
			t.Error("the backfill ran again and brought a released ID back")
		}
	})
}
