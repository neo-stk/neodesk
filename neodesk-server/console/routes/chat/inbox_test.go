package chat

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/access"
	"github.com/neo-stk/neodesk/neodesk-server/console/auditlog"
	"github.com/neo-stk/neodesk/neodesk-server/console/chatstore"
	"github.com/neo-stk/neodesk/neodesk-server/console/goapi"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
	"github.com/neo-stk/neodesk/neodesk-server/console/middleware"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// inboxWorld is the chat's HTTP routes of version 2 on a test database
// with the scope accounts (scope_test.go).
type inboxWorld struct {
	t       *testing.T
	db      *store.DB
	st      *chatstore.Store
	handler http.Handler
	// audits are the audit entries the routes wrote: action and details
	audits []string
	// auditLog are the same entries with the account that wrote them
	auditLog []auditEntry
}

// auditEntry is one audit entry the routes wrote.
type auditEntry struct {
	by      int64
	action  string
	details map[string]any
}

func newInboxWorld(t *testing.T, db *store.DB) *inboxWorld {
	t.Helper()
	return newInboxWorldWith(t, db, nil)
}

// newInboxWorldWith is newInboxWorld with api as the API server (nil for
// none) and the audit log on the test database.
func newInboxWorldWith(t *testing.T, db *store.DB, api http.Handler) *inboxWorld {
	t.Helper()
	ctx := context.Background()
	if err := chatstore.Ensure(ctx, db); err != nil {
		t.Fatal(err)
	}
	st := chatstore.New(db, nil)
	scope := realScope(t, db)
	w := &inboxWorld{t: t, db: db, st: st}
	hub := NewHub(HubOptions{Store: st, Scope: scope, IsAdmin: func(role string) bool { return role == "admin" },
		Holds: func(_ context.Context, role, p string) (bool, error) { return p != permAssign || role != "viewer", nil },
		Audit: func(_ context.Context, by int64, action string, details map[string]any) {
			b, _ := json.Marshal(details)
			w.audits = append(w.audits, action+" "+string(b))
			w.auditLog = append(w.auditLog, auditEntry{by: by, action: action, details: details})
		}})
	d := &kit.Deps{Router: kit.NewRouter(), Store: db, Chat: st, Access: access.New(db, access.NewDBRoleSource(nil), access.Options{DeviceScopeDefault: "restricted"})}
	if api != nil {
		d.GoAPI, d.Audit = goapi.New(api), auditlog.New(db)
	}
	registerInbox(d, hub).user = testUser
	handler := middleware.Bodies(middleware.BodyOptions{})(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		r = kit.Begin(r, httpx.TrustProxy{}, nil)
		who := &access.Context{}
		if user := testUser(r); user != nil {
			who = &access.Context{UserID: user.ID, HasUser: true, Role: user.Role}
		}
		kit.SetAccess(r, who)
		if !d.Router.Serve(rw, r) {
			http.NotFound(rw, r)
		}
	}))
	w.handler = handler
	return w
}

