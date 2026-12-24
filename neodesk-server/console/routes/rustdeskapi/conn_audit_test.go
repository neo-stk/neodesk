package rustdeskapi_test

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	gdb "github.com/neodeskapp/neodesk/neodesk-server/db"
	"strconv"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// The NeoDesk and stock RustDesk clients post a connection record with id,
// uuid, type and peer [id, name] (src/server/connection.rs post_conn_audit),
// not host_id: the three records of one session are stored under the
// device's ID, the authorized one with the peer and the connection type.
func TestConnectionAuditTakesTheClientsFields(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		w := routetest.New(t, routetest.Options{DB: db, Env: map[string]string{"RATE_LIMIT_MAX": "1000"}})
		machine := "4c4c4544-0042-3510-8048-b4c04f4d4c32"
		mustExec(t, db, `INSERT INTO peers (id, uuid, hostname) VALUES ('900300011', ?, 'desk')`, hex.EncodeToString([]byte(machine)))
		uuid := base64.StdEncoding.EncodeToString([]byte(machine))
		agent := w.SignedOut()
		for _, body := range []string{
			`{"ip":"198.51.100.7","action":"new","id":"900300011","uuid":"` + uuid + `","conn_id":7,"session_id":12345,"nonce":"n1"}`,
			`{"peer":["900200002","Front desk"],"type":1,"id":"900300011","uuid":"` + uuid + `","conn_id":7,"session_id":12345,"nonce":"n2"}`,
			`{"action":"close","id":"900300011","uuid":"` + uuid + `","conn_id":7,"session_id":12345,"nonce":"n3"}`,
		} {
			if got := agent.Do("POST", "/api/audit/conn", body); got.Status != 200 || got.Body != "{}" {
				t.Fatalf("POST /api/audit/conn %s: %d %s", body, got.Status, got.Body)
			}
		}
		ctx := context.Background()
		var n int
		if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM audit_connections WHERE host_id = '900300011'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 3 {
			t.Fatalf("%d records of 900300011, want 3", n)
		}
		var peerName, action string
		var connType int
		if err := db.QueryRow(ctx, `SELECT peer_name, action, conn_type FROM audit_connections WHERE host_id = '900300011' AND peer_id = '900200002'`).Scan(&peerName, &action, &connType); err != nil {
			t.Fatalf("the authorized record: %v", err)
		}
		if peerName != "Front desk" || action != "connect" || connType != 1 {
			t.Errorf("authorized record: peer_name %q, action %q, conn_type %d", peerName, action, connType)
		}

		// A record without host_id or id is still refused
		if got := agent.Do("POST", "/api/audit/conn", `{"uuid":"`+uuid+`","type":1}`); got.Status != 400 || got.Body != `{"error":"host_id is required"}` {
			t.Errorf("record without an id: %d %s", got.Status, got.Body)
		}
	})
}

