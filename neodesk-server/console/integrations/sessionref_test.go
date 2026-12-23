package integrations

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// sessionState is a session's binding, end and reason as "conn|ended|reason"
// (ended is "open" or "ended").
func sessionState(t *testing.T, sdb *store.DB, id string) string {
	t.Helper()
	var conn, reason string
	var open int
	if err := sdb.QueryRow(context.Background(), `SELECT device_conn_id, end_reason, CASE WHEN ended_at IS NULL THEN 1 ELSE 0 END
		FROM peer_connection_sessions WHERE id = ?`, id).Scan(&conn, &reason, &open); err != nil {
		t.Fatal(err)
	}
	state := "ended"
	if open == 1 {
		state = "open"
	}
	return conn + "|" + state + "|" + reason
}

// TestReportsBindOnlyTheirOwnAttempt: an attempt's reference is random and
// its own; a report binds the open, unbound attempt of the reporting device
// that it names, once. A guessed reference, the old "nds:<row id>" form, a
// reference of another device, of an ended attempt or of an attempt that is
// bound already binds nothing.
func TestReportsBindOnlyTheirOwnAttempt(t *testing.T) {
	eachWithSignal(t, func(t *testing.T, sdb *store.DB, gdb db.Database) {
		a := startSession(t, gdb, &db.PeerConnectionSession{HostID: "111111111", PeerID: "222222222", Transport: "punch_hole"})
		b := startSession(t, gdb, &db.PeerConnectionSession{HostID: "333333333", PeerID: "222222222", Transport: "punch_hole"})
		ended := startSession(t, gdb, &db.PeerConnectionSession{HostID: "444444444", PeerID: "222222222", Transport: "punch_hole"})
		refA, refB, refEnded := refOf(t, sdb, a), refOf(t, sdb, b), refOf(t, sdb, ended)
		if refA == refB || !strings.HasPrefix(refA, "nds:") || len(refA) != 36 {
			t.Fatalf("references %q and %q", refA, refB)
		}
		if _, err := gdb.EndPeerConnectionSessionsOfHosts([]string{"444444444"}); err != nil {
			t.Fatal(err)
		}
		bind := func(host, ref, conn string) {
			report(t, gdb, db.AuditConnection{HostID: host, Action: "new", SessionID: "70", ConnID: conn, AuditRef: ref})
		}
		bind("111111111", "nds:"+strings.Repeat("0", 32), "5") // guessed
		bind("111111111", "nds:"+a, "5")                       // the old form of the row's id
		bind("111111111", refB, "5")                           // another device's attempt
		bind("444444444", refEnded, "5")                       // an ended attempt
		if got := sessionState(t, sdb, a) + " " + sessionState(t, sdb, b) + " " + sessionState(t, sdb, ended); got != "|open| |open| |ended|host_offline" {
			t.Fatalf("after the foreign references: %s", got)
		}
		bind("111111111", refA, "5")
		bind("111111111", refA, "6") // replayed with another connection
		if got := sessionState(t, sdb, a); got != "5|open|" {
			t.Fatalf("the attempt after its reference and a replay: %s, want bound to 5 once", got)
		}
	})
}

