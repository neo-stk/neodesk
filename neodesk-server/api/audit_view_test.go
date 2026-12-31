package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	eventsModule "github.com/neodeskapp/neodesk/neodesk-server/events"
)

// auditFixture is scopedFixture with an account, rv_op, that may read the
// audit log and doesn't see PEERAAA1. It returns the account's token and
// the store its devices come from.
func auditFixture(t *testing.T) (*Server, map[string]string, *mockPanelACLStore) {
	t.Helper()
	srv := scopedFixture(t)
	srv.jwtManager = auth.NewJWTManager("test-jwt-secret-0123456789abcdef", time.Hour)
	if err := srv.db.SetRolePermission(auth.RoleOperator, auth.PermAuditView, true); err != nil {
		t.Fatal(err)
	}
	if err := srv.db.CreateUser(&db.User{Username: "rv_op", PasswordHash: "x", Role: auth.RoleOperator}); err != nil {
		t.Fatal(err)
	}
	token, err := srv.jwtManager.Generate("rv_op", auth.RoleOperator)
	if err != nil {
		t.Fatal(err)
	}
	return srv, bearer(token), srv.panelStore.(*mockPanelACLStore)
}

// TestAuditListsOfALimitedAccount: the server events and the apps' reports
// on the API server's port, for a token of an account limited to some
// devices.
func TestAuditListsOfALimitedAccount(t *testing.T) {
	srv, token, _ := auditFixture(t)
	srv.auditLog.Log(audit.ActionPeerBanned, "boss", "PEERAAA1", nil)
	srv.auditLog.Log(audit.ActionPeerBanned, "boss", "PEERBBB2", nil)
	srv.auditLog.Log(audit.ActionConfigChanged, "boss", "some_setting", nil)
	srv.auditLog.Log(audit.ActionAuthLogin, "10.0.0.1", "rv_op", nil)
	for _, host := range []string{"PEERAAA1", "PEERBBB2"} {
		if _, err := srv.db.InsertAuditConnection(&db.AuditConnection{HostID: host, PeerID: "CALLER", Action: "new"}); err != nil {
			t.Fatal(err)
		}
		if _, err := srv.db.InsertAuditFile(&db.AuditFile{HostID: host, PeerID: "CALLER"}); err != nil {
			t.Fatal(err)
		}
		if _, err := srv.db.InsertAuditAlarm(&db.AuditAlarm{HostID: host, PeerID: "CALLER"}); err != nil {
			t.Fatal(err)
		}
	}
	for path, total := range map[string]string{
		"/api/audit/events": `"total":2`, "/api/audit/conn": `"total":1`, "/api/audit/file": `"total":1`, "/api/audit/alarm": `"total":1`, "/api/audit": `"id":1`,
	} {
		status, body := listenerCall(t, srv, http.MethodGet, path, "", token)
		if status != http.StatusOK || strings.Contains(body, "PEERAAA1") || strings.Contains(body, "some_setting") || !strings.Contains(body, "PEERBBB2") || !strings.Contains(body, total) {
			t.Errorf("GET %s: %d %s, want the entries about PEERBBB2 and itself with %s", path, status, body, total)
		}
		if strings.Contains(body, `"id":2`) {
			t.Errorf("GET %s: %s, a row keeps the table's number", path, body)
		}
		if status, body := asConsole(t, srv, http.MethodGet, path, ""); status != http.StatusOK || !strings.Contains(body, "PEERAAA1") {
			t.Errorf("GET %s as the console: %d %s, want every entry", path, status, body)
		}
	}
}

// failingGrants is a panel store that can't read an account's devices.
type failingGrants struct{ *mockPanelACLStore }

func (failingGrants) ListUserPeerGrants(int64) ([]string, error) {
	return nil, errors.New("the database is away")
}