// A direct connection has no relay whose close ends its session: the
// device's close record does (#781). It ends the session of the controller
// the device's authorized record of the same session id named, and leaves
// other controllers' sessions and a later session of the same controller
// open.
func TestTheDevicesCloseRecordEndsItsConnectionSession(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		w := routetest.New(t, routetest.Options{DB: db, Env: map[string]string{"RATE_LIMIT_MAX": "1000"}})
		machine := "4c4c4544-0042-3510-8048-b4c04f4d4c33"
		mustExec(t, db, `INSERT INTO peers (id, uuid, hostname) VALUES ('900300012', ?, 'desk')`, hex.EncodeToString([]byte(machine)))
		uuid := base64.StdEncoding.EncodeToString([]byte(machine))
		ctx := context.Background()
		earlier := db.Pick(`datetime('now', '-1 minute')`, `NOW() - INTERVAL '1 minute'`)
		later := db.Pick(`datetime('now', '+1 hour')`, `NOW() + INTERVAL '1 hour'`)
		open := func(peer, started string) int64 {
			t.Helper()
			mustExec(t, db, `INSERT INTO peer_connection_sessions (host_id, peer_id, transport, started_at, source)
				VALUES ('900300012', ?, 'punch_hole', `+started+`, 'signal')`, peer)
			var id int64
			if err := db.QueryRow(ctx, `SELECT MAX(id) FROM peer_connection_sessions`).Scan(&id); err != nil {
				t.Fatal(err)
			}
			return id
		}
		ended := func(id int64) bool {
			t.Helper()
			var n int
			if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM peer_connection_sessions WHERE id = ? AND ended_at IS NOT NULL`, id).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n == 1
		}
		direct := open("900200002", earlier)
		other := open("900200003", earlier)
		agent := w.SignedOut()
		post := func(body string) {
			t.Helper()
			if got := agent.Do("POST", "/api/audit/conn", body); got.Status != 200 || got.Body != "{}" {
				t.Fatalf("POST /api/audit/conn %s: %d %s", body, got.Status, got.Body)
			}
		}
		post(`{"ip":"198.51.100.7","action":"new","id":"900300012","uuid":"` + uuid + `","conn_id":7,"session_id":4242,"nonce":"c1"}`)
		post(`{"peer":["900200002","Front desk"],"type":0,"id":"900300012","uuid":"` + uuid + `","conn_id":7,"session_id":4242,"nonce":"c2"}`)
		if ended(direct) {
			t.Fatal("the session ended before the device reported the connection closed")
		}
		// The same controller connected again before the close arrived
		again := open("900200002", later)
		post(`{"action":"close","id":"900300012","uuid":"` + uuid + `","conn_id":7,"session_id":4242,"nonce":"c3"}`)
		if !ended(direct) {
			t.Error("the device reported the connection closed, and its session has no end")
		}
		if ended(other) || ended(again) {
			t.Errorf("the close record ended another controller's session (%v) or a later one (%v)", ended(other), ended(again))
		}
		// A close record without a session id ends nothing
		post(`{"action":"close","id":"900300012","uuid":"` + uuid + `","conn_id":8,"nonce":"c4"}`)
		if ended(other) || ended(again) {
			t.Error("a close record without a session id ended a session")
		}
	})
}

// A client that names the session signal handed it (conn_audit_ref, the
// attempt's random reference) binds it to its connection: the report of how it let the connection in
// sets the session's unattended, and the close of that connection ends
// that session, not another open session of the same controller.
func TestTheConnectionReportsFindTheirSessionByItsReference(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		w := routetest.New(t, routetest.Options{DB: db, Env: map[string]string{"RATE_LIMIT_MAX": "1000"}})
		machine := "4c4c4544-0042-3510-8048-b4c04f4d4c34"
		mustExec(t, db, `INSERT INTO peers (id, uuid, hostname) VALUES ('900300013', ?, 'desk')`, hex.EncodeToString([]byte(machine)))
		uuid := base64.StdEncoding.EncodeToString([]byte(machine))
		ctx := context.Background()
		open := func(ref string) int64 {
			t.Helper()
			mustExec(t, db, `INSERT INTO peer_connection_sessions (host_id, peer_id, transport, started_at, source, reported, conn_ref)
				VALUES ('900300013', '900200002', 'punch_hole', `+db.Pick(`datetime('now', '-1 minute')`, `NOW() - INTERVAL '1 minute'`)+`, 'signal', 0, ?)`, ref)
			var id int64
			if err := db.QueryRow(ctx, `SELECT MAX(id) FROM peer_connection_sessions`).Scan(&id); err != nil {
				t.Fatal(err)
			}
			return id
		}
		refFirst, refSecond := gdb.NewConnRef(), gdb.NewConnRef()
		first, second, third := open(refFirst), open(refSecond), open(gdb.NewConnRef())
		agent := w.SignedOut()
		post := func(body string) {
			t.Helper()
			if got := agent.Do("POST", "/api/audit/conn", body); got.Status != 200 || got.Body != "{}" {
				t.Fatalf("POST /api/audit/conn %s: %d %s", body, got.Status, got.Body)
			}
		}
		post(`{"ip":"198.51.100.7","action":"new","id":"900300013","uuid":"` + uuid + `","conn_id":5,"session_id":11,"conn_audit_ref":"` + refFirst + `","nonce":"r1"}`)
		post(`{"ip":"198.51.100.7","action":"new","id":"900300013","uuid":"` + uuid + `","conn_id":6,"session_id":12,"conn_audit_ref":"` + refSecond + `","nonce":"r2"}`)
		// the old form of a row's id binds nothing
		post(`{"ip":"198.51.100.7","action":"new","id":"900300013","uuid":"` + uuid + `","conn_id":7,"session_id":13,"conn_audit_ref":"nds:` + itoa(third) + `","nonce":"r6"}`)
		post(`{"peer":["900200002","Front desk"],"type":0,"primary_auth":3,"id":"900300013","uuid":"` + uuid + `","conn_id":5,"session_id":11,"nonce":"r3"}`)
		post(`{"peer":["900200002","Front desk"],"type":0,"primary_auth":1,"id":"900300013","uuid":"` + uuid + `","conn_id":6,"session_id":12,"nonce":"r4"}`)
		post(`{"action":"close","id":"900300013","uuid":"` + uuid + `","conn_id":6,"session_id":12,"nonce":"r5"}`)
		state := func(id int64) (string, string, bool) {
			t.Helper()
			var conn, unattended string
			var open int
			if err := db.QueryRow(ctx, `SELECT device_conn_id, unattended, CASE WHEN ended_at IS NULL THEN 1 ELSE 0 END FROM peer_connection_sessions WHERE id = ?`, id).Scan(&conn, &unattended, &open); err != nil {
				t.Fatal(err)
			}
			return conn, unattended, open == 1
		}
		if conn, u, isOpen := state(first); conn != "5" || u != "yes" || !isOpen {
			t.Errorf("first session: connection %q, unattended %q, open %v; want 5, yes, open", conn, u, isOpen)
		}
		if conn, u, isOpen := state(second); conn != "6" || u != "no" || isOpen {
			t.Errorf("second session: connection %q, unattended %q, open %v; want 6, no, ended", conn, u, isOpen)
		}
		if conn, _, _ := state(third); conn != "" {
			t.Errorf("the row's id bound the third session to connection %s", conn)
		}
	})
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// A client posts a report again with the same nonce when the answer to the
// first post got lost; the console's listener stores it once and answers
// the retry as stored (neo-stk/neodesk#914).
func TestReportRetriesAreStoredOnce(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		w := routetest.New(t, routetest.Options{DB: db, Env: map[string]string{"RATE_LIMIT_MAX": "1000"}})
		machine := "4c4c4544-0042-3510-8048-b4c04f4d4c35"
		mustExec(t, db, `INSERT INTO peers (id, uuid, hostname) VALUES ('900300014', ?, 'desk')`, hex.EncodeToString([]byte(machine)))
		device := `"id":"900300014","uuid":"` + base64.StdEncoding.EncodeToString([]byte(machine)) + `"`
		conn := `{"action":"new","conn_id":7,"session_id":1,` + device + `,"nonce":"c1"}`
		file := `{"peer_id":"900200002","type":0,"path":"C:\\x","is_file":true,"info":"{\"files\":[[\"x\",1]],\"num\":1}",` + device + `,"nonce":"f1"}`
		alarm := `{"typ":2,"info":"{\"ip\":\"198.51.100.7\"}",` + device + `,"nonce":"l1"}`
		agent := w.SignedOut()
		for _, report := range []struct{ path, body string }{
			{"/api/audit/conn", conn}, {"/api/audit/conn", conn},
			{"/api/audit/file", file}, {"/api/audit/file", file},
			{"/api/audit/alarm", alarm}, {"/api/audit/alarm", alarm},
			{"/api/audit/conn", `{"action":"close","conn_id":7,"session_id":1,` + device + `,"nonce":"c2"}`},
		} {
			if got := agent.Do("POST", report.path, report.body); got.Status != 200 || got.Body != "{}" {
				t.Fatalf("POST %s %s: %d %s", report.path, report.body, got.Status, got.Body)
			}
		}
		ctx := context.Background()
		for table, want := range map[string]int{"audit_connections": 2, "audit_files": 1, "audit_alarms": 1} {
			var n int
			if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM `+table+` WHERE host_id = '900300014'`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != want {
				t.Errorf("%s: %d rows, want %d", table, n, want)
			}
		}
	})
}

