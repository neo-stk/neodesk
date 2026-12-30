package ticketsync_test

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ticketsync"
)

func bodies(tk localTicket) string {
	out := ""
	for _, c := range tk.Comments {
		out += c.Body + "|"
	}
	return out
}

// Polling alone finds new tickets behind the 100 oldest ones, also more than
// one page of them, and doesn't ask for every linked ticket each time.
func TestPollingFindsNewTicketsInABigZammad(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSyncWorld(t, db, `,"settings":{"import_new":true}`)
		s.exec(`UPDATE ticketsync_connections SET settings = REPLACE(settings, 'import_since_ms', 'x')`)
		s.exec(`UPDATE ticketsync_connections SET created_ms = created_ms + 460000`)
		for i := range 210 {
			s.z.open(fmt.Sprintf("Old %d", i), "Text", false)
		}
		s.poll()
		first := s.num(`SELECT COUNT(*) FROM tickets`)
		var ids []int
		for i := range 120 {
			ids = append(ids, s.z.open(fmt.Sprintf("New %d", i), "Text", false))
		}
		s.poll()
		if got := s.num(`SELECT COUNT(*) FROM tickets`) - first; got != 120 {
			t.Errorf("%d of 120 new tickets", got)
		}
		s.z.reply(ids[3], "One answer", false)
		before := s.z.count("")
		s.poll()
		if n := s.z.count("") - before; n > 8 {
			t.Errorf("a poll with one change made %d requests", n)
		}
		if got := bodies(s.ticket(s.local(ids[3]))); got != "One answer|" {
			t.Errorf("comments %q", got)
		}
	})
}

// A reply that came before a change from NeoDesk is still taken over.
func TestAChangeFromHereHidesNoReply(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSyncWorld(t, db, "")
		id := s.newTicket("Printer")
		s.deliver()
		s.poll()
		s.z.reply(s.remote(id), "It works again", false)
		s.patch(id, `{"priority":"high"}`)
		s.deliver()
		s.poll()
		if got := bodies(s.ticket(id)); got != "It works again|" {
			t.Errorf("comments %q", got)
		}
	})
}

// A comment or a file that fails is tried again, whether a poll or a webhook
// brought it, and nothing that went in comes twice.
func TestWhatFailedIsTriedAgain(t *testing.T) {
	for _, by := range []string{"poll", "webhook"} {
		storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
			s := newSyncWorld(t, db, "")
			id := s.newTicket("Printer")
			s.deliver()
			s.poll()
			art := s.z.reply(s.remote(id), "See the picture", false, zFile{name: "a.txt", data: []byte("abc")})
			s.z.setFault(func(w http.ResponseWriter, r *http.Request) bool {
				if strings.Contains(r.URL.Path, "ticket_attachment") {
					w.WriteHeader(http.StatusBadGateway)
					return true
				}
				return false
			})
			if by == "poll" {
				s.poll()
			} else {
				s.webhook(s.remote(id), art)
			}
			s.z.setFault(nil)
			s.poll()
			s.poll()
			got := s.ticket(id)
			if bodies(got) != "See the picture|" || len(got.Attachments) != 1 {
				t.Errorf("%s: comments %q, files %+v", by, bodies(got), got.Attachments)
			}
			if n := s.num(`SELECT COUNT(*) FROM ticketsync_pending`); n != 0 {
				t.Errorf("%s: %d still waiting", by, n)
			}
		})
	}
}

// While Zammad is down the polls fail; the first one that works finds what was
// opened meanwhile. Failed polls show their error and never switch the
// connection off.
func TestADownZammadLosesNoTickets(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSyncWorld(t, db, `,"settings":{"import_new":true}`)
		s.poll()
		s.z.setFault(func(w http.ResponseWriter, r *http.Request) bool { w.WriteHeader(http.StatusBadGateway); return true })
		s.z.open("While down", "Text", false)
		s.exec(`UPDATE ticketsync_connections SET failures = 19, failing_since_ms = 1`)
		cursor := func() (at string) {
			if err := db.QueryRow(t.Context(), `SELECT poll_cursor FROM ticketsync_connections`).Scan(&at); err != nil {
				t.Fatal(err)
			}
			return at
		}
		s.exec(`UPDATE ticketsync_connections SET poll_cursor = '2026-01-02T03:04:05Z'`)
		for range 3 {
			if _, err := s.w.Server.Deps().TicketSync.PollNow(t.Context(), s.conn.ID); err == nil {
				t.Fatal("the poll worked")
			}
		}
		if at := cursor(); at != "2026-01-02T03:04:05Z" {
			t.Errorf("a failed poll moved the cursor to %s", at)
		}
		if c, err := s.w.Server.Deps().TicketSync.Get(t.Context(), s.conn.ID); err != nil || !c.Enabled || c.Failures != 19 || !strings.Contains(c.LastError, "502") {
			t.Errorf("after failed polls: %+v %v", c, err)
		}
		// An hour later
		s.exec(`UPDATE ticketsync_connections SET last_poll_ms = last_poll_ms + 3600000`)
		s.z.setFault(nil)
		if res := s.poll(); res.Imported != 1 {
			t.Errorf("%+v", res)
		}
		if c, _ := s.w.Server.Deps().TicketSync.Get(t.Context(), s.conn.ID); c.LastError != "" {
			t.Errorf("last error %q after it worked", c.LastError)
		}
	})
}

