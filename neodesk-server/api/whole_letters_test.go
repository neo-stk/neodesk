package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/neo-stk/neodesk/neodesk-server/audit"
	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// A text that is too long ends with a whole letter: PostgreSQL refuses half a
// one, and with it the message or the device's details.
func TestLongTextsEndWithAWholeLetter(t *testing.T) {
	onboardStores(t, func(t *testing.T, srv *Server) {
		auditLog := audit.NewLogger("")
		t.Cleanup(func() { auditLog.Close() })
		srv.SetAuditLogger(auditLog)
		if err := srv.db.UpsertPeer(&db.Peer{ID: "PEERAAA1", UUID: "machine-a", Status: "OFFLINE"}); err != nil {
			t.Fatal(err)
		}
		// Two bytes each, and one letter in front shifts them over the limit
		long := "x" + strings.Repeat("ж", 5000)
		whole := func(what, got string, most int) {
			t.Helper()
			if !utf8.ValidString(got) || len(got) > most || len(got) < most-3 || !strings.HasPrefix(long, got) {
				t.Errorf("%s: %d bytes that end in %q, want whole letters up to %d", what, len(got), got[max(0, len(got)-4):], most)
			}
		}

		status, body := asConsole(t, srv, http.MethodPost, "/api/help/requests", fmt.Sprintf(`{"device_id":"PEERAAA1","hostname":"pc","message":%q}`, long))
		if status != http.StatusOK {
			t.Errorf("help request: %d %s", status, body)
		}
		if list, err := srv.db.ListHelpRequests(db.HelpRequestFilter{}); err != nil || len(list) != 1 {
			t.Errorf("help requests: %d %v", len(list), err)
		} else {
			whole("help message", list[0].Message, 2048)
		}

		status, body = asConsole(t, srv, http.MethodPost, "/api/chat/messages", fmt.Sprintf(`{"conversation_id":"PEERAAA1","from_id":"ben","from_name":"Ben","text":%q}`, long))
		if status != http.StatusOK && status != http.StatusCreated {
			t.Errorf("chat message: %d %s", status, body)
		}
		if list, err := srv.db.GetChatHistory("PEERAAA1", 10); err != nil || len(list) != 1 {
			t.Errorf("chat messages: %d %v", len(list), err)
		} else {
			whole("chat message", list[0].Text, 4096)
		}

		rec := httptest.NewRecorder()
		srv.handleClientSysinfo(rec, httptest.NewRequest(http.MethodPost, "/api/sysinfo", strings.NewReader(
			fmt.Sprintf(`{"id":"PEERAAA1","uuid":"machine-a","hostname":%q,"os":%q,"version":%q}`, long, long, long))))
		peer, err := srv.db.GetPeer("PEERAAA1")
		if rec.Body.String() != "SYSINFO_UPDATED" || err != nil {
			t.Fatalf("sysinfo: %s %v", rec.Body, err)
		}
		whole("host name", peer.Hostname, 255)
		whole("system", peer.OS, 255)
		whole("version", peer.Version, 64)
	})
}
