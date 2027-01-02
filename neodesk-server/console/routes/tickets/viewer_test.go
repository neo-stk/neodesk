package tickets

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// TestAViewerReadsOnlyItsOwnTickets: a viewer reads a ticket, its
// comments, its attachments and their files only when the ticket is
// assigned to it; another ticket answers as one that does not exist, on
// every route that names a ticket or an attachment, and the counts take
// only the viewer's tickets. Other roles read every ticket (BUGS RV62).
func TestAViewerReadsOnlyItsOwnTickets(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		g := newGroup(t, db)
		withUsers(t, db)
		g.want(g.do("admin", "POST", "/api/tickets", `{"title":"Secret","description":"about C","device_id":"C","assigned_to":"e2e_operator"}`), 201, "")
		g.want(g.do("admin", "POST", "/api/tickets", `{"title":"Mine","assigned_to":"e2e_viewer"}`), 201, "")
		g.want(g.do("admin", "POST", "/api/tickets", `{"title":"Nobody's"}`), 201, "")
		for _, id := range []string{"1", "2", "3"} {
			g.want(g.do("admin", "POST", "/api/tickets/"+id+"/comments", `{"body":"comment on `+id+`"}`), 201, "")
			g.want(g.do("admin", "POST", "/api/tickets/"+id+"/attachments", `{"filename":"file`+id+`.txt","data":"aGVsbG8="}`), 201, "")
		}
		for _, id := range []string{"1", "3"} {
			g.want(g.do("viewer", "GET", "/api/tickets/"+id, ""), 404, `{"error":"Ticket not found"}`)
			g.want(g.do("viewer", "GET", "/api/tickets/"+id+"/comments", ""), 200, `{"comments":[]}`)
			g.want(g.do("viewer", "GET", "/api/tickets/"+id+"/attachments", ""), 200, `{"attachments":[]}`)
			g.want(g.do("viewer", "GET", "/api/tickets/attachments/"+id, ""), 404, `{"error":"Attachment not found"}`)
		}
		g.want(g.do("viewer", "GET", "/api/tickets/stats", ""), 200, `{"total":1,"open":1,"in_progress":0,"resolved":0,"closed":0}`)
		mine := g.do("viewer", "GET", "/api/tickets/2", "")
		if mine.Code != 200 || !contains(mine.Body.String(), `"title":"Mine"`, `comment on 2`, `file2.txt`) {
			t.Errorf("the viewer's own ticket: %d %s", mine.Code, mine.Body.String())
		}
		if rec := g.do("viewer", "GET", "/api/tickets/2/comments", ""); !contains(rec.Body.String(), "comment on 2") {
			t.Errorf("the comments of the viewer's own ticket: %d %s", rec.Code, rec.Body.String())
		}
		if rec := g.do("viewer", "GET", "/api/tickets/2/attachments", ""); !contains(rec.Body.String(), "file2.txt") {
			t.Errorf("the attachments of the viewer's own ticket: %d %s", rec.Code, rec.Body.String())
		}
		g.want(g.do("viewer", "GET", "/api/tickets/attachments/2", ""), 200, "hello")
		for _, role := range []string{"operator", "admin"} {
			if rec := g.do(role, "GET", "/api/tickets/1", ""); rec.Code != 200 || !contains(rec.Body.String(), `"title":"Secret"`, "comment on 1", "file1.txt") {
				t.Errorf("ticket 1 as %s: %d %s", role, rec.Code, rec.Body.String())
			}
			g.want(g.do(role, "GET", "/api/tickets/attachments/1", ""), 200, "hello")
			g.want(g.do(role, "GET", "/api/tickets/stats", ""), 200, `{"total":3,"open":3,"in_progress":0,"resolved":0,"closed":0}`)
		}
	})
}