// A ticket waiting to be read again keeps its tries while Zammad, a proxy in
// front of it or the token answers for all of them. One that fails alone is
// given up after a while, and the others still come in.
func TestAnOutageCostsNoTicketItsTries(t *testing.T) {
	for _, status := range []int{http.StatusBadGateway, http.StatusTooManyRequests, http.StatusUnauthorized, http.StatusForbidden} {
		storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
			s := newSyncWorld(t, db, "")
			id := s.newTicket("Printer")
			s.deliver()
			s.poll()
			remote := s.remote(id)
			art := s.z.reply(remote, "See the picture", false, zFile{name: "a.txt", data: []byte("abc")})
			files := func(status int) func(w http.ResponseWriter, r *http.Request) bool {
				return func(w http.ResponseWriter, r *http.Request) bool {
					if strings.Contains(r.URL.Path, "ticket_attachment") {
						w.WriteHeader(status)
						return true
					}
					return false
				}
			}
			s.z.setFault(files(status))
			s.webhook(remote, art)
			// Failing for days, and long behind what a poll searches
			s.exec(`UPDATE ticketsync_pending SET created_ms = created_ms - 864000000`)
			s.exec(`UPDATE ticketsync_connections SET poll_cursor = ?`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
			s.z.setFault(func(w http.ResponseWriter, r *http.Request) bool { w.WriteHeader(status); return true })
			for range 25 {
				if _, err := s.w.Server.Deps().TicketSync.PollNow(t.Context(), s.conn.ID); err == nil {
					t.Fatalf("%d: the poll worked", status)
				}
			}
			s.z.setFault(nil)
			s.poll()
			if got := s.ticket(id); len(got.Attachments) != 1 {
				t.Errorf("%d: files %+v", status, got.Attachments)
			}

			// Only this ticket is refused
			s.webhook(remote, s.z.reply(remote, "Another", false, zFile{name: "b.txt", data: []byte("abc")}))
			s.exec(`INSERT INTO ticketsync_pending (connection_id, kind, ref, created_ms) VALUES (?, 'fetch', '99', ?)`, s.conn.ID, 1)
			s.z.setFault(func(w http.ResponseWriter, r *http.Request) bool {
				if strings.HasSuffix(r.URL.Path, "/tickets/99") {
					w.WriteHeader(status)
					return true
				}
				return false
			})
			for range 21 {
				s.poll()
			}
			if n := s.num(`SELECT COUNT(*) FROM ticketsync_pending`); n != 0 {
				t.Errorf("%d: %d still waiting", status, n)
			}
		})
	}
}

// A ticket that fails for itself is tried less and less often, and the log names
// it once a day.
func TestAFailingTicketIsTriedLessOften(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSyncWorld(t, db, "")
		id := s.newTicket("Printer")
		s.deliver()
		s.poll()
		remote := s.remote(id)
		s.z.setFault(func(w http.ResponseWriter, r *http.Request) bool {
			if strings.HasSuffix(r.URL.Path, "/by_ticket/"+strconv.Itoa(remote)) {
				w.WriteHeader(http.StatusForbidden)
				return true
			}
			return false
		})
		s.z.reply(remote, "Not for the token", false)
		before := s.z.count("GET /api/v1/ticket_articles/by_ticket/")
		for range 30 {
			s.poll()
		}
		if n := s.z.count("GET /api/v1/ticket_articles/by_ticket/") - before; n < 2 || n > 4 {
			t.Errorf("read %d times in 30 polls", n)
		}
		if n := s.num(`SELECT COUNT(*) FROM ticketsync_log WHERE action = 'sync_in'`); n != 1 {
			t.Errorf("%d rows in the log", n)
		}
		// Hours later the next try is due, and it works
		s.exec(`UPDATE ticketsync_pending SET created_ms = created_ms - 86400000`)
		s.z.setFault(nil)
		s.poll()
		if got := bodies(s.ticket(id)); got != "Not for the token|" {
			t.Errorf("comments %q", got)
		}
	})
}

