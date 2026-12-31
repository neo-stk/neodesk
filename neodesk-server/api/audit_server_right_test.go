package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// A device reports that an administrator there allowed its server, or took
// that back. The event says how, by whom and who was connected, as the server
// knows the sessions; a repeat makes no other one, also once the server has
// forgotten its nonce, and nothing of it becomes an alarm. A report that isn't
// sealed, is about another device or has a type nobody knows leaves nothing.
func TestADeviceReportsThatItsServerWasAllowed(t *testing.T) {
	srv, id, uuid, key, responsePub, _ := newConnectionModeFixture(t)
	srv.auditLog.UseStore(srv.db)
	t.Cleanup(func() { srv.auditLog.Close() })
	if err := srv.db.UpsertPeer(&db.Peer{ID: "900100009", UUID: uuid}); err != nil {
		t.Fatal(err)
	}
	session := &db.PeerConnectionSession{HostID: id, PeerID: "900100001", Username: "anna", Transport: "punch_hole", Source: "signal"}
	if _, err := srv.db.StartPeerConnectionSession(session); err != nil {
		t.Fatal(err)
	}
	sequence := uint64(0)
	send := func(name, about, nonce string, typ int, info string, sealed bool, want int) {
		t.Helper()
		body := []byte(fmt.Sprintf(`{"id":%q,"uuid":%q,"nonce":%q,"typ":%d,"info":%q}`, about, uuid, nonce, typ, info))
		if sealed {
			sequence++
			envelope := sealClientHeartbeat(t, srv, id, key, sequence, json.RawMessage(body), responsePub)
			body, _ = json.Marshal(map[string]json.RawMessage{"neodesk_envelope": envelope})
		}
		req := httptest.NewRequest(http.MethodPost, "/api/audit/alarm", bytes.NewReader(body))
		if sealed {
			req.Header.Set("X-NeoDesk-Envelope", "1")
			req.Header.Set("X-NeoDesk-Device", id)
		}
		rec := httptest.NewRecorder()
		srv.secureEnvelopeMiddleware(http.HandlerFunc(srv.handleAuditAlarmPost)).ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%s: %d %s, want %d", name, rec.Code, rec.Body, want)
		}
	}
	// The writer stores the events behind the answer
	last := func(action audit.Action, count int) map[string]string {
		t.Helper()
		var entries []audit.Event
		for range 100 {
			if entries = srv.auditLog.RecentByAction(action, 10); len(entries) >= count {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if len(entries) != count || entries[0].Actor != id || entries[0].Target != id {
			t.Fatalf("%s: entries %+v, want %d of %s", action, entries, count, id)
		}
		return entries[0].Details
	}

	// Session one: the app claims "mallory", but the server knows it was anna,
	// so anna stands. Session two: the server doesn't know it, so the claimed
	// "ben" is kept apart in connected_claimed. Session three: only a peer id.
	full := fmt.Sprintf(`{"at":"2026-12-31T21:30:05+01:00","way":"server_page","admin":"PC-7\\boss","sessions":[{"conn_audit_ref":%q,"conn_id":"4","account":"mallory"},{"account":"ben"},{"conn_id":77,"peer_id":"900100055"}]}`, session.ConnRef)
	send("not sealed", id, "a", 13, full, false, http.StatusForbidden)
	send("about another device", "900100009", "b", 13, full, true, http.StatusForbidden)
	send("a type nobody knows", id, "c", 15, full, true, http.StatusBadRequest)
	send("no info", id, "d", 13, `gone`, true, http.StatusBadRequest)
	send("allowed", id, "e", 13, full, true, http.StatusOK)
	if got, want := last(audit.ActionServerAllowed, 1), map[string]string{
		"reported_by": "computer", "computer_time": "2026-12-31T20:30:05Z", "way": "server_page", "admin": `PC-7\boss`,
		"sessions": "3", "connected_accounts": "anna", "connected_claimed": "ben", "connected_devices": "900100055",
	}; !maps.Equal(got, want) {
		t.Errorf("allowed: %v, want %v", got, want)
	}
	send("the same again", id, "e", 13, full, true, http.StatusOK)
	send("the same after a restart", id, "f", 13, full, true, http.StatusOK)
	send("withdrawn, by a newer app", id, "g", 14, `{"way":"policy","at":7,"sessions":"none"}`, true, http.StatusOK)
	got := last(audit.ActionServerWithdrawn, 1)
	if _, err := time.Parse(time.RFC3339, got["computer_time"]); err != nil || len(got) != 2 || got["reported_by"] != "computer" {
		t.Errorf("withdrawn: %v", got)
	}
	last(audit.ActionServerAllowed, 1)
	if n, err := srv.db.CountAuditAlarms(db.AuditFilter{}); err != nil || n != 0 {
		t.Errorf("%d alarms, %v", n, err)
	}
}