// TestAuditListsWithoutTheDevices: when the account's devices can't be read
// there are no entries, and the answer says why.
func TestAuditListsWithoutTheDevices(t *testing.T) {
	srv, token, store := auditFixture(t)
	store.userIDs["rv_op"] = 8
	srv.SetPanelStore(failingGrants{store})
	srv.auditLog.Log(audit.ActionPeerBanned, "boss", "PEERBBB2", nil)
	for _, path := range []string{"/api/audit/events", "/api/audit/conn", "/api/audit/file", "/api/audit/alarm", "/api/audit"} {
		if status, body := listenerCall(t, srv, http.MethodGet, path, "", token); status != http.StatusInternalServerError || !strings.Contains(body, "audit_devices_unknown") {
			t.Errorf("GET %s: %d %s, want 500", path, status, body)
		}
	}
}

// TestEventsSocketFollowsTheAccount: the live events are those the account
// may see when they happen. Its devices, its role and its permission can
// change while the socket is open; what was read about them is good for
// eventViewFor, which old makes pass.
func TestEventsSocketFollowsTheAccount(t *testing.T) {
	srv, token, store := auditFixture(t)
	front := httptest.NewServer(srv.ListenerHandler())
	defer front.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(front.URL, "http")+"/api/ws/events",
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {token["Authorization"]}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	online := func(id string) {
		srv.eventBus.Publish(eventsModule.Event{Type: eventsModule.EventPeerOnline, Data: map[string]string{"id": id}})
	}
	old := func() {
		srv.eventViews.mu.Lock()
		defer srv.eventViews.mu.Unlock()
		for _, v := range srv.eventViews.views {
			v.at = v.at.Add(-eventViewFor)
		}
	}
	next := func() string {
		t.Helper()
		_, raw, err := conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var event struct{ Data map[string]string }
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		return event.Data["id"]
	}
	// The subscription starts a moment after the handshake
	for deadline := time.Now().Add(15 * time.Second); srv.eventBus.Count() == 0 && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}

	online("PEERAAA1")
	srv.eventBus.Publish(eventsModule.Event{Type: eventsModule.EventBlocklistAdd, Data: map[string]string{"id": "PEERBBB2"}})
	online("PEERBBB2")
	if got := next(); got != "PEERBBB2" {
		t.Errorf("the first event is about %q, want PEERBBB2: the ones before are not the account's", got)
	}

	// PEERBBB2 goes to the other account, PEERAAA1 is for everyone
	store.members[1] = []string{"PEERBBB2"}
	old()
	online("PEERBBB2")
	online("PEERAAA1")
	if got := next(); got != "PEERAAA1" {
		t.Errorf("after the change the event is about %q, want PEERAAA1", got)
	}

	// Without the permission the socket ends
	if err := srv.db.SetRolePermission(auth.RoleOperator, auth.PermAuditView, false); err != nil {
		t.Fatal(err)
	}
	old()
	online("PEERAAA1")
	if _, _, err := conn.Read(ctx); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Errorf("the socket of an account without the permission: %v, want it closed", err)
	}
}

// TestEventViewsAreSharedForAWhile: many events and sockets of one account
// share one reading, another account has its own, and an old one is read
// again.
func TestEventViewsAreSharedForAWhile(t *testing.T) {
	var views eventViews
	var reads atomic.Int32
	read := func() (*db.AuditView, error) {
		reads.Add(1)
		time.Sleep(20 * time.Millisecond)
		return &db.AuditView{}, nil
	}
	now := time.Now()
	var sockets sync.WaitGroup
	for range 8 {
		sockets.Go(func() {
			for range 100 {
				if view, err := views.of("anna", now, read); view == nil || err != nil {
					t.Errorf("view %v, %v", view, err)
				}
			}
		})
	}
	sockets.Wait()
	if n := reads.Load(); n != 1 {
		t.Errorf("%d readings for one account, want 1", n)
	}
	_, _ = views.of("bert", now, read)
	_, _ = views.of("anna", now.Add(eventViewFor), read)
	if n := reads.Load(); n != 3 || len(views.views) != 1 {
		t.Errorf("%d readings and %d kept, want 3 and the last one alone", n, len(views.views))
	}
}
