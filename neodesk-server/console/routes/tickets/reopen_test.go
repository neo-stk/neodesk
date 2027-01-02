package tickets

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// withUsers adds the test accounts to users, so their audit entries
// are written.
func withUsers(t *testing.T, db *store.DB) {
	t.Helper()
	for _, user := range testUsers {
		if _, err := db.Exec(context.Background(), `INSERT INTO users (id, username, password_hash, role) VALUES (?, ?, 'x', ?)`, user.ID, user.Username, user.Role); err != nil {
			t.Fatal(err)
		}
	}
}

// withEvents gives the group the integrations' event queue, so a test can
// read what the routes emitted (events).
func withEvents(t *testing.T, g *group) {
	t.Helper()
	if err := integrations.Ensure(context.Background(), g.db); err != nil {
		t.Fatal(err)
	}
	// Each event a millisecond after the one before, so the queue keeps
	// their order
	clock := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	g.h.d.Integrations = integrations.New(integrations.Options{DB: g.db, Now: func() time.Time {
		clock = clock.Add(time.Millisecond)
		return clock
	}})
}

// queued is an event in the queue: its type and data.
type queued struct {
	Type string         `json:"type"`
	Data map[string]any `json:"data"`
}

// events takes the events queued so far, oldest first, and empties the
// queue.
func events(t *testing.T, db *store.DB) []queued {
	t.Helper()
	ctx := context.Background()
	result, err := db.Query(ctx, "SELECT body FROM integration_events ORDER BY created_ms")
	if err != nil {
		t.Fatal(err)
	}
	var out []queued
	for result.Next() {
		var body string
		if err := result.Scan(&body); err != nil {
			t.Fatal(err)
		}
		var ev queued
		if err := json.Unmarshal([]byte(body), &ev); err != nil {
			t.Fatal(err)
		}
		out = append(out, ev)
	}
	result.Close()
	if _, err := db.Exec(ctx, "DELETE FROM integration_events"); err != nil {
		t.Fatal(err)
	}
	return out
}

// times is a ticket's status, whether it has a time it was resolved and
// closed, and whether its time of change is the one the test set.
func times(t *testing.T, db *store.DB, id string) string {
	t.Helper()
	return rows(t, db, "SELECT status || ':' || CASE WHEN resolved_at IS NULL THEN '-' ELSE 'resolved' END || ':' ||"+
		" CASE WHEN closed_at IS NULL THEN '-' ELSE 'closed' END || ':' ||"+
		" CASE WHEN updated_at < '2002-01-01' THEN 'old' ELSE 'moved' END FROM tickets WHERE id = "+id)
}

// age sets a ticket's time of change back, so a test sees it move.
func age(t *testing.T, db *store.DB, id string) {
	t.Helper()
	if _, err := db.Exec(context.Background(), "UPDATE tickets SET updated_at = '2001-06-01 00:00:00' WHERE id = "+id); err != nil {
		t.Fatal(err)
	}
}

