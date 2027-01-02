package tickets

import (
	"encoding/json"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// commentsOf is the comments a role gets for a ticket: id, body and
// edited_at ("" while it was never edited).
func commentsOf(t *testing.T, g *group, role, id string) []map[string]any {
	t.Helper()
	rec := g.do(role, "GET", "/api/tickets/"+id, "")
	var detail struct {
		Comments []map[string]any `json:"comments"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("%d %s: %v", rec.Code, rec.Body.String(), err)
	}
	return detail.Comments
}

// Only the author edits and deletes a comment: the staff member whose
// user name the comment carries. Another staff member gets 403, an admin
// too; a comment of another ticket or none 404, as does a ticket the
// account may not read. An edit takes the rules of a new comment, keeps
// the internal flag, sets edited_at (the last member of a comment) and
// keeps no copy of the old text; a delete removes the row. Each writes an
// audit entry without the text.
func TestOnlyTheAuthorEditsAndDeletesAComment(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		g := newGroup(t, db)
		withUsers(t, db)
		withEvents(t, g)
		g.want(g.do("admin", "POST", "/api/tickets", `{"title":"Printer"}`), 201, "")
		g.want(g.do("admin", "POST", "/api/tickets", `{"title":"Scanner"}`), 201, "")
		g.want(g.do("operator", "POST", "/api/tickets/1/comments", `{"body":"The password is hunter2"}`), 201, `{"success":true,"comment":{"id":1}}`)
		g.want(g.do("operator", "POST", "/api/tickets/1/comments", `{"body":"Note to self","is_internal":true}`), 201, `{"success":true,"comment":{"id":2}}`)
		g.want(g.do("admin", "POST", "/api/tickets/1/comments", `{"body":"By admin"}`), 201, `{"success":true,"comment":{"id":3}}`)
		g.want(g.do("operator", "POST", "/api/tickets/2/comments", `{"body":"On the scanner"}`), 201, `{"success":true,"comment":{"id":4}}`)
		events(t, db)

		// A comment that was never edited has edited_at null, last
		if rec := g.do("admin", "GET", "/api/tickets/1/comments", ""); !contains(rec.Body.String(), `"body":"The password is hunter2","is_internal":`, `"from":"staff","edited_at":null}`) {
			t.Errorf("comments before the edit: %s", rec.Body.String())
		}

		onlyAuthor := `{"error":"Only the author can change a comment"}`
		notFound := `{"error":"Comment not found"}`
		g.want(g.do("", "PATCH", "/api/tickets/1/comments/1", `{"body":"x"}`), 401, `{"error":"Authentication required"}`)
		g.want(g.do("viewer", "PATCH", "/api/tickets/1/comments/1", `{"body":"x"}`), 403, `{"success":false,"error":"Permission denied: device.edit"}`)
		g.want(g.do("admin", "PATCH", "/api/tickets/1/comments/1", `{"body":"x"}`), 403, onlyAuthor)
		g.want(g.do("admin", "DELETE", "/api/tickets/1/comments/1", ""), 403, onlyAuthor)
		g.want(g.do("operator", "PATCH", "/api/tickets/1/comments/3", `{"body":"x"}`), 403, onlyAuthor)
		g.want(g.do("operator", "PATCH", "/api/tickets/2/comments/1", `{"body":"x"}`), 404, notFound)
		g.want(g.do("operator", "DELETE", "/api/tickets/2/comments/1", ""), 404, notFound)
		g.want(g.do("operator", "PATCH", "/api/tickets/1/comments/99", `{"body":"x"}`), 404, notFound)
		g.want(g.do("operator", "PATCH", "/api/tickets/1/comments/99999999999", `{"body":"x"}`), 404, notFound)
		g.want(g.do("operator", "PATCH", "/api/tickets/9/comments/1", `{"body":"x"}`), 404, `{"error":"Ticket not found"}`)
		for _, body := range []string{`{}`, `{"body":"  "}`, `{"body":5}`, `{"body":null}`} {
			g.want(g.do("operator", "PATCH", "/api/tickets/1/comments/1", body), 400, `{"error":"Comment body is required"}`)
		}
		if got := rows(t, db, "SELECT body || ':' || CASE WHEN edited_at IS NULL THEN '-' ELSE 'edited' END FROM ticket_comments ORDER BY id"); got != "The password is hunter2:-,Note to self:-,By admin:-,On the scanner:-" {
			t.Errorf("the comments after the refusals: %s", got)
		}
		if evs := events(t, db); len(evs) != 0 {
			t.Errorf("the refusals emitted %+v", evs)
		}

		age(t, db, "1")
		g.want(g.do("operator", "PATCH", "/api/tickets/1/comments/1", `{"body":"  The password is in the vault  ","is_internal":true}`), 200, `{"success":true}`)
		if got := rows(t, db, "SELECT body || ':' || CASE WHEN is_internal THEN 'internal' ELSE 'public' END || ':' || CASE WHEN edited_at IS NULL THEN '-' ELSE 'edited' END FROM ticket_comments WHERE id = 1"); got != "The password is in the vault:public:edited" {
			t.Errorf("the edited comment: %s", got)
		}
		if got := times(t, db, "1"); got != "open:-:-:moved" {
			t.Errorf("the ticket after the edit: %s", got)
		}
		comments := commentsOf(t, g, "admin", "1")
		if len(comments) != 3 || comments[0]["body"] != "The password is in the vault" || comments[0]["edited_at"] == nil || comments[1]["edited_at"] != nil {
			t.Errorf("the comments after the edit: %+v", comments)
		}
		evs := events(t, db)
		if len(evs) != 1 || evs[0].Type != "ticket.changed" || len(evs[0].Data["changed"].([]any)) != 1 || evs[0].Data["changed"].([]any)[0] != "comments" {
			t.Fatalf("the edit's events: %+v", evs)
		}
		if c := evs[0].Data["comment"].(map[string]any); c["id"] != "1" || c["action"] != "edited" || c["internal"] != false || c["body"] != "The password is in the vault" {
			t.Errorf("the edit's comment: %+v", c)
		}

		g.want(g.do("operator", "PATCH", "/api/tickets/1/comments/2", `{"body":"Still to self","is_internal":false}`), 200, `{"success":true}`)
		if got := rows(t, db, "SELECT CASE WHEN is_internal THEN 'internal' ELSE 'public' END FROM ticket_comments WHERE id = 2"); got != "internal" {
			t.Errorf("an edit made the internal note %s", got)
		}
		events(t, db)

		age(t, db, "1")
		g.want(g.do("operator", "DELETE", "/api/tickets/1/comments/2", ""), 200, `{"success":true}`)
		g.want(g.do("operator", "DELETE", "/api/tickets/1/comments/2", ""), 404, notFound)
		if got := rows(t, db, "SELECT id FROM ticket_comments ORDER BY id"); got != "1,3,4" {
			t.Errorf("the comments after the delete: %s", got)
		}
		if got := times(t, db, "1"); got != "open:-:-:moved" {
			t.Errorf("the ticket after the delete: %s", got)
		}
		evs = events(t, db)
		if len(evs) != 1 || evs[0].Type != "ticket.changed" {
			t.Fatalf("the delete's events: %+v", evs)
		}
		if c := evs[0].Data["comment"].(map[string]any); c["id"] != "2" || c["action"] != "deleted" || c["internal"] != true || c["body"] != nil || len(c) != 3 {
			t.Errorf("the delete's comment: %+v", c)
		}

		// The audit log says who changed which comment of which ticket,
		// never the text
		if got := rows(t, db, "SELECT action || ' ' || details FROM audit_log WHERE action LIKE 'ticket_comment_%' ORDER BY id"); got != "ticket_comment_edited Ticket #1: comment #1,ticket_comment_edited Ticket #1: comment #2,ticket_comment_deleted Ticket #1: comment #2" {
			t.Errorf("audit: %s", got)
		}
		// Nothing keeps the old text
		if got := rows(t, db, "SELECT COUNT(*) FROM audit_log WHERE details LIKE '%hunter2%' OR details LIKE '%Note to self%'"); got != "0" {
			t.Errorf("the old text is in the audit log %s times", got)
		}
	})
}

// A comment the person at the computer wrote is theirs: staff can't edit
// or delete it. Staff editing or deleting a public comment of their own on
// a computer's ticket marks it unread for the computer, as a new public
// comment does; an internal one doesn't. The computer's comments carry
// edited_at too.
func TestCommentsOnAComputersTicket(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		g := newDeviceGroup(t, db)
		id := g.openTicket()
		g.want(g.device(tokenA, "POST", "/api/tickets/nd/"+id+"/comments", `{"body":"It jams again"}`), 201, "")
		g.want(g.do("admin", "POST", "/api/tickets/"+id+"/comments", `{"body":"On my way"}`), 201, "")
		g.want(g.do("admin", "POST", "/api/tickets/"+id+"/comments", `{"body":"Bring toner","is_internal":true}`), 201, "")
		ids := rows(t, db, "SELECT id FROM ticket_comments WHERE ticket_id = "+id+" ORDER BY id")
		if ids != "1,2,3" {
			t.Fatalf("comment ids: %s", ids)
		}
		onlyAuthor := `{"error":"Only the author can change a comment"}`
		g.want(g.do("admin", "PATCH", "/api/tickets/"+id+"/comments/1", `{"body":"x"}`), 403, onlyAuthor)
		g.want(g.do("admin", "DELETE", "/api/tickets/"+id+"/comments/1", ""), 403, onlyAuthor)

		read := func() string {
			return rows(t, db, "SELECT CASE WHEN device_read_at IS NULL THEN 'unread' ELSE 'read' END FROM tickets WHERE id = "+id)
		}
		markRead := func() {
			t.Helper()
			g.want(g.device(tokenA, "POST", "/api/tickets/nd/"+id+"/read", ""), 204, "")
			g.sent()
		}
		markRead()
		g.want(g.do("admin", "PATCH", "/api/tickets/"+id+"/comments/3", `{"body":"Bring two toners"}`), 200, "")
		if got, frames := read(), g.sent(); got != "read" || len(frames) != 0 {
			t.Errorf("an internal edit: %s, frames %+v", got, frames)
		}
		g.want(g.do("admin", "PATCH", "/api/tickets/"+id+"/comments/2", `{"body":"On my way, 10 minutes"}`), 200, "")
		if got, frames := read(), g.sent(); got != "unread" || len(frames) != 1 || frames[0].typ != "ticket.updated" || frames[0].fields["unread"] != true {
			t.Errorf("a public edit: %s, frames %+v", got, frames)
		}
		rec := g.device(tokenA, "GET", "/api/tickets/nd/"+id, "")
		if !contains(rec.Body.String(), `"body":"It jams again","created_at":`, `"body":"On my way, 10 minutes","created_at":`, `"edited_at":null}`) || contains(rec.Body.String(), "toner") {
			t.Errorf("the computer's view: %s", rec.Body.String())
		}
		var detail struct {
			Comments []map[string]any `json:"comments"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &detail)
		if len(detail.Comments) != 2 || detail.Comments[0]["edited_at"] != nil || detail.Comments[1]["edited_at"] == nil {
			t.Errorf("edited_at for the computer: %+v", detail.Comments)
		}
		markRead()
		g.want(g.do("admin", "DELETE", "/api/tickets/"+id+"/comments/2", ""), 200, "")
		if got, frames := read(), g.sent(); got != "unread" || len(frames) != 1 {
			t.Errorf("a public delete: %s, frames %+v", got, frames)
		}
	})
}
