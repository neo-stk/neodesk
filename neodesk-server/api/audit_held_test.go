package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/clientaudit"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
)

// A report the app held back has the time it happened, and its event too. Only
// the device itself can say so, in an envelope; no value of the age refuses a
// report. A repeat is answered as stored however late it comes, and nothing is
// sent on twice.
func TestReportsTheAppHeldBack(t *testing.T) {
	srv, id, uuid, key, responsePub, _ := newConnectionModeFixture(t)
	bus := events.NewBus()
	srv.SetEventBus(bus)
	sub := bus.SubscribeBuffered("", 32)
	sequence := uint64(0)
	send := func(sealed bool, path, nonce, extra string) {
		t.Helper()
		report := fmt.Sprintf(`{"id":%q,"uuid":%q,"nonce":%q,"path":"/x","type":0,"typ":2,"info":"{}"%s}`, id, uuid, nonce, extra)
		handler := map[string]http.HandlerFunc{"file": srv.handleAuditFilePost, "alarm": srv.handleAuditAlarmPost}[path]
		body := []byte(report)
		if sealed {
			sequence++
			envelope := sealClientHeartbeat(t, srv, id, key, sequence, json.RawMessage(report), responsePub)
			body, _ = json.Marshal(map[string]json.RawMessage{"neodesk_envelope": envelope})
		}
		req := httptest.NewRequest(http.MethodPost, "/api/audit/"+path, bytes.NewReader(body))
		if sealed {
			req.Header.Set("X-NeoDesk-Envelope", "1")
			req.Header.Set("X-NeoDesk-Device", id)
		}
		rec := httptest.NewRecorder()
		srv.secureEnvelopeMiddleware(handler).ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", path, nonce, rec.Code, rec.Body)
		}
	}
	for _, path := range []string{"file", "alarm"} {
		for _, c := range []struct {
			nonce, extra string
			sealed       bool
			age          time.Duration
		}{
			{"held", `,"age_seconds":7200`, true, 2 * time.Hour},
			{"six-days", `,"age_seconds":518400`, true, 6 * 24 * time.Hour},
			{"at-once", ``, true, 0},
			{"unsealed", `,"age_seconds":7200`, false, 0},
			{"negative", `,"age_seconds":-5`, true, 0},
			{"text", `,"age_seconds":"7200"`, true, 0},
			{"too-long", `,"age_seconds":1e300`, true, clientaudit.MaxHeld},
		} {
			for repeat := range 2 {
				send(c.sealed, path, c.nonce, c.extra)
				select {
				case ev := <-sub.Ch:
					at, _ := time.Parse(time.RFC3339, ev.Data["occurred_at"])
					switch age := time.Since(at); {
					case repeat > 0:
						t.Errorf("%s %s: the repeat sent an event", path, c.nonce)
					case c.age == 0 && !at.IsZero(), c.age > 0 && (age < c.age || age > c.age+30*time.Second):
						t.Errorf("%s %s: the event happened at %v", path, c.nonce, at)
					}
				default:
					if repeat == 0 {
						t.Errorf("%s %s: no event", path, c.nonce)
					}
				}
				// the memory of the last five minutes has forgotten it
				srv.auditNonces = clientaudit.NewNonces()
			}
			if at := newestRecord(t, srv, path); at < c.age || at > c.age+30*time.Second {
				t.Errorf("%s %s: the record is %v old, want %v", path, c.nonce, at, c.age)
			}
		}
	}
	files, err1 := srv.db.CountAuditFiles(db.AuditFilter{HostID: id})
	alarms, err2 := srv.db.CountAuditAlarms(db.AuditFilter{HostID: id})
	if err1 != nil || err2 != nil || files != 7 || alarms != 7 {
		t.Errorf("%d files and %d alarms (%v, %v), want 7 of each", files, alarms, err1, err2)
	}
}

// The app learns how old a record may be, only from inside the sealed answer to
// its heartbeat.
func TestTheSealedHeartbeatSaysHowOldARecordMayBe(t *testing.T) {
	srv, id, uuid, key, responsePub, responsePriv := newConnectionModeFixture(t)
	identity := desktopIdentity(id, uuid, "normal")
	raw, _ := json.Marshal(identity)
	rec := httptest.NewRecorder()
	srv.handleClientHeartbeat(rec, httptest.NewRequest(http.MethodPost, "/api/heartbeat", bytes.NewReader(raw)))
	if bytes.Contains(rec.Body.Bytes(), []byte("audit_max_age_seconds")) {
		t.Errorf("a plain answer says it: %s", rec.Body)
	}
	answer := postHeartbeat(t, srv, id, uuid, sealClientHeartbeat(t, srv, id, key, 1, identity, responsePub))
	if _, plain := answer["audit_max_age_seconds"]; plain {
		t.Error("it is also outside the envelope")
	}
	sealed := openSealedHeartbeat(t, srv, answer, responsePriv)
	if got := sealed["audit_max_age_seconds"]; got != clientaudit.MaxHeld.Seconds() {
		t.Errorf("the sealed answer says %v, want %v", got, clientaudit.MaxHeld.Seconds())
	}
}

// newestRecord is the age of the record stored last.
func newestRecord(t *testing.T, srv *Server, path string) time.Duration {
	t.Helper()
	newest, at := int64(0), time.Time{}
	note := func(id int64, created time.Time) {
		if id > newest {
			newest, at = id, created
		}
	}
	if path == "file" {
		rows, err := srv.db.ListAuditFiles(db.AuditFilter{})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			note(r.ID, r.CreatedAt.Time)
		}
	} else {
		rows, err := srv.db.ListAuditAlarms(db.AuditFilter{})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			note(r.ID, r.CreatedAt.Time)
		}
	}
	return time.Since(at)
}