// POST /api/tickets/{id}/reopen opens a resolved or closed ticket again:
// status open, no time it was resolved or closed, a new time of change,
// the audit entry ticket_reopened and the event ticket.changed with
// reopened. A ticket that is open or in progress answers 409, one that is
// not there 404, and it needs device.edit.
func TestReopenOpensAResolvedOrClosedTicket(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		g := newGroup(t, db)
		withUsers(t, db)
		withEvents(t, g)
		g.want(g.do("operator", "POST", "/api/tickets", `{"title":"Printer"}`), 201, "")
		g.want(g.do("operator", "PATCH", "/api/tickets/1", `{"status":"resolved"}`), 200, "")
		g.want(g.do("operator", "PATCH", "/api/tickets/1", `{"status":"closed"}`), 200, "")
		if got := times(t, db, "1"); got != "closed:resolved:closed:moved" {
			t.Fatalf("the closed ticket: %s", got)
		}
		age(t, db, "1")
		events(t, db)

		g.want(g.do("", "POST", "/api/tickets/1/reopen", ""), 401, `{"error":"Authentication required"}`)
		g.want(g.do("viewer", "POST", "/api/tickets/1/reopen", ""), 403, `{"success":false,"error":"Permission denied: device.edit"}`)
		g.want(g.do("operator", "POST", "/api/tickets/1/reopen", ""), 200, `{"success":true}`)
		if got := times(t, db, "1"); got != "open:-:-:moved" {
			t.Errorf("the reopened ticket: %s", got)
		}
		if got := rows(t, db, "SELECT action || ' ' || details FROM audit_log WHERE action = 'ticket_reopened'"); got != "ticket_reopened Ticket #1 reopened (was closed)" {
			t.Errorf("audit: %q", got)
		}
		evs := events(t, db)
		if len(evs) != 1 || evs[0].Type != "ticket.changed" || evs[0].Data["reopened"] != true || evs[0].Data["previous_status"] != "closed" ||
			evs[0].Data["status"] != "open" || len(evs[0].Data["changed"].([]any)) != 1 || evs[0].Data["changed"].([]any)[0] != "status" {
			t.Errorf("events: %+v", evs)
		}

		conflict := `{"error":"Ticket is not resolved or closed"}`
		g.want(g.do("operator", "POST", "/api/tickets/1/reopen", ""), 409, conflict)
		g.want(g.do("operator", "PATCH", "/api/tickets/1", `{"status":"in_progress"}`), 200, "")
		g.want(g.do("operator", "POST", "/api/tickets/1/reopen", ""), 409, conflict)
		g.want(g.do("operator", "POST", "/api/tickets/2/reopen", ""), 404, `{"error":"Ticket not found"}`)
		g.want(g.do("operator", "POST", "/api/tickets/99999999999/reopen", ""), 404, `{"error":"Ticket not found"}`)
		if got := rows(t, db, "SELECT COUNT(*) FROM audit_log WHERE action = 'ticket_reopened'"); got != "1" {
			t.Errorf("reopened entries after the refusals: %s", got)
		}
		for _, ev := range events(t, db) {
			if ev.Data["reopened"] != nil {
				t.Errorf("a refused reopen emitted %+v", ev)
			}
		}

		// A resolved ticket opens as well
		g.want(g.do("operator", "PATCH", "/api/tickets/1", `{"status":"resolved"}`), 200, "")
		g.want(g.do("operator", "POST", "/api/tickets/1/reopen", ""), 200, `{"success":true}`)
		if got := times(t, db, "1"); got != "open:-:-:moved" {
			t.Errorf("the reopened resolved ticket: %s", got)
		}
		if got := rows(t, db, "SELECT details FROM audit_log WHERE action = 'ticket_reopened' ORDER BY id DESC LIMIT 1"); got != "Ticket #1 reopened (was resolved)" {
			t.Errorf("audit: %q", got)
		}
	})
}

// PATCH with a status of open or in progress on a resolved or closed
// ticket is a reopening too: the times go, the audit entry is
// ticket_reopened (other columns keep their ticket_updated) and the event
// says reopened. A change between open and in progress is no reopening.
func TestAnUpdateToOpenIsAReopening(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		g := newGroup(t, db)
		withUsers(t, db)
		withEvents(t, g)
		g.want(g.do("admin", "POST", "/api/tickets", `{"title":"Printer"}`), 201, "")
		g.want(g.do("admin", "PATCH", "/api/tickets/1", `{"status":"resolved"}`), 200, "")
		age(t, db, "1")
		events(t, db)
		g.want(g.do("admin", "PATCH", "/api/tickets/1", `{"status":"in_progress"}`), 200, `{"success":true}`)
		if got := times(t, db, "1"); got != "in_progress:-:-:moved" {
			t.Errorf("the ticket after in_progress: %s", got)
		}
		evs := events(t, db)
		if len(evs) != 1 || evs[0].Type != "ticket.changed" || evs[0].Data["reopened"] != true || evs[0].Data["previous_status"] != "resolved" {
			t.Errorf("events: %+v", evs)
		}

		g.want(g.do("admin", "PATCH", "/api/tickets/1", `{"status":"open"}`), 200, "")
		g.want(g.do("admin", "PATCH", "/api/tickets/1", `{"status":"closed"}`), 200, "")
		g.want(g.do("admin", "PATCH", "/api/tickets/1", `{"status":"open","priority":"high"}`), 200, "")
		if got := times(t, db, "1"); got != "open:-:-:moved" {
			t.Errorf("the ticket after open with a priority: %s", got)
		}
		if got := rows(t, db, "SELECT action || ' ' || details FROM audit_log ORDER BY id"); got != "ticket_created Ticket #1: Printer,"+
			"ticket_updated Ticket #1 updated: status,"+
			"ticket_reopened Ticket #1 reopened (was resolved),"+
			"ticket_updated Ticket #1 updated: status,"+
			"ticket_updated Ticket #1 updated: status,"+
			"ticket_reopened Ticket #1 reopened (was closed),"+
			"ticket_updated Ticket #1 updated: priority" {
			t.Errorf("audit: %s", got)
		}
		evs = events(t, db)
		if len(evs) != 3 || evs[0].Data["reopened"] != nil || evs[1].Type != "ticket.closed" || evs[2].Data["reopened"] != true {
			t.Errorf("events: %+v", evs)
		}
	})
}

