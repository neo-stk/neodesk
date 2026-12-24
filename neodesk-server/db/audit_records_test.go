package db

import (
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// The app repeats a report it got no answer to, for a held back one hours
// later. Its id makes the repeat change nothing, per computer and table;
// reports without one (stock RustDesk) are stored each time.
func TestAReportIsStoredOnce(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		conn := func(host, id string) (bool, error) {
			return store.InsertAuditConnection(&AuditConnection{HostID: host, Action: "new", Record: AuditRecord{ID: id}})
		}
		file := func(host, id string) (bool, error) {
			return store.InsertAuditFile(&AuditFile{HostID: host, Path: "/a", Record: AuditRecord{ID: id}})
		}
		alarm := func(host, id string) (bool, error) {
			return store.InsertAuditAlarm(&AuditAlarm{HostID: host, AlarmType: 1, Record: AuditRecord{ID: id}})
		}
		for name, insert := range map[string]func(host, id string) (bool, error){"connection": conn, "file": file, "alarm": alarm} {
			for i, step := range []struct {
				host, id string
				stored   bool
			}{
				{"100", "one", true}, {"100", "one", false}, {"100", "two", true}, {"200", "one", true},
				{"100", "", true}, {"100", "", true},
			} {
				if stored, err := insert(step.host, step.id); err != nil || stored != step.stored {
					t.Errorf("%s %d (%s %q): stored %v, %v; want %v", name, i, step.host, step.id, stored, err, step.stored)
				}
			}
		}
		conns, err1 := store.CountAuditConnections(AuditFilter{})
		files, err2 := store.CountAuditFiles(AuditFilter{})
		alarms, err3 := store.CountAuditAlarms(AuditFilter{})
		if err1 != nil || err2 != nil || err3 != nil || conns != 5 || files != 5 || alarms != 5 {
			t.Errorf("%d connections, %d files, %d alarms (%v %v %v), want 5 of each", conns, files, alarms, err1, err2, err3)
		}
	})
}

// Two sessions of the same two computers while the app holds its reports back:
// the server hears of neither and takes the second for the end of the first.
// The reports then come in order and give each session its own end and how it
// was let in.
func TestHeldBackReportsChangeTheirOwnSession(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		now := time.Now().UTC().Truncate(time.Second)
		ago := func(minutes int) time.Time { return now.Add(-time.Duration(minutes) * time.Minute) }
		start := func(minutes int) (int64, string) {
			t.Helper()
			sess := &PeerConnectionSession{HostID: "HOST", PeerID: "PEER", Transport: "punch_hole", Source: "signal", StartedAt: httpx.TimeOf(ago(minutes))}
			id, err := store.StartPeerConnectionSession(sess)
			if err != nil {
				t.Fatal(err)
			}
			return id, sess.ConnRef
		}
		first, firstRef := start(300)
		second, secondRef := start(200)
		if first == second {
			t.Fatal("the two sessions are one row")
		}
		ids := 0
		report := func(minutes int, action, conn, ref string, auth int) {
			t.Helper()
			ids++
			rec := &AuditConnection{HostID: "HOST", Action: action, SessionID: conn, ConnID: conn, AuditRef: ref, PrimaryAuth: auth,
				Record: AuditRecord{ID: string(rune('a' + ids)), At: ago(minutes)}}
			if action == "" {
				rec.Action, rec.PeerID = "connect", "PEER"
			}
			for _, want := range []bool{true, false} {
				if stored, err := store.InsertAuditConnection(rec); err != nil || stored != want {
					t.Fatalf("%s of %s: stored %v, %v; want %v", rec.Action, conn, stored, err, want)
				}
			}
		}
		report(299, "new", "1", firstRef, 0)
		report(298, "", "1", firstRef, 3)
		report(250, "close", "1", "", 0)
		report(199, "new", "2", secondRef, 0)
		report(198, "", "2", secondRef, 1)
		report(180, "close", "2", "", 0)

		list, err := store.ListPeerConnectionSessions("HOST", 10)
		if err != nil || len(list) != 2 {
			t.Fatalf("%d sessions, %v", len(list), err)
		}
		for _, s := range list {
			want := int64(50 * 60)
			if s.ID == second {
				want = 20 * 60
			}
			if s.DurationSeconds == nil || *s.DurationSeconds != want {
				t.Errorf("session %d: started %v, ended %v, want %d seconds", s.ID, s.StartedAt, s.EndedAt, want)
			}
		}
		for id, want := range map[int64]string{first: "closed yes", second: "closed no"} {
			if got := sessionEnd(t, store, id); got != want {
				t.Errorf("session %d ended as %q, want %q", id, got, want)
			}
		}
		rows, err := store.ListAuditConnections(AuditFilter{HostID: "HOST"})
		if err != nil || len(rows) != 6 || !rows[0].CreatedAt.Equal(ago(180)) || !rows[5].CreatedAt.Equal(ago(299)) {
			t.Errorf("the records have the times %v, %v", rows, err)
		}
	})
}

// How long ago an end was is the device's word: it never lies before the start,
// and an end the relay showed stays.
func TestAHeldBackEndStaysWithinItsSession(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		now := time.Now().UTC().Truncate(time.Second)
		for i, relayed := range []bool{false, true} {
			host := []string{"DIRECT", "RELAYED"}[i]
			sess := &PeerConnectionSession{HostID: host, PeerID: "PEER", Transport: "relay", RelayUUID: host, Source: "signal",
				StartedAt: httpx.TimeOf(now.Add(-time.Hour))}
			id, err := store.StartPeerConnectionSession(sess)
			if err != nil {
				t.Fatal(err)
			}
			want := "closed "
			if relayed {
				want = SessionEndRelayClosed + " "
				if err := store.EndPeerConnectionSessionByRelay(host); err != nil {
					t.Fatal(err)
				}
			}
			for n, action := range []string{"new", "close"} {
				if _, err := store.InsertAuditConnection(&AuditConnection{HostID: host, Action: action, SessionID: "1", ConnID: "1", AuditRef: sess.ConnRef,
					Record: AuditRecord{ID: action, At: now.Add(-time.Duration(48-n) * time.Hour)}}); err != nil {
					t.Fatal(err)
				}
			}
			list, err := store.ListPeerConnectionSessions(host, 1)
			if err != nil || len(list) != 1 || list[0].EndedAt == nil || list[0].EndedAt.Before(list[0].StartedAt.Time) {
				t.Fatalf("%s: %+v, %v", host, list, err)
			}
			if got := sessionEnd(t, store, id); got != want {
				t.Errorf("%s ended as %q, want %q", host, got, want)
			}
		}
	})
}

// sessionEnd is a session's end_reason and unattended.
func sessionEnd(t *testing.T, store Database, id int64) string {
	t.Helper()
	const q = `SELECT end_reason || ' ' || unattended FROM peer_connection_sessions WHERE id = `
	var out string
	var err error
	switch s := store.(type) {
	case *SQLiteDB:
		err = s.db.QueryRow(q+"?", id).Scan(&out)
	case *PostgresDB:
		err = s.pool.QueryRow(s.ctx, q+"$1", id).Scan(&out)
	}
	if err != nil {
		t.Fatal(err)
	}
	return out
}