// Whoever put right what a ticket failed for doesn't wait for its next try:
// "Sync now", a changed connection and a webhook for the ticket read it at once.
func TestAWaitingTicketIsReadWhenAskedFor(t *testing.T) {
	for _, by := range []string{"nothing", "sync now", "a new token", "a webhook"} {
		storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
			s := newSyncWorld(t, db, "")
			id := s.newTicket("Printer")
			s.deliver()
			s.poll()
			remote := s.remote(id)
			s.z.setFault(func(w http.ResponseWriter, r *http.Request) bool {
				if strings.HasSuffix(r.URL.Path, "/by_ticket/"+strconv.Itoa(remote)) {
					w.WriteHeader(http.StatusForbidden)
					return true
				}
				return false
			})
			s.z.reply(remote, "Waiting", false)
			s.poll()
			s.exec(`UPDATE ticketsync_pending SET tries = 12`)
			s.z.setFault(nil)
			sync, path := s.w.Server.Deps().TicketSync, "/api/integrations/ticket-sync/connections/"+s.conn.ID
			switch by {
			case "sync now":
				if res := s.a.Do("POST", path+"/run", "{}"); res.Status != http.StatusOK {
					t.Fatalf("run: %d %s", res.Status, res.Body)
				}
			case "a new token":
				if _, _, err := sync.Update(t.Context(), s.conn.ID, ticketsync.Input{Secrets: &map[string]string{"api_token": "another"}}); err != nil {
					t.Fatal(err)
				}
				s.poll()
			case "a webhook":
				s.webhook(remote, nil)
			default:
				s.poll()
			}
			want := "Waiting|"
			if by == "nothing" {
				want = ""
			}
			if got := bodies(s.ticket(id)); got != want {
				t.Errorf("after %s: comments %q", by, got)
			}
		})
	}
}

// Somebody without an account in Zammad stays assigned here, and so does a
// ticket whose owner the token may not read.
func TestNobodyIsUnassignedByMistake(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSyncWorld(t, db, "")
		s.exec(`UPDATE users SET email = 'nobody@example.com' WHERE username = 'e2e_admin'`)
		id := s.newTicket("Printer")
		s.deliver()
		s.patch(id, `{"assigned_to":"e2e_admin"}`)
		s.deliver()
		s.webhook(s.remote(id), s.z.reply(s.remote(id), "Hello", false))
		s.poll()
		if got := s.ticket(id).AssignedTo; got != "e2e_admin" {
			t.Errorf("no agent there: assigned to %q", got)
		}

		s.exec(`UPDATE users SET email = 'anna@example.com' WHERE username = 'e2e_admin'`)
		s.z.mu.Lock()
		s.z.users[4] = "anna"
		s.z.mu.Unlock()
		s.z.change(s.remote(id), func(tk *zTicket) { tk.owner = 4 })
		s.z.setFault(func(w http.ResponseWriter, r *http.Request) bool {
			if strings.HasPrefix(r.URL.Path, "/api/v1/users/") {
				w.WriteHeader(http.StatusForbidden)
				return true
			}
			return false
		})
		s.poll()
		if got := s.ticket(id).AssignedTo; got != "e2e_admin" {
			t.Errorf("an owner nobody can read: assigned to %q", got)
		}
		s.z.change(s.remote(id), func(tk *zTicket) { tk.owner = 1 })
		s.poll()
		if got := s.ticket(id).AssignedTo; got != "" {
			t.Errorf("unassigned in Zammad: assigned to %q", got)
		}
	})
}

// A ticket deleted in NeoDesk doesn't come back with the next change in Zammad.
func TestADeletedTicketStaysDeleted(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSyncWorld(t, db, `,"settings":{"import_new":true}`)
		remote := s.z.open("Printer", "It is broken", false)
		s.poll()
		id := s.local(remote)
		if res := s.a.Do("DELETE", fmt.Sprintf("/api/tickets/%d", id), ""); res.Status != http.StatusOK {
			t.Fatalf("delete: %d %s", res.Status, res.Body)
		}
		s.webhook(remote, s.z.reply(remote, "Hello?", false))
		s.poll()
		s.z.reply(remote, "Anybody?", false)
		s.poll()
		if n := s.num(`SELECT COUNT(*) FROM tickets`); n != 0 {
			t.Errorf("%d tickets came back", n)
		}
	})
}

// A ticket deleted in Zammad is no failure of the connection; asked for by
// hand, it gets a new one.
func TestATicketDeletedInZammadIsNoFailure(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSyncWorld(t, db, "")
		id := s.newTicket("Printer")
		s.deliver()
		remote := s.remote(id)
		s.z.mu.Lock()
		delete(s.z.tickets, remote)
		s.z.mu.Unlock()
		s.comment(id, "Still there?", false)
		s.deliver()
		s.patch(id, `{"priority":"high"}`)
		s.file(id, "a.txt")
		s.deliver()
		if n := s.num(`SELECT failures FROM ticketsync_connections`); n != 0 {
			t.Errorf("%d failures", n)
		}
		if n := s.num(`SELECT COUNT(*) FROM integration_deliveries WHERE status IN ('failed', 'pending')`); n != 0 {
			t.Errorf("%d deliveries failed", n)
		}
		if n := s.z.count("POST /api/v1/tickets") - s.z.count("POST /api/v1/tickets/"); n != 1 {
			t.Errorf("%d tickets made", n)
		}
		s.z.open("Another", "Text", false)
		s.z.open("Another", "Text", false)
		if res := s.a.Do("POST", fmt.Sprintf("%s/connections/%s/sync-ticket/%d", base, s.conn.ID, id), "{}"); res.Status != http.StatusOK {
			t.Fatalf("by hand: %d %s", res.Status, res.Body)
		}
		if now := s.remote(id); now == 0 || now == remote {
			t.Errorf("linked to %d", now)
		}
	})
}