// A computer hears that staff opened its ticket again, as for any other
// change of status: the ticket is unread for it and its sockets get
// ticket.updated with status open.
func TestTheComputerHearsOfAReopening(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		g := newDeviceGroup(t, db)
		id := g.openTicket()
		g.want(g.do("admin", "PATCH", "/api/tickets/"+id, `{"status":"resolved"}`), 200, "")
		g.want(g.device(tokenA, "POST", "/api/tickets/nd/"+id+"/read", ""), 204, "")
		g.sent()
		g.want(g.do("admin", "POST", "/api/tickets/"+id+"/reopen", ""), 200, `{"success":true}`)
		frames := g.sent()
		if len(frames) != 1 || frames[0].device != deviceA || frames[0].typ != "ticket.updated" || frames[0].fields["status"] != "open" || frames[0].fields["unread"] != true {
			t.Errorf("frames: %+v", frames)
		}
		if got := rows(t, db, "SELECT CASE WHEN device_read_at IS NULL THEN 'unread' ELSE 'read' END FROM tickets WHERE id = "+id); got != "unread" {
			t.Errorf("the ticket for the computer: %s", got)
		}
	})
}

// A reopened ticket whose due date has passed gets a new one from the
// time it was reopened, as a new ticket of its priority would; else it
// would be overdue the moment it's open again (#635). A due date still
// ahead stays, and a ticket without one keeps none.
func TestAReopenedTicketIsDueAgainFromNow(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		g := newGroup(t, db)
		withUsers(t, db)
		g.want(g.do("operator", "POST", "/api/tickets", `{"title":"Printer","priority":"high"}`), 201, "")
		g.want(g.do("operator", "POST", "/api/tickets", `{"title":"Scanner"}`), 201, "")
		g.want(g.do("operator", "POST", "/api/tickets", `{"title":"Plotter"}`), 201, "")
		if _, err := db.Exec(context.Background(), "UPDATE tickets SET sla_due_at = ? WHERE id = 3", "2031-05-06T07:08:09.000Z"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(context.Background(), "UPDATE tickets SET sla_due_at = ? WHERE id = 1", "2026-01-01T00:00:00.000Z"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(context.Background(), "UPDATE tickets SET sla_due_at = NULL WHERE id = 2"); err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{"1", "2", "3"} {
			g.want(g.do("operator", "PATCH", "/api/tickets/"+id, `{"status":"resolved"}`), 200, "")
			g.want(g.do("operator", "POST", "/api/tickets/"+id+"/reopen", ""), 200, `{"success":true}`)
		}
		stored := rows(t, db, "SELECT sla_due_at FROM tickets WHERE id = 1")
		due, err := time.Parse(time.RFC3339Nano, stored)
		if err != nil || !due.After(time.Now()) || due.After(time.Now().Add(9*time.Hour)) {
			t.Errorf("due date of the reopened high priority ticket: %q, want within the next hours", stored)
		}
		if got := rows(t, db, "SELECT COUNT(*) FROM tickets WHERE id = 2 AND sla_due_at IS NULL"); got != "1" {
			t.Errorf("the ticket without a due date has one now")
		}
		// PostgreSQL gives the time in the process's zone: compare instants
		ahead := rows(t, db, "SELECT sla_due_at FROM tickets WHERE id = 3")
		if got, err := time.Parse(time.RFC3339Nano, ahead); err != nil || !got.Equal(time.Date(2031, 5, 6, 7, 8, 9, 0, time.UTC)) {
			t.Errorf("a due date still ahead changed to %q", ahead)
		}
	})
}