// A repeat is recognised by the id in the table when the memory of the last
// minutes has nothing of it: after a restart, on another instance or hours
// later. It is answered as stored, changes nothing and sends nothing on.
func TestARepeatAfterARestartIsNotStoredAgain(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		machine := "4c4c4544-0042-3510-8048-b4c04f4d4c37"
		mustExec(t, db, `INSERT INTO peers (id, uuid, hostname) VALUES ('900300016', ?, 'desk')`, hex.EncodeToString([]byte(machine)))
		device := `"id":"900300016","uuid":"` + base64.StdEncoding.EncodeToString([]byte(machine)) + `","nonce":"n1"`
		for range 2 {
			mustExec(t, db, `DELETE FROM users`) // the harness adds them again
			agent := routetest.New(t, routetest.Options{DB: db, Env: map[string]string{"RATE_LIMIT_MAX": "1000"}}).SignedOut()
			for path, report := range map[string]string{
				"conn":  `{"action":"new","conn_id":7,"session_id":1,` + device + `}`,
				"file":  `{"peer_id":"900200002","type":0,"path":"/x","is_file":true,"info":"{}",` + device + `}`,
				"alarm": `{"typ":2,"info":"{}",` + device + `}`,
			} {
				if got := agent.Do("POST", "/api/audit/"+path, report); got.Status != 200 || got.Body != "{}" {
					t.Fatalf("%s: %d %s", path, got.Status, got.Body)
				}
			}
		}
		for _, table := range []string{"audit_connections", "audit_files", "audit_alarms", "integration_events"} {
			want := 1
			if table == "integration_events" {
				want = 2 // the file transfer and the alarm
			}
			var n int
			if err := db.QueryRow(context.Background(), `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != want {
				t.Errorf("%s: %d rows, want %d", table, n, want)
			}
		}
	})
}

// A connection report whose session update fails leaves no row behind
// and keeps its nonce free, so the retry stores the record and the
// session change together, once (#914).
func TestAConnectionReportIsStoredWholeOrNotAtAll(t *testing.T) {
	storetest.Each(t, func(t *testing.T, db *store.DB) {
		db = storetest.Prepare(t, db, storetest.GoServerFirst)
		w := routetest.New(t, routetest.Options{DB: db, Env: map[string]string{"RATE_LIMIT_MAX": "1000"}})
		machine := "4c4c4544-0042-3510-8048-b4c04f4d4c36"
		mustExec(t, db, `INSERT INTO peers (id, uuid, hostname) VALUES ('900300015', ?, 'desk')`, hex.EncodeToString([]byte(machine)))
		device := `"id":"900300015","uuid":"` + base64.StdEncoding.EncodeToString([]byte(machine)) + `"`
		report := `{"action":"close","conn_id":7,"session_id":12,` + device + `,"nonce":"h1"}`
		rows := func() int {
			t.Helper()
			var n int
			if err := db.QueryRow(context.Background(), `SELECT COUNT(*) FROM audit_connections WHERE host_id = '900300015'`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		agent := w.SignedOut()
		mustExec(t, db, `ALTER TABLE peer_connection_sessions RENAME TO peer_connection_sessions_away`)
		if got := agent.Do("POST", "/api/audit/conn", report); got.Status != 500 {
			t.Fatalf("with the session update failing: %d %s, want 500", got.Status, got.Body)
		}
		if n := rows(); n != 0 {
			t.Fatalf("the failed report left %d rows", n)
		}
		mustExec(t, db, `ALTER TABLE peer_connection_sessions_away RENAME TO peer_connection_sessions`)
		for range 2 {
			if got := agent.Do("POST", "/api/audit/conn", report); got.Status != 200 || got.Body != "{}" {
				t.Fatalf("the retry: %d %s", got.Status, got.Body)
			}
		}
		if n := rows(); n != 1 {
			t.Fatalf("%d rows after the retries, want 1", n)
		}
	})
}