// TestTicketsWithoutADevice: with the setting on "own" an account limited
// to some devices reads, lists and counts a ticket that names no device
// only when it is assigned to it or it opened it, also in the bell; an
// account without a limit reads them all.
func TestTicketsWithoutADevice(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		g := newGroup(t, db)
		ctx := context.Background()
		for _, q := range []string{
			`INSERT INTO settings (key, value) VALUES ('device_scope_default', 'restricted'), ('tickets_without_device', 'own')`,
			`INSERT INTO users (id, username, password_hash, role) VALUES (5, 'e2e_operator', 'x', 'operator')`,
			`INSERT INTO user_peer_grants (user_id, peer_id) VALUES (5, 'A')`,
			`INSERT INTO tickets (id, title, device_id, created_by, assigned_to, source, status, priority) VALUES
				(1, 'On A', 'A', 'e2e_admin', NULL, 'staff', 'open', 'medium'), (2, 'On C', 'C', 'e2e_admin', 'e2e_operator', 'staff', 'open', 'medium'),
				(3, 'Of an admin', NULL, 'e2e_admin', NULL, 'staff', 'open', 'medium'), (4, 'By mail', '', 'mail:a@example.org', NULL, 'mail', 'open', 'medium'),
				(5, 'Mail for the operator', NULL, 'mail:b@example.org', 'e2e_operator', 'mail', 'open', 'medium'),
				(6, 'Of the operator', '', 'e2e_operator', NULL, 'staff', 'open', 'medium'),
				(7, 'Of a sender by that name', NULL, 'e2e_operator', NULL, 'mail', 'open', 'medium')`,
		} {
			if _, err := db.Exec(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		reads := map[string]bool{"1": true, "2": false, "3": false, "4": false, "5": true, "6": true, "7": false}
		check := func(role string, all bool) {
			t.Helper()
			list, n := g.do(role, "GET", "/api/tickets", "").Body.String(), 0
			for id, own := range reads {
				want := own || all
				if want {
					n++
				}
				if got := strings.Contains(list, `"id":`+id+`,`) || strings.Contains(list, `"id":"`+id+`"`); got != want {
					t.Errorf("the list of %s holds ticket %s: %v, want %v", role, id, got, want)
				}
				status := map[bool]int{true: 200, false: 404}[want]
				if rec := g.do(role, "GET", "/api/tickets/"+id, ""); rec.Code != status {
					t.Errorf("ticket %s as %s: %d, want %d", id, role, rec.Code, status)
				}
			}
			if rec := g.do(role, "GET", "/api/tickets/stats", ""); !strings.Contains(rec.Body.String(), `{"total":`+strconv.Itoa(n)+`,`) {
				t.Errorf("the counts of %s: %s, want %d", role, rec.Body, n)
			}
		}
		check("operator", false)
		check("admin", true)
		if _, err := db.Exec(ctx, `UPDATE settings SET value = 'all' WHERE key = 'tickets_without_device'`); err != nil {
			t.Fatal(err)
		}
		for id := range reads {
			reads[id] = id != "2"
		}
		check("operator", false)
	})
}

// TestScopeAndInternalComments: an operator whose device scope is limited
// (here by a restricted default and a grant of device A) reads, lists,
// counts, changes and comments only the tickets of device A and those of
// no device, and writes no ticket for another device; the ticket of
// device C answers as one that does not exist on every route. Internal
// comments are for accounts with device.edit: a guest_issuer, who may read
// tickets, gets none (BUGS RV62, A98).
func TestScopeAndInternalComments(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		g := newGroup(t, db)
		ctx := context.Background()
		for _, q := range []string{
			`INSERT INTO settings (key, value) VALUES ('device_scope_default', 'restricted')`,
			`INSERT INTO users (id, username, password_hash, role) VALUES (5, 'e2e_operator', 'x', 'operator')`,
			`INSERT INTO user_peer_grants (user_id, peer_id) VALUES (5, 'A')`,
		} {
			if _, err := db.Exec(ctx, q); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		g.want(g.do("admin", "POST", "/api/tickets", `{"title":"About A","device_id":"A"}`), 201, "")
		g.want(g.do("admin", "POST", "/api/tickets", `{"title":"About C","device_id":"C"}`), 201, "")
		g.want(g.do("admin", "POST", "/api/tickets", `{"title":"About nothing"}`), 201, "")
		for _, id := range []string{"1", "2", "3"} {
			g.want(g.do("admin", "POST", "/api/tickets/"+id+"/comments", `{"body":"public `+id+`"}`), 201, "")
			g.want(g.do("admin", "POST", "/api/tickets/"+id+"/comments", `{"body":"internal `+id+`","is_internal":true}`), 201, "")
			g.want(g.do("admin", "POST", "/api/tickets/"+id+"/attachments", `{"filename":"file`+id+`.txt","data":"aGVsbG8="}`), 201, "")
		}

		titles := func(body string) string {
			var list struct {
				Tickets []struct {
					Title string `json:"title"`
				} `json:"tickets"`
			}
			if err := json.Unmarshal([]byte(body), &list); err != nil {
				t.Fatalf("list: %s", body)
			}
			var out []string
			for _, item := range list.Tickets {
				out = append(out, item.Title)
			}
			return strings.Join(out, ",")
		}
		if rec := g.do("operator", "GET", "/api/tickets", ""); rec.Code != 200 || titles(rec.Body.String()) != "About nothing,About A" {
			t.Errorf("the operator's list: %d %s", rec.Code, rec.Body.String())
		}
		if rec := g.do("admin", "GET", "/api/tickets", ""); titles(rec.Body.String()) != "About nothing,About C,About A" {
			t.Errorf("the admin's list: %s", rec.Body.String())
		}
		g.want(g.do("operator", "GET", "/api/tickets/stats", ""), 200, `{"total":2,"open":2,"in_progress":0,"resolved":0,"closed":0}`)
		g.want(g.do("operator", "GET", "/api/tickets/2", ""), 404, `{"error":"Ticket not found"}`)
		g.want(g.do("operator", "GET", "/api/tickets/2/comments", ""), 200, `{"comments":[]}`)
		g.want(g.do("operator", "GET", "/api/tickets/2/attachments", ""), 200, `{"attachments":[]}`)
		g.want(g.do("operator", "GET", "/api/tickets/attachments/2", ""), 404, `{"error":"Attachment not found"}`)
		g.want(g.do("operator", "PATCH", "/api/tickets/2", `{"status":"closed"}`), 404, `{"error":"Ticket not found"}`)
		g.want(g.do("operator", "DELETE", "/api/tickets/2", ""), 404, `{"error":"Ticket not found"}`)
		g.want(g.do("admin", "PATCH", "/api/tickets/2", `{"status":"closed"}`), 200, "")
		g.want(g.do("operator", "POST", "/api/tickets/2/reopen", ""), 404, `{"error":"Ticket not found"}`)
		g.want(g.do("admin", "PATCH", "/api/tickets/2", `{"status":"open"}`), 200, "")
		g.want(g.do("operator", "POST", "/api/tickets/2/comments", `{"body":"hi"}`), 404, "")
		g.want(g.do("operator", "POST", "/api/tickets/2/attachments", `{"filename":"x.txt","data":"aGVsbG8="}`), 404, "")
		const outside = `{"error":"Device is outside your device scope"}`
		g.want(g.do("operator", "POST", "/api/tickets", `{"title":"Mine","device_id":"C"}`), 403, outside)
		g.want(g.do("operator", "PATCH", "/api/tickets/1", `{"device_id":"C"}`), 403, outside)
		if got := rows(t, db, "SELECT title || ':' || COALESCE(device_id, '') || ':' || COALESCE(status, '') FROM tickets ORDER BY id"); got != "About A:A:open,About C:C:open,About nothing::open" {
			t.Errorf("the tickets after the refusals: %s", got)
		}

		for _, id := range []string{"1", "3"} {
			if rec := g.do("operator", "GET", "/api/tickets/"+id, ""); rec.Code != 200 || !contains(rec.Body.String(), "internal "+id, "file"+id+".txt") {
				t.Errorf("ticket %s as the operator: %d %s", id, rec.Code, rec.Body.String())
			}
		}
		g.want(g.do("operator", "PATCH", "/api/tickets/1", `{"status":"in_progress","device_id":""}`), 200, `{"success":true}`)
		g.want(g.do("operator", "POST", "/api/tickets", `{"title":"Mine","device_id":"A"}`), 201, "")

		for _, path := range []string{"/api/tickets/3", "/api/tickets/3/comments"} {
			rec := g.do("guest_issuer", "GET", path, "")
			if rec.Code != 200 || !contains(rec.Body.String(), "public 3") || contains(rec.Body.String(), "internal 3") {
				t.Errorf("%s as guest_issuer: %d %s", path, rec.Code, rec.Body.String())
			}
		}
	})
}

