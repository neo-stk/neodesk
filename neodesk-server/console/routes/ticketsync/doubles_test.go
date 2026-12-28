package ticketsync_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ticketsync"
)

func isPost(r *http.Request, path string) bool {
	return r.Method == http.MethodPost && r.URL.Path == "/api/v1/"+path
}

// Zammad calls the other instance of a cluster about what this one is just
// writing: nothing of it comes back as a comment, a file or a ticket.
func TestAnotherInstanceKnowsOurOwnArticles(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSyncWorld(t, db, `,"settings":{"import_new":true}`)
		other := s.second()
		s.z.after = func(r *http.Request) bool {
			if isPost(r, "tickets") || isPost(r, "ticket_articles") {
				s.z.mu.Lock()
				last := s.z.articles[len(s.z.articles)-1]
				s.z.mu.Unlock()
				s.webhookTo(other, last.ticket, last)
			}
			return false
		}
		id := s.newTicket("Printer")
		s.deliver()
		s.comment(id, "On my way", false)
		s.deliver()
		s.file(id, "a.txt")
		s.deliver()
		s.z.after = nil
		s.poll()
		got := s.ticket(id)
		if bodies(got) != "On my way|" || len(got.Attachments) != 1 {
			t.Errorf("comments %q, files %+v", bodies(got), got.Attachments)
		}
		if n := s.num(`SELECT COUNT(*) FROM tickets`); n != 1 {
			t.Errorf("%d tickets", n)
		}
		if n := s.num(`SELECT COUNT(*) FROM ticketsync_pending`); n != 0 {
			t.Errorf("%d notes left", n)
		}
	})
}

// Zammad does its work and the answer is lost: the next attempt finds the
// ticket, the comment and the file instead of making them again.
func TestALostAnswerMakesNothingTwice(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSyncWorld(t, db, "")
		lose := func(path string) {
			lost := false
			s.z.after = func(r *http.Request) bool {
				if !lost && isPost(r, path) {
					lost = true
					return true
				}
				return false
			}
		}
		lose("tickets")
		id := s.newTicket("Printer")
		s.deliver()
		lose("ticket_articles")
		s.comment(id, "On my way", false)
		s.deliver()
		lose("ticket_articles")
		s.file(id, "a.txt")
		s.deliver()
		s.z.after = nil
		s.poll()
		if n := s.z.count("POST /api/v1/tickets") - s.z.count("POST /api/v1/tickets/"); n != 1 {
			t.Errorf("%d tickets made", n)
		}
		all := ""
		for _, a := range s.z.of(s.remote(id)) {
			all += strings.SplitN(a.body, "\n", 2)[0] + "|"
		}
		if all != "It is broken|e2e_admin:|Attached file: a.txt (e2e_admin)|" {
			t.Errorf("articles %q", all)
		}
		if got := s.ticket(id); bodies(got) != "On my way|" || len(got.Attachments) != 1 {
			t.Errorf("here: %q %+v", bodies(got), got.Attachments)
		}
		// A server that stopped in the middle left a note: the next one waits
		// until nobody can be sending any more, then looks
		s.comment(id, "Second try", false)
		s.exec(`INSERT INTO ticketsync_pending (connection_id, kind, ref, ticket_id, hash, tries, created_ms)
			SELECT connection_id, 'comment', '2', ticket_id, 'x', 1, (SELECT MAX(created_ms) FROM integration_events) + 1000 FROM ticketsync_links`)
		s.z.reply(s.remote(id), "e2e_admin:\nSecond try", false)
		s.deliver()
		if n := s.num(`SELECT COUNT(*) FROM integration_deliveries WHERE status = 'pending'`); n != 1 {
			t.Errorf("%d deliveries wait", n)
		}
		s.exec(`UPDATE ticketsync_pending SET created_ms = 1`)
		s.deliver()
		n := 0
		for _, a := range s.z.of(s.remote(id)) {
			if strings.Contains(a.body, "Second try") {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%d articles of one comment", n)
		}
	})
}

// The same articles and the same new ticket reach two instances at once.
func TestTwoInstancesTakeAnArticleOnce(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSyncWorld(t, db, `,"settings":{"import_new":true}`)
		other := s.second()
		both := func(ticket int, a *zArticle) {
			var wg sync.WaitGroup
			for _, w := range []*routetest.World{s.w, other} {
				wg.Go(func() { s.webhookTo(w, ticket, a) })
			}
			wg.Wait()
		}
		want := ""
		var remotes []int
		for i := range 5 {
			remote := s.z.open(fmt.Sprintf("Ticket %d", i), "Text", false)
			remotes = append(remotes, remote)
			both(remote, s.z.of(remote)[0])
		}
		for i := range 8 {
			both(remotes[0], s.z.reply(remotes[0], fmt.Sprintf("Answer %d", i), false))
			want += fmt.Sprintf("Answer %d|", i)
		}
		if n := s.num(`SELECT COUNT(*) FROM tickets`); n != 5 {
			t.Errorf("%d tickets of 5", n)
		}
		if got := bodies(s.ticket(s.local(remotes[0]))); got != want {
			t.Errorf("comments %q", got)
		}
		s.poll()
		if got := bodies(s.ticket(s.local(remotes[0]))); got != want {
			t.Errorf("comments after a poll %q", got)
		}
	})
}