// send asks the routes with a JSON body as one of the scope accounts.
func (w *inboxWorld) send(who, method, target, body string) (int, map[string]any) {
	w.t.Helper()
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("X-Test-User", who)
	rec := httptest.NewRecorder()
	w.handler.ServeHTTP(rec, r)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// get asks the routes as one of the scope accounts and decodes the answer.
func (w *inboxWorld) get(who, target string) (int, map[string]any) {
	w.t.Helper()
	r := httptest.NewRequest("GET", target, nil)
	r.Header.Set("X-Test-User", who)
	rec := httptest.NewRecorder()
	w.handler.ServeHTTP(rec, r)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// legacy writes messages as the chat of version 1 stored them and runs the
// import of the first start.
func (w *inboxWorld) legacy(rows ...[3]string) {
	w.t.Helper()
	ctx := context.Background()
	for _, r := range rows {
		if _, err := w.db.Exec(ctx, `INSERT INTO chat_messages (conversation_id, from_id, from_name, text) VALUES (?, 'operator', ?, ?)`, r[0], r[1], r[2]); err != nil {
			w.t.Fatal(err)
		}
	}
	if _, err := w.st.ImportLegacy(ctx); err != nil {
		w.t.Fatal(err)
	}
}

// TestTeamListShowsOldMessagesToAdmins: the team list names the old
// messages of version 1 (history that maps to no two accounts) for admins,
// and for nobody else; the two people of an imported direct message find
// it among their conversations.
func TestTeamListShowsOldMessagesToAdmins(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newInboxWorld(t, db)
		w.legacy([3]string{"operator:ghost", "anna", "to someone gone"}, [3]string{"operator:ben", "anna", "for ben"})

		status, admin := w.get("admin", "/api/chat/team")
		old, _ := admin["old"].([]any)
		if status != 200 || len(old) != 1 {
			t.Fatalf("admin's team list: %d %v", status, admin)
		}
		first := old[0].(map[string]any)
		last, _ := first["last_message"].(map[string]any)
		if first["id"] != "old:operator:ghost" || first["title"] != "ghost" || last["text"] != "to someone gone" {
			t.Errorf("admin's old messages: %v", first)
		}
		for _, who := range []string{"anna", "ben"} {
			status, list := w.get(who, "/api/chat/team")
			if _, ok := list["old"]; status != 200 || ok {
				t.Errorf("%s's team list has old messages: %d %v", who, status, list)
			}
			convs, _ := list["conversations"].([]any)
			if len(convs) != 1 || convs[0].(map[string]any)["id"] != "dm:5:6" {
				t.Errorf("%s's conversations: %v", who, convs)
			}
		}
		if status, _ := w.get("anna", "/api/chat/conversations/old:operator:ghost"); status != 404 {
			t.Errorf("anna opening the old messages: %d", status)
		}
		if status, _ := w.get("admin", "/api/chat/conversations/old:operator:ghost"); status != 200 {
			t.Errorf("admin opening the old messages: %d", status)
		}
	})
}

// TestReopeningWritesItsAuditEntryOnce: reopening a closed conversation
// is in the audit log, as closing it is, and adds one "reopened" line;
// reopening one that is open again changes nothing.
func TestReopeningWritesItsAuditEntryOnce(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newInboxWorld(t, db)
		if status, out := w.send("anna", "POST", "/api/chat/conversations/dev1/close", `{"note":"done"}`); status != 200 {
			t.Fatalf("close: %d %v", status, out)
		}
		for i := 0; i < 2; i++ {
			if status, out := w.send("anna", "POST", "/api/chat/conversations/dev1/reopen", `{}`); status != 200 || out["conversation"].(map[string]any)["state"] != "open" {
				t.Fatalf("reopen %d: %d %v", i+1, status, out)
			}
		}
		var reopened []auditEntry
		for _, e := range w.auditLog {
			if e.action == "chat_reopened" {
				reopened = append(reopened, e)
			}
		}
		if len(reopened) != 1 || reopened[0].by != scopeAccounts["anna"].ID || reopened[0].details["conversation_id"] != "dev1" {
			t.Errorf("chat_reopened entries: %+v (all: %v)", reopened, w.audits)
		}
		var lines int
		if err := db.QueryRow(context.Background(), `SELECT COUNT(*) FROM chat_messages WHERE conversation_id = 'dev1' AND text LIKE '%"reopened"%'`).Scan(&lines); err != nil {
			t.Fatal(err)
		}
		if lines != 1 {
			t.Errorf("%d reopened lines in the thread, want 1", lines)
		}
	})
}

// TestClosingResolvesHelpRequestsInTheAuditLog: Close with "resolve the
// help request" resolves the computer's open request through the API
// server and writes the same audit entry as Mark resolved on the Help
// requests page, so the log and that page name who resolved it.
func TestClosingResolvesHelpRequestsInTheAuditLog(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		var resolved []string
		api := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			rw.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == "GET" && r.URL.Path == "/api/help/requests" && r.URL.Query().Get("status") == "pending":
				_, _ = rw.Write([]byte(`{"requests":[{"id":7,"device_id":"dev1","status":"pending"}]}`))
			case r.Method == "GET" && r.URL.Path == "/api/help/requests":
				_, _ = rw.Write([]byte(`{"requests":[]}`))
			case r.Method == "POST" && r.URL.Path == "/api/help/requests/7/resolve":
				resolved = append(resolved, r.URL.Path)
				_, _ = rw.Write([]byte(`{"id":7,"status":"resolved"}`))
			default:
				http.NotFound(rw, r)
			}
		})
		w := newInboxWorldWith(t, db, api)
		status, out := w.send("anna", "POST", "/api/chat/conversations/dev1/close", `{"note":"","resolve_help_request":true}`)
		if status != 200 || out["help_requests_resolved"] != float64(1) || len(resolved) != 1 {
			t.Fatalf("close: %d %v, resolved %v", status, out, resolved)
		}
		var by int64
		var details string
		err := db.QueryRow(context.Background(), `SELECT user_id, details FROM audit_log WHERE action = 'help_request_resolved'`).Scan(&by, &details)
		if err != nil || by != scopeAccounts["anna"].ID || details != "Help request 7 resolved" {
			t.Errorf("audit entry: %d %q (%v)", by, details, err)
		}
	})
}

