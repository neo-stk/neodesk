package ticketsync_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// A file staff put on a ticket stays with staff in NeoDesk, so it is an
// internal article in Zammad, and stays here when internal notes are off. A
// file of the computer goes with the ticket.
func TestStaffFilesStayInternal(t *testing.T) {
	for _, off := range []bool{false, true} {
		storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
			more := ""
			if off {
				more = `,"mapping":{"internal_notes":"off"}`
			}
			s := newSyncWorld(t, db, more)
			id := s.newTicket("Printer")
			s.file(id, "screen.png")
			s.file(id, "staff.txt")
			s.exec(`UPDATE tickets SET device_id = '900100001', source = 'device', created_by = 'agent:900100001' WHERE id = ?`, id)
			s.exec(`UPDATE ticket_attachments SET uploaded_by = 'agent:900100001' WHERE ticket_id = ? AND filename = 'screen.png'`, id)
			s.deliver()
			s.file(id, "later.txt")
			s.deliver()
			public, internal := "", ""
			for _, a := range s.z.of(s.remote(id)) {
				for _, f := range a.files {
					if a.internal {
						internal += f.name + " "
					} else {
						public += f.name + " "
					}
				}
			}
			want := "staff.txt later.txt "
			if off {
				want = ""
			}
			if public != "screen.png " || internal != want {
				t.Errorf("internal notes off %v: public %q, internal %q", off, public, internal)
			}
		})
	}
}

// A ticket whose files don't all go through gets the rest at the next try,
// and no second ticket.
func TestATicketGetsTheRestOfItsFiles(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSyncWorld(t, db, "")
		id := s.newTicket("Printer")
		s.file(id, "a.txt")
		s.file(id, "b.txt")
		s.exec(`DELETE FROM integration_events WHERE type = 'ticket.changed'`)
		s.z.setFault(func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path == "/api/v1/ticket_articles" {
				w.WriteHeader(http.StatusServiceUnavailable)
				return true
			}
			return false
		})
		s.deliver()
		s.z.setFault(nil)
		s.deliver()
		if n := s.z.count("POST /api/v1/tickets") - s.z.count("POST /api/v1/tickets/"); n != 1 {
			t.Errorf("%d tickets", n)
		}
		names := ""
		for _, a := range s.z.of(s.remote(id)) {
			for _, f := range a.files {
				names += f.name + " "
			}
		}
		if names != "a.txt b.txt " {
			t.Errorf("files %q", names)
		}
	})
}

// The description of an imported ticket is its first public article, never an
// internal one; without a public article it stays empty.
func TestAnInternalArticleIsNoDescription(t *testing.T) {
	for _, by := range []string{"poll", "webhook"} {
		storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
			s := newSyncWorld(t, db, `,"settings":{"import_new":true}`)
			mixed := s.z.open("Mixed", "The customer is difficult", true)
			s.z.reply(mixed, "My printer is broken", false)
			last := s.z.reply(mixed, "Give no discount", true)
			hidden := s.z.open("Hidden", "Only for us", true)
			if by == "poll" {
				s.poll()
			} else {
				s.webhook(mixed, last)
				s.webhook(hidden, s.z.of(hidden)[0])
			}
			got := s.ticket(s.local(mixed))
			internal := ""
			for _, c := range got.Comments {
				if !c.Internal {
					t.Errorf("%s: public comment %q", by, c.Body)
				}
				internal += c.Body + "|"
			}
			if got.Description != "My printer is broken" || internal != "The customer is difficult|Give no discount|" {
				t.Errorf("%s: description %q, comments %q", by, got.Description, internal)
			}
			if got := s.ticket(s.local(hidden)); got.Description != "" || len(got.Comments) != 1 || !got.Comments[0].Internal {
				t.Errorf("%s: %+v", by, got)
			}
		})
	}
}

// An internal note stays internal with every setting.
func TestNoInternalNoteBecomesPublic(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSyncWorld(t, db, "")
		if res := s.a.Do("PATCH", base+"/connections/"+s.conn.ID, `{"mapping":{"internal_notes":"public"}}`); res.Status != http.StatusBadRequest {
			t.Errorf("public was taken: %d %s", res.Status, res.Body)
		}
		s.exec(`UPDATE ticketsync_connections SET mapping = '{"internal_notes":"public"}'`)
		id := s.newTicket("Printer")
		s.comment(id, "Call the lawyer", true)
		s.deliver()
		for _, a := range s.z.of(s.remote(id)) {
			if strings.Contains(a.body, "lawyer") && !a.internal {
				t.Errorf("a public article: %q", a.body)
			}
		}
	})
}

// An imported ticket belongs to no organization, so only a connection for
// everything imports; one stored with another scope doesn't.
func TestOnlyAConnectionForEverythingImports(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSyncWorld(t, db, `,"settings":{"import_new":true}`)
		s.exec(`INSERT INTO organizations (id, name) VALUES ('org1', 'Fernhill')`)
		if res := s.a.Do("PATCH", base+"/connections/"+s.conn.ID, `{"scope_type":"organization","scope_id":"org1"}`); res.Status != http.StatusBadRequest || !strings.Contains(res.Body, "invalid_settings.import_new") {
			t.Errorf("import with an organization: %d %s", res.Status, res.Body)
		}
		s.exec(`UPDATE ticketsync_connections SET scope_type = 'organization', scope_id = 'org1'`)
		id := s.z.open("New", "Text", false)
		s.poll()
		s.webhook(id, s.z.of(id)[0])
		if n := s.num(`SELECT COUNT(*) FROM tickets`); n != 0 {
			t.Errorf("%d tickets imported", n)
		}
	})
}