// One instance downloads a file while another takes the same one over.
func TestTwoInstancesTakeAFileOnce(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSyncWorld(t, db, "")
		other := s.second()
		id := s.newTicket("Printer")
		s.deliver()
		remote := s.remote(id)
		art := s.z.reply(remote, "See the picture", false, zFile{name: "a.txt", data: []byte("abc")})
		var met atomic.Bool
		s.z.fault = func(_ http.ResponseWriter, r *http.Request) bool {
			if strings.Contains(r.URL.Path, "ticket_attachment") && met.CompareAndSwap(false, true) {
				s.webhookTo(other, remote, art)
			}
			return false
		}
		s.webhook(remote, art)
		if n := s.z.count("GET /api/v1/ticket_attachment/"); n != 2 {
			t.Fatalf("%d downloads, the two didn't meet", n)
		}
		if got := s.ticket(id); bodies(got) != "See the picture|" || len(got.Attachments) != 1 {
			t.Errorf("comments %q, files %+v", bodies(got), got.Attachments)
		}
		if n := s.num(`SELECT COUNT(*) FROM ticketsync_attachments`); n != 1 {
			t.Errorf("%d files in the ledger", n)
		}
		if n := s.num(`SELECT COUNT(*) FROM ticketsync_pending`); n != 0 {
			t.Errorf("%d still waiting", n)
		}
	})
}

// Zammad hangs up while its webhook is being worked on, and calls again.
func TestAWebhookCutOffComesInOnce(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSyncWorld(t, db, "")
		id := s.newTicket("Printer")
		s.deliver()
		art := s.z.reply(s.remote(id), "See the picture", false, zFile{name: "a.txt", data: []byte("abc")})
		body := fmt.Sprintf(`{"ticket":{"id":%d,"title":"Printer"},"article":{"created_at":"2026-12-28T12:00:00Z","sender":"Customer","type":"note","internal":false,"preferences":{},"id":%d,"from":"Anna","body":"See the picture","attachments":[{"id":%d,"filename":"a.txt","size":"3"}]}}`,
			s.remote(id), art.id, art.files[0].id)
		call := func(ctx context.Context) {
			_, _ = s.w.Server.Deps().TicketSync.HandleWebhook(ctx, s.conn.ID, ticketsync.WebhookRequest{RawBody: []byte(body),
				Headers: http.Header{"X-Hub-Signature-256": {sign256(s.secret, []byte(body))}}})
		}
		ctx, hangUp := context.WithCancel(t.Context())
		s.z.after = func(r *http.Request) bool {
			if strings.Contains(r.URL.Path, "ticket_attachment") {
				hangUp()
			}
			return false
		}
		call(ctx)
		s.z.after = nil
		call(t.Context())
		if got := s.ticket(id); bodies(got) != "See the picture|" || len(got.Attachments) != 1 {
			t.Errorf("comments %q, files %+v", bodies(got), got.Attachments)
		}
	})
}

// listener is a sink that notes the ticket events it is asked about.
type listener struct{ asked []string }

func (l *listener) Name() string                         { return "listener" }
func (l *listener) Gone(context.Context, string, string) {}
func (l *listener) Targets(_ context.Context, ev integrations.Event) ([]string, error) {
	l.asked = append(l.asked, string(ev.Type))
	return nil, nil
}
func (l *listener) Deliver(context.Context, *integrations.Delivery, integrations.Event) integrations.Attempt {
	return integrations.Attempt{OK: true}
}

// Webhooks and notification channels hear of a ticket and nothing of its files.
// Tickets nobody linked leave no trace in the log.
func TestOthersHearNothingOfTheSync(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSyncWorld(t, db, "")
		l := &listener{}
		s.w.Server.Deps().Integrations.AddSink(l)
		id := s.newTicket("Printer")
		s.file(id, "a.txt")
		s.deliver()
		if got := strings.Join(l.asked, " "); got != "ticket.created" {
			t.Errorf("events %q", got)
		}
		s.exec(`DELETE FROM ticketsync_log`)
		stranger := s.z.open("Not ours", "Text", false)
		s.webhook(stranger, s.z.of(stranger)[0])
		s.poll()
		if n := s.num(`SELECT COUNT(*) FROM ticketsync_log`); n != 0 {
			t.Errorf("%d log rows", n)
		}
	})
}

// Files that don't fit into one request go one by one.
func TestManyFilesGoOneByOne(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSyncWorld(t, db, "")
		id := s.newTicket("Printer")
		big := strings.Repeat("YWJj", 13_000_000/3)
		for _, name := range []string{"a.bin", "b.bin"} {
			if res := s.a.Do("POST", fmt.Sprintf("/api/tickets/%d/attachments", id), `{"filename":"`+name+`","data":"`+big+`"}`); res.Status >= 300 {
				t.Fatalf("file: %d %s", res.Status, res.Body)
			}
		}
		s.exec(`UPDATE tickets SET device_id = '900100001', source = 'device' WHERE id = ?`, id)
		s.exec(`UPDATE ticket_attachments SET uploaded_by = 'agent:900100001' WHERE ticket_id = ?`, id)
		s.deliver()
		files := ""
		for _, a := range s.z.of(s.remote(id)) {
			for _, f := range a.files {
				files += f.name + " "
			}
			files += "|"
		}
		if files != "a.bin |b.bin |" {
			t.Errorf("files %q", files)
		}
	})
}