// TestClosesNeverFallThroughABinding: a close ends the attempt its
// reference names, or the open attempt bound to its connection; repeated,
// it changes nothing, and never ends an older client's open attempt of the
// same device. A close of an older client ends a session only when exactly
// one open attempt fits; with none or several nothing changes and the
// metrics count it.
func TestClosesNeverFallThroughABinding(t *testing.T) {
	eachWithSignal(t, func(t *testing.T, sdb *store.DB, gdb db.Database) {
		var mu sync.Mutex
		var unmatched []string
		db.SetUnmatchedCloseCounter(func(reason string) {
			mu.Lock()
			defer mu.Unlock()
			unmatched = append(unmatched, reason)
		})
		t.Cleanup(func() { db.SetUnmatchedCloseCounter(nil) })

		bound := startSession(t, gdb, &db.PeerConnectionSession{HostID: "111111111", PeerID: "222222222", Transport: "punch_hole"})
		report(t, gdb, db.AuditConnection{HostID: "111111111", PeerID: "222222222", Action: "new", SessionID: "70", ConnID: "5", AuditRef: refOf(t, sdb, bound)})
		// an unconfirmed attempt of the same controller from before that
		// report, which the old match of a close would find
		earlier := startSession(t, gdb, &db.PeerConnectionSession{HostID: "111111111", PeerID: "222222222", Transport: "punch_hole"})
		mustExec(t, sdb, `UPDATE peer_connection_sessions SET started_at = ? WHERE id = ?`, sessionStamp(sdb, base), earlier)
		// an older client's attempt from another controller of the same device
		legacy := startSession(t, gdb, &db.PeerConnectionSession{HostID: "111111111", PeerID: "555555555", Transport: "punch_hole"})
		report(t, gdb, db.AuditConnection{HostID: "111111111", PeerID: "555555555", Action: "connect", SessionID: "71"})

		report(t, gdb, db.AuditConnection{HostID: "111111111", Action: "close", SessionID: "70", ConnID: "5"})
		report(t, gdb, db.AuditConnection{HostID: "111111111", Action: "close", SessionID: "70", ConnID: "5"})
		if got := sessionState(t, sdb, bound) + " " + sessionState(t, sdb, earlier) + " " + sessionState(t, sdb, legacy); got != "5|ended|closed |open| |open|" {
			t.Fatalf("after a close and its repeat: %s, want the bound one closed and the others open", got)
		}
		// a close by reference of an attempt that is gone changes nothing
		report(t, gdb, db.AuditConnection{HostID: "111111111", Action: "close", SessionID: "71", AuditRef: refOf(t, sdb, bound)})
		if got := sessionState(t, sdb, legacy); got != "|open|" {
			t.Fatalf("a repeated close by reference ended %s", got)
		}
		// two open attempts of the older controller fit its close: nothing
		// changes
		mustExec(t, sdb, `UPDATE peer_connection_sessions SET started_at = ?, username = 'olga' WHERE id = ?`, sessionStamp(sdb, base), legacy)
		other := startSession(t, gdb, &db.PeerConnectionSession{HostID: "111111111", PeerID: "555555555", Username: "piet", Transport: "punch_hole"})
		report(t, gdb, db.AuditConnection{HostID: "111111111", PeerID: "555555555", Action: "connect", SessionID: "72"})
		report(t, gdb, db.AuditConnection{HostID: "111111111", Action: "close", SessionID: "72"})
		if got := sessionState(t, sdb, legacy) + " " + sessionState(t, sdb, other); got != "|open| |open|" {
			t.Fatalf("a close that fits two attempts ended one: %s", got)
		}
		// no attempt fits a close of a controller session nobody reported
		report(t, gdb, db.AuditConnection{HostID: "111111111", Action: "close", SessionID: "73"})
		mu.Lock()
		defer mu.Unlock()
		if strings.Join(unmatched, ",") != "several,none" {
			t.Errorf("counted %v, want several then none", unmatched)
		}
	})
}

// TestTwoWebClientsAtOnceAreTwoSessions: two console accounts opening the
// web client to one device at the same time get an attempt and a reference
// each, and the second doesn't end the first; the events name the account
// as the operator (#956) and no controller ID.
func TestTwoWebClientsAtOnceAreTwoSessions(t *testing.T) {
	eachWithSignal(t, func(t *testing.T, sdb *store.DB, gdb db.Database) {
		olga := startSession(t, gdb, &db.PeerConnectionSession{HostID: "111111111", PeerID: webRemotePeer, PeerName: "Web Remote", Username: "olga", Transport: "punch_hole"})
		piet := startSession(t, gdb, &db.PeerConnectionSession{HostID: "111111111", PeerID: webRemotePeer, PeerName: "Web Remote", Username: "piet", Transport: "punch_hole"})
		if olga == piet || refOf(t, sdb, olga) == refOf(t, sdb, piet) {
			t.Fatalf("two accounts share session %s", olga)
		}
		if got := sessionState(t, sdb, olga); got != "|open|" {
			t.Fatalf("the second account's attempt ended the first: %s", got)
		}
		at(t, sdb, olga, 0, -1)
		at(t, sdb, piet, 0, -1)
		// a row from before the account was recorded
		old := startSession(t, gdb, &db.PeerConnectionSession{HostID: "666666666", PeerID: webRemotePeer, PeerName: "Web Remote", Username: webRemoteUser, Transport: "punch_hole"})
		at(t, sdb, old, 0, -1)
		s := newService(t, sdb, &clock{t: base.Add(time.Hour)}, &audit{})
		forwardSessions(t, s)
		got := queued(t, sdb)
		for id, user := range map[string]string{olga: "olga", piet: "piet", old: ""} {
			ev := got["session.started:"+id]
			if ev.Data["from_id"] != "" || ev.Data["username"] != user || ev.Data["from_name"] != user {
				t.Errorf("session %s: %v, want no controller ID and the account %q", id, ev.Data, user)
			}
		}
	})
}