// rows is the first column of every row of a query, joined by commas.
func rows(t *testing.T, db *store.DB, query string) string {
	t.Helper()
	result, err := db.Query(context.Background(), query)
	if err != nil {
		t.Fatal(err)
	}
	defer result.Close()
	var out []string
	for result.Next() {
		var s string
		if err := result.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return strings.Join(out, ",")
}

// contains reports whether s holds every part.
func contains(s string, parts ...string) bool {
	for _, p := range parts {
		if !strings.Contains(s, p) {
			return false
		}
	}
	return true
}

// The bell shows an account the newest tickets and replies it may read,
// also below many newer ones of others.
func TestTheBellLooksPastTicketsOfOthers(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		g := newGroup(t, db)
		withUsers(t, db)
		ctx := context.Background()
		exec := func(q string, args ...any) {
			t.Helper()
			if _, err := db.Exec(ctx, q, args...); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
		exec(`INSERT INTO settings (key, value) VALUES ('device_scope_default', 'restricted')`)
		exec(`INSERT INTO user_peer_grants (user_id, peer_id) VALUES (5, 'A'), (6, 'A')`)
		for id := 1; id <= maxNotices+2; id++ {
			device, assignee, day := "C", any(nil), "2026-12-02"
			if id == 1 {
				device, assignee, day = "A", "e2e_viewer", "2026-12-01"
			}
			exec(`INSERT INTO tickets (id, title, device_id, created_by, assigned_to, source, status, priority, created_at)
				VALUES (?, 'T', ?, 'device', ?, 'device', 'open', 'medium', ?)`, id, device, assignee, day+" 10:00:00")
			exec(`INSERT INTO ticket_comments (id, ticket_id, author, body, from_kind, created_at) VALUES (?, ?, 'x', 'b', 'device', ?)`, id, id, day+" 11:00:00")
		}
		g.router.Get("/bell/now", func(w http.ResponseWriter, r *http.Request) {
			list, err := Notices(r, g.h.d)
			if err != nil {
				t.Error(err)
			}
			var ids []string
			for _, n := range list {
				ids = append(ids, n.ID)
			}
			_, _ = w.Write([]byte(strings.Join(ids, " ")))
		})
		g.want(g.do("viewer", "GET", "/api/tickets/bell/now", ""), 200, "ticket:1 ticket_reply:1")
		g.want(g.do("operator", "GET", "/api/tickets/bell/now", ""), 200, "ticket:1 ticket_reply:1")
		if got := strings.Fields(g.do("admin", "GET", "/api/tickets/bell/now", "").Body.String()); len(got) != 2*maxNotices {
			t.Errorf("an admin gets %d notices, want %d", len(got), 2*maxNotices)
		}
	})
}