// TestLinkTakesOnlyATicketTheAccountReads: a support conversation links
// to a ticket that exists and that the account may read as the ticket
// routes decide; any other ticket id is answered 404 and the
// conversation keeps its link.
func TestLinkTakesOnlyATicketTheAccountReads(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newInboxWorld(t, db)
		ctx := context.Background()
		for _, q := range []string{
			// as tickets.Ensure adds it at every start
			`ALTER TABLE tickets ADD COLUMN source TEXT NOT NULL DEFAULT 'staff'`,
			`INSERT INTO tickets (id, title, device_id, created_by) VALUES (1, 'Printer', 'dev1', 'admin')`,
			`INSERT INTO tickets (id, title, device_id, created_by) VALUES (2, 'Other device', 'dev2', 'admin')`,
			`INSERT INTO tickets (id, title, created_by, assigned_to) VALUES (3, 'No device', 'admin', 'cleo')`,
			`INSERT INTO tickets (id, title, created_by) VALUES (4, 'No device, opened by anna', 'anna')`,
		} {
			if _, err := db.Exec(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		if _, err := w.st.Post(ctx, chatstore.Message{ConversationID: "dev1", From: chatstore.System(), Text: "hello"}, nil); err != nil {
			t.Fatal(err)
		}
		link := func(who string, ticket int) (int, any) {
			status, out := w.send(who, "POST", "/api/chat/conversations/dev1/link", `{"ticket_id":`+strconv.Itoa(ticket)+`}`)
			conv, _ := out["conversation"].(map[string]any)
			return status, conv["ticket_id"]
		}
		for _, c := range []struct {
			who    string
			ticket int
			status int
		}{
			{"anna", 99, 404}, // no such ticket
			{"anna", 2, 404},  // a device outside anna's scope
			{"anna", 1, 200},
			{"anna", 3, 200}, // tickets without a device are for everyone
			{"cleo", 1, 404}, // a viewer reads only the tickets assigned to it
			{"cleo", 3, 200},
		} {
			if status, _ := link(c.who, c.ticket); status != c.status {
				t.Errorf("%s links ticket %d: %d, want %d", c.who, c.ticket, status, c.status)
			}
		}
		// With the setting on "own" they are the assignee's and the opener's
		if _, err := db.Exec(ctx, `INSERT INTO settings (key, value) VALUES ('tickets_without_device', 'own')`); err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			who    string
			ticket int
			status int
		}{{"anna", 3, 404}, {"anna", 4, 200}, {"cleo", 3, 200}} {
			if status, _ := link(c.who, c.ticket); status != c.status {
				t.Errorf("own: %s links ticket %d: %d, want %d", c.who, c.ticket, status, c.status)
			}
		}
		if c, err := w.st.Conversation(ctx, "dev1"); err != nil || c.TicketID != 3 {
			t.Errorf("the conversation links ticket %d (%v), want 3", c.TicketID, err)
		}
	})
}

// The status of a socket is written while others read who is online.
func TestStatusWhileOthersReadIt(t *testing.T) {
	hub, anna := NewHub(HubOptions{}), scopeAccounts["anna"]
	m := &member{user: &anna, status: "online"}
	hub.members[m] = struct{}{}
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 100 {
			hub.Online()
		}
	})
	for range 100 {
		hub.setStatus(m, "away")
	}
	wg.Wait()
	if got := hub.Online()[anna.ID]; got != "away" {
		t.Errorf("status %q", got)
	}
}
