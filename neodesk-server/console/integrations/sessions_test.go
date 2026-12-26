package integrations

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/recordings"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// eachWithSignal runs fn on SQLite and PostgreSQL with the signal
// server's handle on the same database, the console's tables, the
// integrations' and the recordings' tables.
func eachWithSignal(t *testing.T, fn func(t *testing.T, sdb *store.DB, gdb db.Database)) {
	storetest.Each(t, func(t *testing.T, sdb *store.DB) {
		gdb := storetest.GoServer(t, sdb)
		ctx := context.Background()
		if err := sdb.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		if err := Ensure(ctx, sdb); err != nil {
			t.Fatal(err)
		}
		if err := recordings.Ensure(ctx, sdb); err != nil {
			t.Fatal(err)
		}
		fn(t, sdb, gdb)
	})
}

// queued are the events in the queue by key.
func queued(t *testing.T, sdb *store.DB) map[string]Event {
	t.Helper()
	rows, err := sdb.Query(context.Background(), `SELECT dedupe_key, body FROM integration_events WHERE dedupe_key IS NOT NULL`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]Event{}
	for rows.Next() {
		var key, body string
		if err := rows.Scan(&key, &body); err != nil {
			t.Fatal(err)
		}
		var ev Event
		if err := json.Unmarshal([]byte(body), &ev); err != nil {
			t.Fatal(err)
		}
		out[key] = ev
	}
	return out
}

// refOf is the reference of the session id, as signal hands it to the
// device.
func refOf(t *testing.T, sdb *store.DB, id string) string {
	t.Helper()
	var ref string
	if err := sdb.QueryRow(context.Background(), `SELECT conn_ref FROM peer_connection_sessions WHERE id = ?`, id).Scan(&ref); err != nil || ref == "" {
		t.Fatalf("reference of session %s: %q %v", id, ref, err)
	}
	return ref
}

func startSession(t *testing.T, gdb db.Database, s *db.PeerConnectionSession) string {
	t.Helper()
	id, err := gdb.StartPeerConnectionSession(s)
	if err != nil || id == 0 {
		t.Fatalf("start session: %d %v", id, err)
	}
	return itoa(id)
}

// wantData checks every field of a session event's data.
func wantData(t *testing.T, ev Event, want map[string]any) {
	t.Helper()
	for k, v := range want {
		got := ev.Data[k]
		if f, ok := got.(float64); ok {
			if n, ok := v.(int); ok && f == float64(n) {
				continue
			}
		}
		if got != v {
			t.Errorf("%s %s: %s is %#v, want %#v", ev.Type, ev.Data["session_id"], k, got, v)
		}
	}
	if len(ev.Data) != len(want) {
		t.Errorf("%s %s: data %v, want exactly the fields %v", ev.Type, ev.Data["session_id"], ev.Data, want)
	}
}

// base is the fixed time the tests move their sessions to before the feed
// reads them, so the durations are exact.
var base = time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)

// at moves a session's start and end to fixed times, base plus the given
// seconds; a negative end leaves it open.
func at(t *testing.T, sdb *store.DB, id string, start, end int) {
	t.Helper()
	mustExec(t, sdb, `UPDATE peer_connection_sessions SET started_at = ? WHERE id = ?`, sessionStamp(sdb, base.Add(time.Duration(start)*time.Second)), id)
	if end >= 0 {
		mustExec(t, sdb, `UPDATE peer_connection_sessions SET ended_at = ? WHERE id = ?`, sessionStamp(sdb, base.Add(time.Duration(end)*time.Second)), id)
	}
}

// report is the device's report of a connection as the API server stores
// it (POST /api/audit/conn).
func report(t *testing.T, gdb db.Database, a db.AuditConnection) {
	t.Helper()
	if _, err := gdb.InsertAuditConnection(&a); err != nil {
		t.Fatal(err)
	}
}

