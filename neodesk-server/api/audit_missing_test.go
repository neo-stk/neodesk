package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// A device reports that records of it were refused for their size. The
// server events get one entry that counts them, a repeat counts once, and
// nothing of it becomes an alarm. A report that isn't sealed, or is about
// another device than the one that sealed it, leaves nothing.
func TestADeviceReportsItsMissingRecords(t *testing.T) {
	srv, id, uuid, key, responsePub, _ := newConnectionModeFixture(t)
	srv.auditLog.UseStore(srv.db)
	t.Cleanup(func() { srv.auditLog.Close() })
	if err := srv.db.UpsertPeer(&db.Peer{ID: "900100009", UUID: uuid}); err != nil {
		t.Fatal(err)
	}
	sequence := uint64(0)
	for _, c := range []struct {
		name, about, nonce, info, extra string
		sealed                          bool
		want                            int
	}{
		{"not sealed", id, "a", `{"kind":"file","size":30000}`, ``, false, http.StatusForbidden},
		{"about another device", "900100009", "b", `{"kind":"file","size":30000}`, ``, true, http.StatusForbidden},
		{"no such kind", id, "c", `{"kind":"chat","size":30000}`, ``, true, http.StatusBadRequest},
		{"a file transfer", id, "d", `{"kind":"file","size":30000}`, `,"age_seconds":7200`, true, http.StatusOK},
		{"the same again", id, "d", `{"kind":"file","size":30000}`, `,"age_seconds":7201`, true, http.StatusOK},
		{"a session", id, "e", `{"kind":"conn","size":20000}`, ``, true, http.StatusOK},
		{"without its size", id, "f", `{"kind":"file"}`, ``, true, http.StatusOK},
	} {
		body := []byte(fmt.Sprintf(`{"id":%q,"uuid":%q,"nonce":%q,"typ":12,"info":%q%s}`, c.about, uuid, c.nonce, c.info, c.extra))
		if c.sealed {
			sequence++
			envelope := sealClientHeartbeat(t, srv, id, key, sequence, json.RawMessage(body), responsePub)
			body, _ = json.Marshal(map[string]json.RawMessage{"neodesk_envelope": envelope})
		}
		req := httptest.NewRequest(http.MethodPost, "/api/audit/alarm", bytes.NewReader(body))
		if c.sealed {
			req.Header.Set("X-NeoDesk-Envelope", "1")
			req.Header.Set("X-NeoDesk-Device", id)
		}
		rec := httptest.NewRecorder()
		srv.secureEnvelopeMiddleware(http.HandlerFunc(srv.handleAuditAlarmPost)).ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, rec.Code, rec.Body, c.want)
		}
	}
	entries := srv.auditLog.RecentByAction(audit.ActionAuditRecordsMissing, 10)
	if len(entries) != 1 || entries[0].Target != id {
		t.Fatalf("entries %+v, want one about %s", entries, id)
	}
	d := entries[0].Details
	if d["count"] != "3" || d["file_transfers"] != "2" || d["sessions"] != "1" || d["alarms"] != "" || d["largest_bytes"] != "30000" || d["first_at"] >= d["last_at"] {
		t.Errorf("details %v", d)
	}
	if n, err := srv.db.CountAuditAlarms(db.AuditFilter{}); err != nil || n != 0 {
		t.Errorf("%d alarms, %v", n, err)
	}
}