func forwardSessions(t *testing.T, s *Service) {
	t.Helper()
	if _, err := s.ForwardSessions(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func sessionFields(id, from, name, ip, user, transport, kind, relay, unattended, rec string) map[string]any {
	return map[string]any{"session_id": id, "from_id": from, "from_name": name, "from_ip": ip, "username": user,
		"transport": transport, "kind": kind, "relay": relay, "unattended": unattended, "target": "", "recording_id": rec}
}

func ended(m map[string]any, seconds int, reason string) map[string]any {
	out := map[string]any{"duration_seconds": seconds, "reason": reason}
	for k, v := range m {
		out[k] = v
	}
	return out
}

// TestDirectSessionsEndInEveryWay: a session without a relay ends with a
// session.ended when the device reports it closed (matched by the
// connection the device bound to the session, or for an older client by
// the controller and time), when the device goes offline and when the next
// attempt of the same pair replaces one the device never confirmed; a
// relayed one when its relay closes. Each carries the operator's address,
// the kind, the relay, how it was let in, how long it ran and why it
// ended, and each session has one start.
func TestDirectSessionsEndInEveryWay(t *testing.T) {
	eachWithSignal(t, func(t *testing.T, sdb *store.DB, gdb db.Database) {
		s := newService(t, sdb, &clock{t: base.Add(time.Hour)}, &audit{})

		bound := startSession(t, gdb, &db.PeerConnectionSession{HostID: "111111111", PeerID: "222222222", PeerName: "OPS-PC",
			PeerIP: "198.51.100.7", Username: "alice", Transport: "punch_hole", ConnKind: db.ConnKindOf(1)})
		older := startSession(t, gdb, &db.PeerConnectionSession{HostID: "777777777", PeerID: "222222222", PeerName: "OPS-PC",
			PeerIP: "198.51.100.7", Transport: "punch_hole", ConnKind: db.ConnKindOf(0)})
		offline := startSession(t, gdb, &db.PeerConnectionSession{HostID: "333333333", PeerID: "222222222", PeerName: "OPS-PC",
			PeerIP: "198.51.100.7", Transport: "punch_hole", ConnKind: db.ConnKindOf(0)})
		superseded := startSession(t, gdb, &db.PeerConnectionSession{HostID: "444444444", PeerID: "555555555",
			PeerIP: "203.0.113.9", Transport: "punch_hole", ConnKind: db.ConnKindOf(5)})
		relayed := startSession(t, gdb, &db.PeerConnectionSession{HostID: "666666666", PeerID: "222222222",
			PeerIP: "198.51.100.7", Transport: "request_relay", RelayUUID: "relay-1", ConnKind: db.ConnKindOf(2)})
		if err := gdb.(interface {
			SetConnectionSessionRelayVia(relayUUID, via string) error
		}).SetConnectionSessionRelayVia("relay-1", "node:n1"); err != nil {
			t.Fatal(err)
		}
		mustExec(t, sdb, `INSERT INTO recording_recordings (id, device_id, session_id, kind, source, format, state, started_ms, last_ms, storage)
			VALUES ('rec-1', '666666666', ?, 'screen', 'client', 'webm', 'recording', 1, 1, 'local')`, relayed)

		// the device binds the session to its connection 9, says a person
		// clicked to let it in, then closes connection 9
		report(t, gdb, db.AuditConnection{HostID: "111111111", Action: "new", SessionID: "77", ConnID: "9", AuditRef: refOf(t, sdb, bound)})
		report(t, gdb, db.AuditConnection{HostID: "111111111", PeerID: "222222222", Action: "connect", SessionID: "77", ConnID: "9", ConnType: 1, PrimaryAuth: 1})
		report(t, gdb, db.AuditConnection{HostID: "111111111", Action: "close", SessionID: "77", ConnID: "9"})
		// an older client: no conn_audit_ref; the permanent password
		report(t, gdb, db.AuditConnection{HostID: "777777777", PeerID: "222222222", Action: "connect", SessionID: "78", PrimaryAuth: 3})
		report(t, gdb, db.AuditConnection{HostID: "777777777", Action: "close", SessionID: "78"})
		if _, err := gdb.EndPeerConnectionSessionsOfHosts([]string{"333333333"}); err != nil {
			t.Fatal(err)
		}
		// the next attempt of the pair after the debounce window
		mustExec(t, sdb, `UPDATE peer_connection_sessions SET started_at = ? WHERE id = ?`,
			sessionStamp(sdb, time.Now().Add(-3*time.Minute)), superseded)
		next := startSession(t, gdb, &db.PeerConnectionSession{HostID: "444444444", PeerID: "555555555", Transport: "punch_hole"})
		if next == superseded {
			t.Fatal("the late attempt reused the old one")
		}
		if err := gdb.EndPeerConnectionSessionByRelay("relay-1"); err != nil {
			t.Fatal(err)
		}
		at(t, sdb, bound, 0, 61)
		at(t, sdb, older, 0, 5)
		at(t, sdb, offline, 10, 130)
		at(t, sdb, superseded, 20, 200)
		at(t, sdb, relayed, -90, 3510)
		at(t, sdb, next, 3500, -1)

		forwardSessions(t, s)
		got := queued(t, sdb)
		cases := []struct {
			id, device, reason string
			seconds            int
			data               map[string]any
		}{
			{bound, "111111111", "closed", 61, sessionFields(bound, "222222222", "OPS-PC", "198.51.100.7", "alice", "punch_hole", "file", "", "no", "")},
			{older, "777777777", "closed", 5, sessionFields(older, "222222222", "OPS-PC", "198.51.100.7", "", "punch_hole", "remote", "", "unknown", "")},
			{offline, "333333333", "host_offline", 120, sessionFields(offline, "222222222", "OPS-PC", "198.51.100.7", "", "punch_hole", "remote", "", "unknown", "")},
			{superseded, "444444444", "superseded", 180, sessionFields(superseded, "555555555", "", "203.0.113.9", "", "punch_hole", "terminal", "", "unknown", "")},
			{relayed, "666666666", "relay_closed", 3600, sessionFields(relayed, "222222222", "", "198.51.100.7", "", "request_relay", "port_forward", "node:n1", "unknown", "rec-1")},
		}
		for _, tc := range cases {
			start, ok := got["session.started:"+tc.id]
			if !ok || start.Type != SessionStarted || start.Device == nil || start.Device.ID != tc.device {
				t.Errorf("session %s: start %+v", tc.id, start)
				continue
			}
			wantData(t, start, tc.data)
			end, ok := got["session.ended:"+tc.id]
			if !ok || end.Type != SessionEnded || end.Device == nil || end.Device.ID != tc.device {
				t.Errorf("session %s: end %+v", tc.id, end)
				continue
			}
			wantData(t, end, ended(tc.data, tc.seconds, tc.reason))
			if start.ID >= end.ID {
				t.Errorf("session %s: start %s doesn't sort before end %s", tc.id, start.ID, end.ID)
			}
		}
		// the open attempt started an hour ago: it has settled
		if _, ok := got["session.started:"+next]; !ok || len(got) != 11 {
			t.Errorf("queued %d events, want 11: %v", len(got), keysOf(got))
		}
		// nothing goes out twice
		forwardSessions(t, s)
		var events int
		_ = sdb.QueryRow(context.Background(), `SELECT COUNT(*) FROM integration_events`).Scan(&events)
		if events != 11 {
			t.Errorf("%d events in the queue after a second pass, want 11", events)
		}
	})
}

// TestSessionsAreConnections: retries and the relay fall-back of one
// attempt are one session with one start, also when the fall-back comes
// after the start went out (the end carries the final transport and
// relay); a second connection of the same controller to the same device
// is a session of its own and leaves the first open; a session of two
// seconds sends its start and its end, in that order.
func TestSessionsAreConnections(t *testing.T) {
	eachWithSignal(t, func(t *testing.T, sdb *store.DB, gdb db.Database) {
		c := &clock{t: base.Add(time.Hour)}
		s := newService(t, sdb, c, &audit{})
		first := startSession(t, gdb, &db.PeerConnectionSession{HostID: "111111111", PeerID: "222222222", PeerIP: "198.51.100.7",
			Transport: "punch_hole", ConnKind: db.ConnKindOf(0)})
		if again := startSession(t, gdb, &db.PeerConnectionSession{HostID: "111111111", PeerID: "222222222", Transport: "punch_hole"}); again != first {
			t.Fatalf("a retry made session %s besides %s", again, first)
		}
		at(t, sdb, first, 0, -1)
		forwardSessions(t, s) // settled: the start goes out with what is known
		mustExec(t, sdb, `UPDATE peer_connection_sessions SET started_at = ? WHERE id = ?`, sessionStamp(sdb, time.Now().Add(-30*time.Second)), first)
		late := startSession(t, gdb, &db.PeerConnectionSession{HostID: "111111111", PeerID: "222222222", PeerIP: "198.51.100.7",
			Transport: "request_relay", RelayUUID: "relay-late", ConnKind: db.ConnKindOf(0)})
		if late != first {
			t.Fatalf("the late fall-back to the relay made session %s besides %s", late, first)
		}
		if err := gdb.(interface {
			SetConnectionSessionRelayVia(relayUUID, via string) error
		}).SetConnectionSessionRelayVia("relay-late", "central"); err != nil {
			t.Fatal(err)
		}
		// the device confirms the connection and lets it in
		report(t, gdb, db.AuditConnection{HostID: "111111111", Action: "new", SessionID: "41", ConnID: "3", AuditRef: refOf(t, sdb, first)})
		report(t, gdb, db.AuditConnection{HostID: "111111111", PeerID: "222222222", Action: "connect", SessionID: "41", ConnID: "3", PrimaryAuth: 2})
		// a second connection of the pair while the first is open
		second := startSession(t, gdb, &db.PeerConnectionSession{HostID: "111111111", PeerID: "222222222", PeerIP: "198.51.100.7",
			Transport: "punch_hole", ConnKind: db.ConnKindOf(1)})
		report(t, gdb, db.AuditConnection{HostID: "111111111", Action: "new", SessionID: "42", ConnID: "4", AuditRef: refOf(t, sdb, second)})
		report(t, gdb, db.AuditConnection{HostID: "111111111", PeerID: "222222222", Action: "connect", SessionID: "42", ConnID: "4"})
		if second == first {
			t.Fatal("the second connection was merged into the first")
		}
		// a third device: a session of two seconds the device says nothing of,
		// so it waited SessionSettle for a report
		short := startSession(t, gdb, &db.PeerConnectionSession{HostID: "888888888", PeerID: "222222222", Transport: "punch_hole", ConnKind: db.ConnKindOf(0)})
		if err := gdb.EndPeerConnectionSessionByRelay("relay-late"); err != nil {
			t.Fatal(err)
		}
		at(t, sdb, first, 0, 300)
		at(t, sdb, second, 100, -1)
		mustExec(t, sdb, `UPDATE peer_connection_sessions SET started_at = ?, ended_at = ? WHERE id = ?`,
			sessionStamp(sdb, c.now().Add(-SessionSettle-2*time.Second)), sessionStamp(sdb, c.now().Add(-SessionSettle)), short)
		forwardSessions(t, s)

		got := queued(t, sdb)
		starts := 0
		for k := range got {
			if strings.HasPrefix(k, "session.started:"+first) && k == "session.started:"+first {
				starts++
			}
		}
		if starts != 1 {
			t.Fatalf("the first session started %d times", starts)
		}
		wantData(t, got["session.started:"+first], sessionFields(first, "222222222", "", "198.51.100.7", "", "punch_hole", "remote", "", "unknown", ""))
		wantData(t, got["session.ended:"+first], ended(sessionFields(first, "222222222", "", "198.51.100.7", "", "request_relay", "remote", "central", "unknown", ""), 300, "relay_closed"))
		if _, ok := got["session.ended:"+second]; ok {
			t.Error("the second connection ended with the first")
		}
		if _, ok := got["session.started:"+second]; !ok {
			t.Error("the second connection has no start")
		}
		st, en := got["session.started:"+short], got["session.ended:"+short]
		if st.ID == "" || en.ID == "" || st.ID >= en.ID {
			t.Errorf("the short session: start %q, end %q", st.ID, en.ID)
		}
		// a start and an end in the same second still sort start first
		s0, e0 := s.sessionStartEvent(context.Background(), sessionRow{id: 41, started: base}), s.sessionEndEvent(context.Background(), sessionRow{id: 41, started: base, ended: &base})
		if s0.ID >= e0.ID {
			t.Errorf("start %s and end %s of the same second", s0.ID, e0.ID)
		}
	})
}

// TestSessionEventsGoOutOnce: the queue insert and the row's change are one
// transaction that only one pass can make: a pass that read the row before
// another queued it queues nothing, and events the queue deleted (no target
// took them) don't come back.
func TestSessionEventsGoOutOnce(t *testing.T) {
	eachWithSignal(t, func(t *testing.T, sdb *store.DB, gdb db.Database) {
		ctx := context.Background()
		a := newService(t, sdb, &clock{t: base.Add(time.Hour)}, &audit{})
		b := newService(t, sdb, &clock{t: base.Add(time.Hour)}, &audit{})
		id := startSession(t, gdb, &db.PeerConnectionSession{HostID: "111111111", PeerID: "222222222", Transport: "punch_hole"})
		at(t, sdb, id, 0, 30)
		sid, _ := strconv.ParseInt(id, 10, 64)
		row := sessionRow{id: sid, host: "111111111", reported: db.SessionReportedNone, started: base}
		end := base.Add(30 * time.Second)
		row.ended = &end
		// a reads the row, b queues it, then a tries
		if ok, err := b.queueSession(ctx, row, db.SessionReportedAll, []Event{b.prepare(ctx, b.o.DB, b.sessionStartEvent(ctx, row)), b.prepare(ctx, b.o.DB, b.sessionEndEvent(ctx, row))}); !ok || err != nil {
			t.Fatalf("b: %v %v", ok, err)
		}
		if ok, err := a.queueSession(ctx, row, db.SessionReportedAll, []Event{a.prepare(ctx, a.o.DB, a.sessionStartEvent(ctx, row))}); ok || err != nil {
			t.Fatalf("a queued the session again: %v %v", ok, err)
		}
		var n int
		_ = sdb.QueryRow(ctx, `SELECT COUNT(*) FROM integration_events`).Scan(&n)
		if n != 2 {
			t.Fatalf("%d events, want the start and the end once", n)
		}
		mustExec(t, sdb, `DELETE FROM integration_events`)
		forwardSessions(t, a)
		forwardSessions(t, b)
		_ = sdb.QueryRow(ctx, `SELECT COUNT(*) FROM integration_events`).Scan(&n)
		if n != 0 {
			t.Fatalf("%d events came back after the queue deleted them", n)
		}
	})
}

// TestSessionsAcrossTheUpgrade: rows from before the session events (the
// column's default) send nothing and stay out of the feed's index; one that
// was open then, or that an older writer adds, sends its end without a
// start when this server ends it; history pruning keeps rows that are open
// or have an event to send.
func TestSessionsAcrossTheUpgrade(t *testing.T) {
	eachWithSignal(t, func(t *testing.T, sdb *store.DB, gdb db.Database) {
		ctx := context.Background()
		old := sessionStamp(sdb, time.Now().Add(-100*24*time.Hour))
		mustExec(t, sdb, `INSERT INTO peer_connection_sessions (host_id, peer_id, transport, started_at) VALUES ('111111111', '222222222', 'punch_hole', ?)`, old)
		mustExec(t, sdb, `INSERT INTO peer_connection_sessions (host_id, peer_id, transport, started_at, ended_at) VALUES ('999999999', '222222222', 'punch_hole', ?, ?)`,
			sessionStamp(sdb, time.Now().Add(-2*time.Hour)), sessionStamp(sdb, time.Now().Add(-time.Hour)))
		var id string
		var reported int
		if err := sdb.QueryRow(ctx, `SELECT CAST(id AS TEXT), reported FROM peer_connection_sessions WHERE host_id = '111111111'`).Scan(&id, &reported); err != nil {
			t.Fatal(err)
		}
		if reported != db.SessionReportedBefore {
			t.Fatalf("an older writer's row has reported %d, want %d", reported, db.SessionReportedBefore)
		}
		if _, err := gdb.CleanupOldPeerConnectionSessions(90 * 24 * time.Hour); err != nil {
			t.Fatal(err)
		}
		s := newService(t, sdb, &clock{t: time.Now()}, &audit{})
		forwardSessions(t, s)
		if got := queued(t, sdb); len(got) != 0 {
			t.Fatalf("sessions from before sent %v", keysOf(got))
		}
		if _, err := gdb.EndPeerConnectionSessionsOfHosts([]string{"111111111"}); err != nil {
			t.Fatal(err)
		}
		// ended but not sent: pruning keeps it
		if _, err := gdb.CleanupOldPeerConnectionSessions(90 * 24 * time.Hour); err != nil {
			t.Fatal(err)
		}
		forwardSessions(t, s)
		got := queued(t, sdb)
		if _, ok := got["session.started:"+id]; ok || len(got) != 1 {
			t.Fatalf("queued %v, want the end of the open one alone", keysOf(got))
		}
		if end := got["session.ended:"+id]; end.Data["reason"] != "host_offline" {
			t.Errorf("end %+v", end.Data)
		}
		var waiting int
		_ = sdb.QueryRow(ctx, `SELECT COUNT(*) FROM peer_connection_sessions WHERE reported < 2`).Scan(&waiting)
		if waiting != 0 {
			t.Errorf("%d rows still wait in the feed's index", waiting)
		}
		if _, err := gdb.CleanupOldPeerConnectionSessions(90 * 24 * time.Hour); err != nil {
			t.Fatal(err)
		}
		var left int
		_ = sdb.QueryRow(ctx, `SELECT COUNT(*) FROM peer_connection_sessions WHERE host_id = '111111111'`).Scan(&left)
		if left != 0 {
			t.Errorf("a sent row past the retention is still there")
		}
	})
}

// TestTheSessionFeedReadsOnlyWhatWaits: on SQLite the feed's query uses the
// partial index of the rows with an event to send.
func TestTheSessionFeedReadsOnlyWhatWaits(t *testing.T) {
	eachWithSignal(t, func(t *testing.T, sdb *store.DB, gdb db.Database) {
		if sdb.IsPostgres() {
			t.Skip("the plan is checked on SQLite")
		}
		rows, err := sdb.Query(context.Background(), `EXPLAIN QUERY PLAN `+sessionDueSQL, sessionStamp(sdb, base), sessionStamp(sdb, base), sessionStamp(sdb, base), sessionStamp(sdb, base), sessionBatch)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		joined := strings.Join(plan, "; ")
		if !strings.Contains(joined, "USING INDEX idx_peer_conn_sess_due") || strings.Contains(joined, "TEMP B-TREE") {
			t.Fatalf("plan %q doesn't use the partial index", joined)
		}
	})
}

func keysOf(m map[string]Event) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// sessionStamp is a time as the signal server's table takes it.
func sessionStamp(sdb *store.DB, t time.Time) any {
	if sdb.IsPostgres() {
		return t.UTC()
	}
	return t.UTC().Format(time.DateTime)
}

// TestConnectionsThatStartAtOnceAreSessionsOfTheirOwn: connections of the
// same two computers that start at the same moment look like retries of one
// attempt to signal. The device reports each, and each has its start and
// its end.
func TestConnectionsThatStartAtOnceAreSessionsOfTheirOwn(t *testing.T) {
	const host, peer = "111111111", "222222222"
	run := func(t *testing.T, sdb *store.DB, gdb db.Database, attempts []db.PeerConnectionSession, over []string, refs func(ids []string) []string) {
		now := &clock{t: time.Now()}
		s := newService(t, sdb, now, &audit{})
		var ids []string
		for _, a := range attempts {
			a.HostID, a.PeerID = host, peer
			ids = append(ids, startSession(t, gdb, &a))
		}
		// The feed looks before the device had time to report
		forwardSessions(t, s)
		if got := queued(t, sdb); len(got) != 0 {
			t.Fatalf("queued %v before the device reported", keysOf(got))
		}
		reported := refs(ids)
		for _, uuid := range over {
			if err := gdb.EndPeerConnectionSessionByRelay(uuid); err != nil {
				t.Fatal(err)
			}
		}
		for i, ref := range reported {
			conn := strconv.Itoa(10 + i)
			report(t, gdb, db.AuditConnection{HostID: host, Action: "new", SessionID: "7", ConnID: conn, AuditRef: ref})
			report(t, gdb, db.AuditConnection{HostID: host, PeerID: peer, Action: "connect", SessionID: "7", ConnID: conn, PrimaryAuth: 3})
		}
		for i := range reported {
			report(t, gdb, db.AuditConnection{HostID: host, Action: "close", SessionID: "7", ConnID: strconv.Itoa(10 + i)})
		}
		now.add(SessionLate + SessionSettle)
		forwardSessions(t, s)
		starts, ends := 0, 0
		for key, ev := range queued(t, sdb) {
			switch {
			case ev.Data["from_id"] != peer || ev.Data["unattended"] != "yes":
				t.Errorf("%s: %v", key, ev.Data)
			case ev.Type == SessionStarted:
				starts++
			case ev.Data["reason"] == "closed", ev.Data["reason"] == "relay_closed" && over != nil:
				ends++
			default:
				t.Errorf("%s ended with %v", key, ev.Data["reason"])
			}
		}
		if starts != len(reported) || ends != len(reported) {
			t.Errorf("%d starts and %d ends for %d connections", starts, ends, len(reported))
		}
	}
	punch := db.PeerConnectionSession{Transport: "punch_hole"}
	relay := func(uuid string) db.PeerConnectionSession {
		return db.PeerConnectionSession{Transport: "request_relay", RelayUUID: uuid}
	}
	eachWithSignal(t, func(t *testing.T, sdb *store.DB, gdb db.Database) {
		// Every relay request goes to the device with its row's reference
		run(t, sdb, gdb, []db.PeerConnectionSession{punch, punch, punch, relay("a"), relay("b"), relay("c")}, nil, func(ids []string) []string {
			return []string{refOf(t, sdb, ids[4]), refOf(t, sdb, ids[3]), refOf(t, sdb, ids[5])}
		})
	})
	eachWithSignal(t, func(t *testing.T, sdb *store.DB, gdb db.Database) {
		// Over before the device's reports arrive
		run(t, sdb, gdb, []db.PeerConnectionSession{relay("a"), relay("b")}, []string{"a", "b"}, func(ids []string) []string {
			return []string{refOf(t, sdb, ids[0]), refOf(t, sdb, ids[1])}
		})
	})
	eachWithSignal(t, func(t *testing.T, sdb *store.DB, gdb db.Database) {
		// Direct: signal hands out the same reference twice
		run(t, sdb, gdb, []db.PeerConnectionSession{punch, punch}, nil, func(ids []string) []string {
			return []string{refOf(t, sdb, ids[0]), refOf(t, sdb, ids[1])}
		})
	})
}

// TestATunnelsEventsSayWhereItLeads: the start and the end of a tunnel name
// its target, the end how many connections it carried. The end waits a
// moment for the device's report when the relay closed first, and goes out
// without the number when none comes.
func TestATunnelsEventsSayWhereItLeads(t *testing.T) {
	eachWithSignal(t, func(t *testing.T, sdb *store.DB, gdb db.Database) {
		now := &clock{t: base.Add(time.Hour)}
		s := newService(t, sdb, now, &audit{})
		tunnel := func(host, relay string) string {
			// the apps' relay request names no kind, the device's report does
			id := startSession(t, gdb, &db.PeerConnectionSession{HostID: host, PeerID: "222222222",
				Transport: "request_relay", RelayUUID: relay, ConnKind: db.ConnKindOf(0)})
			report(t, gdb, db.AuditConnection{HostID: host, Action: "new", SessionID: "7", ConnID: "3", AuditRef: refOf(t, sdb, id)})
			report(t, gdb, db.AuditConnection{HostID: host, PeerID: "222222222", Action: "connect", SessionID: "7", ConnID: "3",
				ConnType: 2, PrimaryAuth: 3, TunnelTarget: "127.0.0.1:3389"})
			if err := gdb.EndPeerConnectionSessionByRelay(relay); err != nil {
				t.Fatal(err)
			}
			at(t, sdb, id, 3500, 3595)
			return id
		}
		told, silent := tunnel("111111111", "relay-1"), tunnel("333333333", "relay-2")
		data := func(id string) map[string]any {
			d := sessionFields(id, "222222222", "", "", "", "request_relay", "port_forward", "", "yes", "")
			d["target"] = "127.0.0.1:3389"
			return d
		}
		forwardSessions(t, s)
		got := queued(t, sdb)
		wantData(t, got["session.started:"+told], data(told))
		if len(got) != 2 {
			t.Fatalf("queued %v, want the two starts: the ends wait for the device", keysOf(got))
		}
		connections := int64(12)
		report(t, gdb, db.AuditConnection{HostID: "111111111", Action: "close", SessionID: "7", ConnID: "3", TunnelConnections: &connections})
		forwardSessions(t, s)
		got = queued(t, sdb)
		want := ended(data(told), 95, "relay_closed")
		want["connections"] = 12
		wantData(t, got["session.ended:"+told], want)
		if _, ok := got["session.ended:"+silent]; ok {
			t.Error("the other end didn't wait")
		}
		now.add(SessionSettle)
		forwardSessions(t, s)
		wantData(t, queued(t, sdb)["session.ended:"+silent], ended(data(silent), 95, "relay_closed"))
	})
}

// TestShellSessionsAreUnattended: a session to a device without a desktop
// the console vouched for is of its shell kind and unattended.
func TestShellSessionsAreUnattended(t *testing.T) {
	eachWithSignal(t, func(t *testing.T, sdb *store.DB, gdb db.Database) {
		s := newService(t, sdb, &clock{t: base.Add(time.Hour)}, &audit{})
		if err := gdb.MarkConnectionSessionKind("relay-3", "777777777", "terminal", "root-helper"); err != nil {
			t.Fatal(err)
		}
		var id string
		if err := sdb.QueryRow(context.Background(), `SELECT CAST(id AS TEXT) FROM peer_connection_sessions WHERE relay_uuid = 'relay-3'`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		at(t, sdb, id, 0, -1)
		forwardSessions(t, s)
		wantData(t, queued(t, sdb)["session.started:"+id], sessionFields(id, "", "", "", "root-helper", "request_relay", "terminal", "", "yes", ""))
	})
}

// TestAttemptsNobodyLetInAreNoSessions: a viewer that stops at the
// device's password prompt sends no event, neither while it waits nor
// when it ends (#956); once the device says it let the caller in, the
// start goes out, however long the prompt took; also when that report
// comes after the relay closed. An older device, whose reports name no
// attempt, is matched by the controller. The attempts leave the feed.
func TestAttemptsNobodyLetInAreNoSessions(t *testing.T) {
	eachWithSignal(t, func(t *testing.T, sdb *store.DB, gdb db.Database) {
		c := &clock{t: time.Now()}
		s := newService(t, sdb, c, &audit{})
		web := func(host, relay string) string {
			return startSession(t, gdb, &db.PeerConnectionSession{HostID: host, PeerID: webRemotePeer, PeerName: "Web Remote",
				Username: "olga", Transport: "request_relay", RelayUUID: relay})
		}
		arrive := func(host, conn, id string) {
			report(t, gdb, db.AuditConnection{HostID: host, Action: "new", SessionID: "0", ConnID: conn, AuditRef: refOf(t, sdb, id)})
		}
		letIn := func(host, conn string) {
			report(t, gdb, db.AuditConnection{HostID: host, PeerID: "neodesk-web-abc", Action: "connect", SessionID: "8", ConnID: conn})
		}
		closed := web("111111111", "r1") // closed at the prompt
		arrive("111111111", "1", closed)
		waiting := web("222222222", "r2") // still at the prompt, let in later
		arrive("222222222", "1", waiting)
		late := web("333333333", "r3") // its relay closes before the report arrives
		arrive("333333333", "1", late)
		older := web("444444444", "r4") // an older device: no reference, no connection id
		report(t, gdb, db.AuditConnection{HostID: "444444444", Action: "new", SessionID: "0"})
		abandoned := web("555555555", "r5") // no report ever says it was let in
		arrive("555555555", "1", abandoned)
		want := func(when string, keys ...string) {
			t.Helper()
			forwardSessions(t, s)
			got := queued(t, sdb)
			for _, k := range keys {
				if _, ok := got[k]; !ok {
					t.Errorf("%s: no %s in %v", when, k, keysOf(got))
				}
			}
			if len(got) != len(keys) {
				t.Errorf("%s: queued %v, want %v", when, keysOf(got), keys)
			}
		}
		c.t = c.t.Add(30 * time.Second)
		want("while they wait at the prompt")

		report(t, gdb, db.AuditConnection{HostID: "111111111", Action: "close", SessionID: "8", ConnID: "1"})
		letIn("222222222", "1")
		letIn("444444444", "")
		for _, relay := range []string{"r3", "r5"} {
			if err := gdb.EndPeerConnectionSessionByRelay(relay); err != nil {
				t.Fatal(err)
			}
		}
		want("after some were let in", "session.started:"+waiting, "session.started:"+older)
		letIn("333333333", "1")
		sent := []string{"session.started:" + waiting, "session.started:" + older, "session.started:" + late, "session.ended:" + late}
		want("after the late report", sent...)
		c.t = c.t.Add(SessionLate + time.Minute)
		want("after the wait", sent...)
		var left int
		if err := sdb.QueryRow(context.Background(), `SELECT COUNT(*) FROM peer_connection_sessions WHERE reported = 0`).Scan(&left); err != nil || left != 0 {
			t.Errorf("%d attempts still wait in the feed (%v)", left, err)
		}
	})
}

// TestTheDetectionsHearOfASessionOnce: a session's start tells who opened
// it to which device once, whichever instance forwards it, and its end
// tells nothing.
func TestTheDetectionsHearOfASessionOnce(t *testing.T) {
	eachWithSignal(t, func(t *testing.T, sdb *store.DB, gdb db.Database) {
		var told []string
		instance := func() *Service {
			s := newService(t, sdb, &clock{t: base.Add(time.Hour)}, &audit{})
			s.o.OnSession = func(_ context.Context, user, device string, at time.Time) {
				told = append(told, user+" "+device+" "+at.UTC().Format(time.RFC3339))
			}
			return s
		}
		a, b := instance(), instance()
		id := startSession(t, gdb, &db.PeerConnectionSession{HostID: "111111111", PeerID: "222222222", Username: "olga", Transport: "punch_hole"})
		at(t, sdb, id, 0, -1)
		forwardSessions(t, a)
		forwardSessions(t, b)
		at(t, sdb, id, 0, 30)
		forwardSessions(t, b)
		if want := "olga 111111111 " + base.UTC().Format(time.RFC3339); len(told) != 1 || told[0] != want {
			t.Fatalf("told %q, want %q once", told, want)
		}
	})
}
