package ticketsync_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ticketsync"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ticketsync/zammad"
)

// remote is a Zammad with the group Support in memory: what it lists, the
// articles and tags of its tickets and the files it hands out.
type remote struct {
	mu       sync.Mutex
	tickets  []map[string]any
	articles map[string][]map[string]any
	tags     map[string][]string
	file     []byte
	// posted are the bodies of the tickets and articles written to it
	posted []map[string]any
	paths  []string
	// large is the ticket whose articles are larger than a poll reads
	large string
	// down answers everything with 503, echo with the request's own token;
	// refused answers the token with 401
	down, echo, refused bool
}

func (z *remote) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.paths = append(z.paths, r.Method+" "+r.URL.Path)
	if z.down {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if z.refused {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if z.echo && (z.file == nil || strings.HasPrefix(r.URL.Path, "/api/v1/ticket_attachment/")) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "bad header " + r.Header.Get("Authorization")})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	answer := func(v any) { _ = json.NewEncoder(w).Encode(v) }
	last := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
	switch {
	case r.Method == http.MethodPost && (r.URL.Path == "/api/v1/tickets" || r.URL.Path == "/api/v1/ticket_articles"):
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		z.posted = append(z.posted, body)
		n := 199 + len(z.posted)
		answer(map[string]any{"id": n, "number": "90" + itoa(n), "title": body["title"], "article_ids": []int{n + 500}, "updated_at": "2026-12-28T10:00:00Z"})
	case strings.HasPrefix(r.URL.Path, "/api/v1/ticket_articles/by_ticket/"):
		if last == z.large {
			answer([]map[string]any{{"id": 1, "body": strings.Repeat("a", 9<<20)}})
			return
		}
		answer(append([]map[string]any{}, z.articles[last]...))
	case strings.HasPrefix(r.URL.Path, "/api/v1/ticket_attachment/"):
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write(z.file)
	case r.URL.Path == "/api/v1/tags":
		answer(map[string]any{"tags": append([]string{}, z.tags[r.URL.Query().Get("o_id")]...)})
	case r.URL.Path == "/api/v1/tickets/search":
		out := []map[string]any{}
		for _, tk := range z.tickets {
			out = append(out, named(tk))
		}
		answer(out)
	case strings.HasPrefix(r.URL.Path, "/api/v1/tickets/") && r.Method == http.MethodGet:
		for _, tk := range z.tickets {
			if fmt.Sprint(tk["id"]) == last {
				answer(named(tk))
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	case r.URL.Path == "/api/v1/ticket_states":
		answer([]map[string]any{{"id": 2, "name": "open"}, {"id": 4, "name": "closed"}})
	case r.URL.Path == "/api/v1/ticket_priorities":
		answer([]map[string]any{{"id": 2, "name": "2 normal"}})
	case r.URL.Path == "/api/v1/groups":
		answer([]map[string]any{{"id": 1, "name": "Support"}})
	case r.URL.Path == "/api/v1/users/search":
		answer([]any{})
	default:
		answer(map[string]any{"success": true})
	}
}

// named is a ticket as Zammad gives it with expand=true.
func named(tk map[string]any) map[string]any {
	out := map[string]any{"state": map[any]string{2: "open", 4: "closed"}[tk["state_id"]], "priority": "2 normal"}
	if tk["group_id"] == 1 {
		out["group"] = "Support"
	}
	for k, v := range tk {
		out[k] = v
	}
	return out
}

// synced is a service with one connection to a remote; NeoDesk ticket 1 is
// linked to Zammad ticket 200.
type synced struct {
	t      *testing.T
	z      *remote
	svc    *ticketsync.Service
	ft     *fakeTickets
	conn   *ticketsync.Connection
	secret string
	now    time.Time
	// lease is what the service's timer asks before each round
	lease func() bool
}

func newSynced(t *testing.T, db *store.DB, settings map[string]any, change ...func(*ticketsync.Options)) *synced {
	t.Helper()
	s := &synced{t: t, z: &remote{articles: map[string][]map[string]any{}, tags: map[string][]string{}}, ft: newFakeTickets(),
		now: time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)}
	srv := httptest.NewServer(s.z)
	t.Cleanup(srv.Close)
	s.ft.tickets[1] = &ticketsync.LocalTicket{ID: 1, Title: "Router down", Description: "No ping", Status: "open", Priority: "medium"}
	s.ft.nextID = 2
	change = append([]func(*ticketsync.Options){func(o *ticketsync.Options) { o.Lease = func() bool { return s.lease() } }}, change...)
	s.svc = newTestService(t, db, s.ft, func() time.Time { return s.now }, change...)
	all := map[string]any{"group": "Support"}
	for k, v := range settings {
		all[k] = v
	}
	var err error
	s.conn, s.secret, err = s.svc.Create(t.Context(), ticketsync.Input{
		Kind: zammad.Kind, Name: strPtr("Zammad"), URL: strPtr(srv.URL), Settings: &all, Secrets: &map[string]string{"api_token": "secret-tok"},
	}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.svc.SyncTicket(t.Context(), s.conn.ID, 1); err != nil {
		t.Fatal(err)
	}
	return s
}

// rounds lets the service's timer look n times whether a poll is due, each
// time to the end, however long a poll takes on a slow machine.
func (s *synced) rounds(n int) {
	s.t.Helper()
	ctx, stop := context.WithTimeout(s.t.Context(), time.Minute)
	defer stop()
	begun := 0
	s.lease = func() bool {
		if begun == n {
			stop()
			return false
		}
		begun++
		return true
	}
	s.svc.Run(ctx)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		s.t.Fatalf("%d of %d rounds in a minute", begun, n)
	}
}

// hook sends a signed delivery.
func (s *synced) hook(body string) ticketsync.PollResult {
	s.t.Helper()
	res, err := s.svc.HandleWebhook(s.t.Context(), s.conn.ID, ticketsync.WebhookRequest{
		Headers: http.Header{"X-Hub-Signature-256": {sign(s.secret, []byte(body))}}, RawBody: []byte(body),
	})
	if err != nil {
		s.t.Fatal(err)
	}
	return res
}

func (s *synced) poll() ticketsync.PollResult {
	s.t.Helper()
	res, err := s.svc.PollNow(s.t.Context(), s.conn.ID)
	if err != nil {
		s.t.Fatal(err)
	}
	return res
}

// logged gives the details of the sync log's rows with the action and
// outcome.
func (s *synced) logged(action, outcome string) []string {
	s.t.Helper()
	rows, err := s.svc.Log(s.t.Context(), s.conn.ID, 500)
	if err != nil {
		s.t.Fatal(err)
	}
	var out []string
	for _, row := range rows {
		if row.Action == action && row.Outcome == outcome {
			out = append(out, row.Detail)
		}
	}
	return out
}

// A public comment of an agent goes on to the requester while the ticket
// is open, also when the same change closes or reopens it. A comment of
// anybody else, an internal one and one on a ticket that ended before stay
// in the console.
func TestAgentCommentsGoOnToTheRequester(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSynced(t, db, nil)
		s.ft.tickets[1].RequesterEmail = "kunde@example.com"
		send := func(id int, state, article string) ticketsync.NewLocalComment {
			t.Helper()
			before := len(s.ft.comments[1])
			s.hook(`{"ticket":{"id":200,"number":"90200","title":"Router down","state":"` + state + `"},"article":{"created_at":"2026-12-28T12:00:00Z","sender":"Customer","type":"note","internal":false,"preferences":{},"id":` + itoa(id) + `,"from":"alice","body":"text",` + article + `}}`)
			if len(s.ft.comments[1]) != before+1 {
				t.Fatalf("article %d made no comment", id)
			}
			return s.ft.comments[1][before]
		}
		for i, c := range []struct {
			name, state, article string
			fromAgent, forward   bool
		}{
			{"a customer", "open", `"sender":"Customer","internal":false`, false, false},
			{"the system", "open", `"sender":"System","internal":false`, false, false},
			{"an agent's internal note", "open", `"sender":"Agent","type":"note","internal":true`, true, false},
			{"an agent", "open", `"sender":"Agent","type":"note","internal":false`, true, true},
			{"an agent by mail", "open", `"sender":"Agent","type":"email","preferences":{"email_address_id":1},"internal":false,"to":"Kunde Test <Kunde@example.com>","cc":null`, true, true},
			{"an agent by mail with the requester in cc", "open", `"sender":"Agent","type":"email","preferences":{"email_address_id":1},"internal":false,"to":"chef@example.net","cc":"\"Test, Kunde\" <kunde@example.com>"`, true, true},
			{"an agent's forward", "open", `"sender":"Agent","type":"email","preferences":{"email_address_id":1},"internal":false,"to":"\"kunde@example.com\" <supplier@example.net>","cc":""`, false, false},
			{"an agent's mail to a line nobody can read", "open", `"sender":"Agent","type":"email","preferences":{"email_address_id":1},"internal":false,"to":"kunde@example.com <","cc":null`, false, false},
			{"a mail under an agent's address", "open", `"sender":"Agent","type":"email","preferences":{"send-auto-response":true,"is-auto-response":false},"internal":false,"to":"kunde@example.com","cc":null`, false, false},
			{"a mail with both marks", "open", `"sender":"Agent","type":"email","preferences":{"email_address_id":1,"is-auto-response":false},"internal":false,"to":"kunde@example.com","cc":null`, false, false},
			{"an agent before the tickets were linked", "open", `"sender":"Agent","internal":false,"created_at":"2026-12-28T11:54:59Z"`, false, false},
			{"an agent whose Zammad's clock is behind", "open", `"sender":"Agent","internal":false,"created_at":"2026-12-28T11:56:00Z"`, true, true},
			{"a mail nobody knows the way of", "open", `"sender":"Agent","type":"email","internal":false,"to":"kunde@example.com","cc":null`, false, false},
			{"an agent who closes", "closed", `"sender":"Agent","type":"note","internal":false`, true, true},
			{"an agent after the end", "closed", `"sender":"Agent","type":"note","internal":false`, true, false},
			{"an agent who reopens", "open", `"sender":"Agent","type":"note","internal":false`, true, true},
		} {
			got := send(900+i, c.state, c.article)
			if got.FromAgent != c.fromAgent || got.ForRequester != c.forward {
				t.Errorf("%s: from an agent %v, for the requester %v", c.name, got.FromAgent, got.ForRequester)
			}
			if byMail := strings.Contains(c.article, `"type":"email"`); c.forward && got.Mailed != byMail {
				t.Errorf("%s: already mailed %v", c.name, got.Mailed)
			}
		}
		n := 0
		for _, detail := range s.logged("comment", "ok") {
			if detail == "comment synced, already mailed by Zammad" {
				n++
			}
		}
		if n != 2 {
			t.Errorf("the log says of %d comments that Zammad mailed them", n)
		}
	})
}

// A computer's ticket has no address. There an agent's mail to the customer of
// the Zammad ticket is the answer, whether the payload names the customer, or
// the ticket has to be asked, or a poll brings it. A mail to somebody else stays
// in the console, and so does every mail without a customer's address.
func TestAMailOnATicketWithoutAnAddress(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		mail := `"type":"email","preferences":{"email_address_id":1},"cc":null,"to":`
		for _, c := range []struct {
			name, customer, listed, article string
			forward                         bool
		}{
			{"to the customer of the payload", `,"customer":{"email":"desk@example.com"}`, "", mail + `"Desk <Desk@example.com>"`, true},
			{"to the customer Zammad names", "", "desk@example.com", mail + `"desk@example.com"`, true},
			{"to a supplier", `,"customer":{"email":"desk@example.com"}`, "", mail + `"supplier@example.net"`, false},
			{"to a supplier, asked", "", "desk@example.com", mail + `"supplier@example.net"`, false},
			{"without a customer's address", "", "", mail + `"desk@example.com"`, false},
			{"a note", "", "", `"type":"note"`, true},
		} {
			for _, by := range []string{"webhook", "poll"} {
				if by == "poll" && c.customer != "" {
					continue
				}
				s := newSynced(t, db, nil)
				tk := map[string]any{"id": 200, "number": "90200", "title": "Router down", "group_id": 1, "state_id": 2, "priority_id": 2, "updated_at": "2026-12-28T12:01:00Z", "customer_id": 9, "customer": c.listed}
				s.z.tickets = []map[string]any{tk}
				article := `{"created_at":"2026-12-28T12:00:00Z","sender":"Agent","internal":false,"preferences":{},"id":900,"body":"text",` + c.article + `}`
				if by == "poll" {
					var listed map[string]any
					if err := json.Unmarshal([]byte(article), &listed); err != nil {
						t.Fatal(err)
					}
					s.z.articles["200"] = []map[string]any{listed}
					s.poll()
				} else {
					s.hook(`{"ticket":{"id":200,"state":"open"` + c.customer + `},"article":` + article + `}`)
				}
				got := s.ft.comments[1]
				if len(got) != 1 || got[0].ForRequester != c.forward || got[0].FromAgent != c.forward {
					t.Errorf("%s by %s: %+v", c.name, by, got)
				}
				if _, err := s.svc.Delete(t.Context(), s.conn.ID); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
}

// An article in a payload that leaves out who may see it isn't guessed: the
// ticket is read whole.
func TestAPayloadWithoutAllMarksReadsTheTicket(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSynced(t, db, nil)
		s.z.tickets = []map[string]any{{"id": 200, "number": "90200", "title": "Router down", "group_id": 1, "state_id": 2, "priority_id": 2, "updated_at": "2026-12-28T11:00:00Z"}}
		all := map[string]any{"sender": "Agent", "type": "note", "internal": true, "preferences": map[string]any{}, "from": "Kim", "body": "no discount", "created_at": "2026-12-28T12:00:00Z"}
		n := 0
		for _, change := range []func(m map[string]any){
			func(m map[string]any) { delete(m, "internal") },
			func(m map[string]any) { m["internal"] = "true" },
			func(m map[string]any) { m["internal"] = nil },
			func(m map[string]any) { delete(m, "sender") },
			func(m map[string]any) { delete(m, "created_at") },
			func(m map[string]any) { delete(m, "type") },
			func(m map[string]any) { delete(m, "preferences") },
			func(m map[string]any) { delete(m, "preferences"); m["internal"] = false },
			func(m map[string]any) { m["type"], m["cc"] = "email", nil },
			func(m map[string]any) { m["type"], m["to"] = "email", "kunde@example.com" },
		} {
			n++
			listed, sent := maps.Clone(all), maps.Clone(all)
			listed["id"], sent["id"] = 900+n, 900+n
			s.z.articles["200"] = append(s.z.articles["200"], listed)
			change(sent)
			body, _ := json.Marshal(map[string]any{"ticket": map[string]any{"id": 200, "state": "open"}, "article": sent})
			s.hook(string(body))
			got := s.ft.comments[1]
			if len(got) != n || !got[n-1].Internal || !got[n-1].FromAgent || got[n-1].ForRequester {
				t.Fatalf("payload %s: %+v", body, got)
			}
		}
	})
}

// A server that repeats the request's token doesn't get it shown or logged.
func TestTheTokenIsInNoError(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSynced(t, db, nil)
		s.z.echo = true
		_, err := s.svc.PollNow(t.Context(), s.conn.ID)
		c, _ := s.svc.Get(t.Context(), s.conn.ID)
		rows := s.logged("poll", "failed")
		if err == nil || len(rows) == 0 || !strings.Contains(c.LastError, "Token token=") {
			t.Fatalf("%v, %q, %q", err, c.LastError, rows)
		}
		if text := err.Error() + c.LastError + strings.Join(rows, " "); strings.Contains(text, "secret-tok") {
			t.Errorf("the token is in %q", text)
		}

		// A file's download too
		s.z.file = []byte("abc")
		s.hook(`{"ticket":{"id":200,"state":"open"},"article":{"created_at":"2026-12-28T12:00:00Z","sender":"Agent","type":"note","internal":false,"preferences":{},"id":900,"body":"see file","attachments":[{"id":81,"filename":"a.txt","size":3}]}}`)
		rows = append(s.logged("attachment", "skipped"), s.logged("attachment", "failed")...)
		if text := strings.Join(rows, " "); !strings.Contains(text, "Token token=") || strings.Contains(text, "secret-tok") {
			t.Errorf("sync log of a download %q", rows)
		}
	})
}

// A mask that was copied with white space isn't a new token.
func TestAMaskIsNoToken(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSynced(t, db, nil)
		other := "https://other.example.com"
		for _, mask := range []string{"********", " ********", "********\t", "••••••••"} {
			if _, _, err := s.svc.Update(t.Context(), s.conn.ID, ticketsync.Input{URL: &other, Secrets: &map[string]string{"api_token": mask}}); err == nil {
				t.Errorf("%q was taken for a token", mask)
			}
		}
		s.poll()
	})
}

// A connection stored with a scope and importing on can be changed. Only asking
// for the two together is refused.
func TestAStoredScopeWithImportingCanBeChanged(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSynced(t, db, map[string]any{"import_new": true})
		if _, err := db.Exec(t.Context(), `UPDATE ticketsync_connections SET scope_type = 'organization', scope_id = 'org-1'`); err != nil {
			t.Fatal(err)
		}
		off, name := false, "Other"
		for _, in := range []ticketsync.Input{{Enabled: &off}, {Name: &name}, {Settings: &map[string]any{"group": "Sales"}}} {
			if _, _, err := s.svc.Update(t.Context(), s.conn.ID, in); err != nil {
				t.Errorf("%+v: %v", in, err)
			}
		}
		if _, _, err := s.svc.Update(t.Context(), s.conn.ID, ticketsync.Input{Settings: &map[string]any{"import_new": true}}); err == nil {
			t.Error("importing with a scope was taken")
		}
	})
}

// A ticket whose comments are too large to read is named in the sync log
// and keeps its state in step; the poll goes on with the other tickets.
func TestAPollGoesOnPastATicketTooLargeToRead(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSynced(t, db, map[string]any{"import_new": true})
		s.z.large = "200"
		s.z.tickets = []map[string]any{
			{"id": 200, "number": "90200", "title": "Router down", "group_id": 1, "state_id": 4, "priority_id": 2, "updated_at": "2026-12-28T11:00:00Z"},
			{"id": 201, "number": "90201", "title": "Printer", "group_id": 1, "state_id": 2, "priority_id": 2, "created_at": "2026-12-28T12:00:00Z", "updated_at": "2026-12-28T12:00:00Z"},
		}
		s.z.articles["201"] = []map[string]any{{"id": 801, "body": "No paper", "sender": "Customer"}}
		if res := s.poll(); res.Imported != 1 || res.Updated != 1 || res.Failed != 0 {
			t.Errorf("poll %+v", res)
		}
		if got := s.ft.tickets[1].Status; got != "closed" {
			t.Errorf("status of the large ticket: %s", got)
		}
		if rows := s.logged("comment", "skipped"); len(rows) != 1 || !strings.Contains(rows[0], "too large") {
			t.Errorf("sync log %q", rows)
		}
		s.poll()
		if rows := s.logged("comment", "skipped"); len(rows) != 1 {
			t.Errorf("sync log after another poll %q", rows)
		}
	})
}

// A connection that is off answers a delivery without a right signature as
// one that is on does, and takes nothing from a signed one.
func TestASwitchedOffConnectionChecksTheSignature(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSynced(t, db, nil)
		off := false
		if _, _, err := s.svc.Update(t.Context(), s.conn.ID, ticketsync.Input{Enabled: &off}); err != nil {
			t.Fatal(err)
		}
		body := `{"ticket":{"id":200,"state":"closed"}}`
		if _, err := s.svc.HandleWebhook(t.Context(), s.conn.ID, ticketsync.WebhookRequest{Headers: http.Header{}, RawBody: []byte(body)}); !errors.Is(err, ticketsync.ErrWebhookUnauthorized) {
			t.Errorf("without a signature: %v", err)
		}
		if res := s.hook(body); res != (ticketsync.PollResult{}) || s.ft.tickets[1].Status != "open" {
			t.Errorf("signed: %+v, ticket %s", res, s.ft.tickets[1].Status)
		}
	})
}

// A delivery or a poll's answer older than the state known here changes
// nothing but adds its new comments. The poll still reads a ticket whose
// webhook came first.
func TestAnOlderDeliveryLeavesTheStateAlone(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSynced(t, db, nil)
		older := `{"ticket":{"id":200,"number":"90200","title":"Old title","state":"closed","priority":"3 high","owner":{"id":5,"email":"alice@example.com"},"updated_at":"2026-12-28T10:10:00Z"}`
		s.hook(older + `}`)
		s.hook(`{"ticket":{"id":200,"number":"90200","title":"New title","state":"open","priority":"2 normal","owner_id":1,"updated_at":"2026-12-28T10:20:00.000Z"}}`)
		s.hook(older + `,"article":{"created_at":"2026-12-28T12:00:00Z","sender":"Customer","type":"note","internal":false,"preferences":{},"id":910,"sender":"Agent","type":"note","from":"Kim","body":"late"}}`)
		if got := s.ft.tickets[1]; got.Status != "open" || got.Priority != "medium" || got.Title != "New title" || got.AssignedTo != "" {
			t.Errorf("after the older delivery: %+v", got)
		}
		if got := len(s.ft.comments[1]); got != 1 {
			t.Errorf("%d comments", got)
		}

		listed := map[string]any{"id": 200, "number": "90200", "title": "Old title", "group_id": 1, "state_id": 4, "priority_id": 2, "updated_at": "2026-12-28T10:10:00Z"}
		s.z.tickets = []map[string]any{listed}
		if s.poll(); s.ft.tickets[1].Status != "open" {
			t.Error("the poll took an older state")
		}
		listed["title"], listed["state_id"], listed["updated_at"] = "New title", 2, "2026-12-28T10:20:00.000Z"
		s.z.articles["200"] = []map[string]any{{"id": 911, "sender": "Agent", "type": "note", "from": "Kim", "body": "not in a webhook"}}
		if res := s.poll(); res.Comments != 1 {
			t.Errorf("the poll after the webhook: %+v", res)
		}
		if res := s.poll(); res.Checked != 0 {
			t.Errorf("the poll of a ticket already read: %+v", res)
		}

		// A time that lies ahead doesn't stop later changes
		s.hook(`{"ticket":{"id":200,"state":"closed","updated_at":"2036-01-01T00:00:00Z"}}`)
		s.hook(`{"ticket":{"id":200,"state":"open","updated_at":"2026-12-28T10:30:00Z"}}`)
		if got := s.ft.tickets[1].Status; got != "open" {
			t.Errorf("after a time ahead: %s", got)
		}
		s.hook(`{"ticket":{"id":200,"state":"closed","updated_at":"` + s.now.Add(23*time.Hour).Format(time.RFC3339) + `"}}`)
		s.hook(`{"ticket":{"id":200,"state":"open","updated_at":"` + s.now.Format(time.RFC3339) + `"}}`)
		if got := s.ft.tickets[1].Status; got != "open" {
			t.Errorf("after a time some hours ahead: %s", got)
		}
	})
}

// With a target group set, a ticket of an unknown group is not imported.
// Tickets NeoDesk made are known by their tag, whatever a text says.
func TestAnImportTakesTheGroupsTicketsNeoDeskDidNotMake(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSynced(t, db, map[string]any{"import_new": true})
		if got := s.z.posted[0]["tags"]; got != "neodesk" {
			t.Errorf("a new ticket's tags: %v", got)
		}
		s.z.tags["303"] = []string{"vip", "neodesk"}
		for _, c := range []struct {
			name, ticket, text string
			imported           int
		}{
			{"without a group", `"id":301,"title":"A"`, "hello", 0},
			{"of the group, with our words", `"id":302,"title":"B","group":{"name":"Support"}`, "see NeoDesk ticket #5 please", 1},
			{"with our tag", `"id":303,"title":"C","group":{"name":"Support"}`, "hello", 0},
		} {
			var listed map[string]any
			_ = json.Unmarshal([]byte("{"+c.ticket+`,"state_id":2,"created_at":"2026-12-28T12:00:00Z"}`), &listed)
			if _, ok := listed["group"]; ok {
				listed["group"] = "Support"
			}
			s.z.tickets = append(s.z.tickets, listed)
			s.z.articles[c.ticket[5:8]] = []map[string]any{{"id": 1, "body": c.text}}
			res := s.hook(`{"ticket":{` + c.ticket + `,"state":"open"},"article":{"created_at":"2026-12-28T12:00:00Z","sender":"Customer","type":"note","internal":false,"preferences":{},"id":9` + c.ticket[5:8] + `,"body":"` + c.text + `"}}`)
			if res.Imported != c.imported || res.Imported+res.Skipped != 1 {
				t.Errorf("%s: %+v", c.name, res)
			}
		}
	})
}

// warnings keeps the warnings a service logs.
type warnings struct{ lines []string }

func (w *warnings) Info(...any)       {}
func (w *warnings) Warn(args ...any)  { w.lines = append(w.lines, fmt.Sprint(args...)) }
func (w *warnings) Error(args ...any) {}

// Deliveries with a wrong signature give one line in the log an hour, which
// names the connection and nothing of the delivery.
func TestAWrongSignatureIsLoggedOnceAnHour(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		log := &warnings{}
		s := newSynced(t, db, nil, func(o *ticketsync.Options) { o.Logger = log })
		refuse := func() {
			t.Helper()
			if _, err := s.svc.HandleWebhook(t.Context(), s.conn.ID, ticketsync.WebhookRequest{
				Headers: http.Header{"X-Hub-Signature-256": {"sha256=c0ffee"}}, RawBody: []byte(`{"ticket":{"title":"words of the body"}}`),
			}); !errors.Is(err, ticketsync.ErrWebhookUnauthorized) {
				t.Fatal(err)
			}
		}
		refuse()
		refuse()
		if len(log.lines) != 1 || !strings.Contains(log.lines[0], s.conn.ID) {
			t.Fatalf("log %q", log.lines)
		}
		for _, hidden := range []string{"c0ffee", "words of the body", s.secret} {
			if strings.Contains(log.lines[0], hidden) {
				t.Errorf("the line has %q: %s", hidden, log.lines[0])
			}
		}
		s.now = s.now.Add(time.Hour)
		if refuse(); len(log.lines) != 2 {
			t.Errorf("log an hour later %q", log.lines)
		}
	})
}

// listNew puts n new tickets with one article each into the remote, from
// the ID first on.
func (s *synced) listNew(first, n int) {
	at := s.now.Format(time.RFC3339)
	for id := first; id < first+n; id++ {
		s.z.tickets = append(s.z.tickets, map[string]any{"id": id, "number": itoa(id), "title": "T" + itoa(id), "group_id": 1, "state_id": 2, "priority_id": 2, "created_at": at, "updated_at": at})
		s.z.articles[itoa(id)] = []map[string]any{{"id": 1000 + id, "body": "hello", "sender": "Customer"}}
	}
}

// A connection imports so many tickets an hour, by webhooks and polls
// together. The others wait, with one row in the sync log, and a later
// poll brings each of them once.
func TestAConnectionImportsSoManyTicketsAnHour(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSynced(t, db, map[string]any{"import_new": true}, func(o *ticketsync.Options) {
			o.PerHour.Tickets = 3
			o.Tick = time.Millisecond
		})
		s.poll()
		s.now = s.now.Add(time.Minute)
		s.listNew(300, 5)
		for _, id := range []string{"300", "301"} {
			s.hook(`{"ticket":{"id":` + id + `,"title":"T","state":"open","group":"Support"},"article":{"created_at":"2026-12-28T12:00:00Z","sender":"Customer","type":"note","internal":false,"preferences":{},"id":1` + id + `,"body":"hello"}}`)
		}
		if res := s.poll(); res.Imported != 1 {
			t.Errorf("up to the limit: %+v", res)
		}
		for id := range 3 {
			s.hook(`{"ticket":{"id":` + itoa(302+id) + `,"title":"T","state":"open","group":"Support"},"article":{"created_at":"2026-12-28T12:00:00Z","sender":"Customer","type":"note","internal":false,"preferences":{},"id":` + itoa(1302+id) + `,"body":"hello"}}`)
		}
		if len(s.ft.tickets) != 4 {
			t.Errorf("%d tickets", len(s.ft.tickets))
		}
		if rows := s.logged("import", "skipped"); len(rows) != 1 || !strings.Contains(rows[0], "wait for a later poll") {
			t.Errorf("sync log %q", rows)
		}

		// Meanwhile the connection is polled at its interval, no oftener
		polls := func() (n int) {
			s.z.paths = nil
			s.rounds(3)
			for _, p := range s.z.paths {
				if p == "POST /api/v1/tickets/search" {
					n++
				}
			}
			return n
		}
		if n := polls(); n != 0 {
			t.Errorf("polled %d times before its interval was over", n)
		}
		s.now = s.now.Add(5 * time.Minute)
		if n := polls(); n != 1 {
			t.Errorf("polled %d times after its interval", n)
		}

		s.now = s.now.Add(time.Hour)
		if res := s.poll(); res.Imported != 2 {
			t.Errorf("an hour later: %+v", res)
		}
		if res := s.poll(); res.Imported != 0 || len(s.ft.tickets) != 6 {
			t.Errorf("after all are in: %+v, %d tickets", res, len(s.ft.tickets))
		}
	})
}

// A poll that fails leaves the time the next one asks from: what is new
// since then still comes in, once Zammad answers again.
func TestAPollAfterAFailedOneTakesWhatIsNewSinceTheLast(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSynced(t, db, map[string]any{"import_new": true}, func(o *ticketsync.Options) {
			o.PerHour.Tickets = 2
			o.Tick = time.Millisecond
		})
		s.poll()
		s.now = s.now.Add(time.Minute)
		s.listNew(300, 3)
		s.poll()
		s.now = s.now.Add(5 * time.Minute)
		s.z.down = true
		if _, err := s.svc.PollNow(t.Context(), s.conn.ID); err == nil {
			t.Fatal("the poll of a Zammad that is down succeeded")
		}
		s.z.paths = nil
		s.rounds(3)
		if len(s.z.paths) != 0 {
			t.Errorf("polled again before the interval was over: %q", s.z.paths)
		}
		s.z.down = false
		s.now = s.now.Add(time.Hour)
		if res := s.poll(); res.Imported != 1 {
			t.Errorf("after the failed poll: %+v", res)
		}
	})
}

// A tick that comes a moment before the interval is over polls all the same.
func TestATickAMomentEarlyPolls(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSynced(t, db, map[string]any{"poll_interval_seconds": 60}, func(o *ticketsync.Options) { o.Tick = 100 * time.Millisecond })
		s.poll()
		s.now = s.now.Add(time.Minute - 20*time.Millisecond)
		s.z.paths = nil
		s.rounds(1)
		if len(s.z.paths) == 0 {
			t.Error("not polled")
		}
	})
}

// While polls fail, the timer waits longer after each one, up to an hour. A
// changed connection is polled at its interval again.
func TestFailedPollsPauseLonger(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSynced(t, db, map[string]any{"poll_interval_seconds": 300}, func(o *ticketsync.Options) { o.Tick = 5 * time.Millisecond })
		s.z.down = true
		start := s.now
		var at []int
		tick := func() {
			before := len(s.z.paths)
			if s.rounds(3); len(s.z.paths) > before {
				at = append(at, int(s.now.Sub(start).Minutes()))
			}
		}
		for _, minute := range []int{0, 4, 5, 14, 15, 34, 35, 74, 75, 134, 135} {
			s.now = start.Add(time.Duration(minute) * time.Minute)
			tick()
		}
		if want := []int{0, 5, 15, 35, 75, 135}; !slices.Equal(at, want) {
			t.Errorf("polled after %v minutes, not %v", at, want)
		}
		if c, _ := s.svc.Get(t.Context(), s.conn.ID); !c.Enabled || c.LastError == "" {
			t.Errorf("enabled %v, last error %q", c.Enabled, c.LastError)
		}
		s.z.down, at = false, nil
		s.now = start.Add(140 * time.Minute)
		if _, _, err := s.svc.Update(t.Context(), s.conn.ID, ticketsync.Input{Secrets: &map[string]string{"api_token": "new"}}); err != nil {
			t.Fatal(err)
		}
		if tick(); len(at) != 1 {
			t.Error("not polled after the new token")
		}
	})
}

// What shows that the external system is back ends the pause: a webhook, or a
// change or a poll on another instance.
func TestAPauseEndsWhenTheSystemIsBack(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		for _, by := range []string{"nothing", "a webhook", "a webhook while the token is refused", "a new token elsewhere", "a poll elsewhere"} {
			s := newSynced(t, db, nil, func(o *ticketsync.Options) { o.Tick = 5 * time.Millisecond })
			elsewhere := newTestService(t, db, s.ft, func() time.Time { return s.now })
			s.z.down = true
			for range 6 {
				_, _ = s.svc.PollNow(t.Context(), s.conn.ID)
				s.now = s.now.Add(time.Minute)
			}
			s.z.down = false
			s.z.refused = by == "a webhook while the token is refused"
			switch by {
			case "a webhook", "a webhook while the token is refused":
				s.hook(`{"ticket":{"id":200,"state":"open"}}`)
			case "a new token elsewhere":
				if _, _, err := elsewhere.Update(t.Context(), s.conn.ID, ticketsync.Input{Secrets: &map[string]string{"api_token": "new"}}); err != nil {
					t.Fatal(err)
				}
			case "a poll elsewhere":
				if _, err := elsewhere.PollNow(t.Context(), s.conn.ID); err != nil {
					t.Fatal(err)
				}
			}
			s.now = s.now.Add(6 * time.Minute)
			before := len(s.z.paths)
			s.rounds(3)
			if polled := len(s.z.paths) > before; polled != (by != "nothing" && !s.z.refused) {
				t.Errorf("after %s: polled %v", by, polled)
			}
			if _, err := s.svc.Delete(t.Context(), s.conn.ID); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// A connection restored on a server with another key says what is missing. A new
// token brings it back with its links.
func TestAConnectionOfAnotherServersKeyTakesANewToken(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSynced(t, db, nil)
		box, err := integrations.BoxFromKey(make([]byte, 32))
		if err != nil {
			t.Fatal(err)
		}
		s.svc = newTestService(t, db, s.ft, func() time.Time { return s.now }, func(o *ticketsync.Options) { o.Box = box })
		if _, err := s.svc.PollNow(t.Context(), s.conn.ID); err == nil {
			t.Error("polled without a token")
		}
		if c, _ := s.svc.Get(t.Context(), s.conn.ID); !strings.Contains(c.LastError, "Enter the API token again") {
			t.Errorf("last error %q", c.LastError)
		}
		name, off, on := "Zammad 2", false, true
		if _, _, err := s.svc.Update(t.Context(), s.conn.ID, ticketsync.Input{Name: &name}); err == nil {
			t.Error("saved without a token")
		} else if _, ok := ticketsync.IsInvalid(err); !ok {
			t.Errorf("saving: %v", err)
		}
		if _, _, err := s.svc.Update(t.Context(), s.conn.ID, ticketsync.Input{Enabled: &off}); err != nil {
			t.Errorf("switching it off: %v", err)
		}
		if _, _, err := s.svc.Update(t.Context(), s.conn.ID, ticketsync.Input{Enabled: &on, Secrets: &map[string]string{"api_token": "new"}}); err != nil {
			t.Fatal(err)
		}
		s.poll()
		if links, err := s.svc.LinksForTicket(t.Context(), 1); err != nil || len(links) != 1 {
			t.Errorf("links %+v %v", links, err)
		}
		if c, _ := s.svc.Get(t.Context(), s.conn.ID); c.LastError != "" {
			t.Errorf("last error after the new token %q", c.LastError)
		}
	})
}

// The sync log says why a public comment stayed in the console.
func TestTheSyncLogSaysWhyACommentStayed(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSynced(t, db, nil)
		s.hook(`{"ticket":{"id":200,"state":"open"},"article":{"created_at":"2026-12-28T12:00:00Z","sender":"Customer","type":"note","internal":false,"preferences":{},"id":901,"sender":"Agent","type":"note","from":"Kim","body":"one","internal":false}}`)
		s.hook(`{"ticket":{"id":200,"state":"open"},"article":{"created_at":"2026-12-28T12:00:00Z","sender":"Customer","type":"note","internal":false,"preferences":{},"id":902,"sender":"Customer","from":"alice","body":"two","internal":false}}`)
		s.ft.tickets[1].Status = "resolved"
		s.hook(`{"ticket":{"id":200,"state":"open"},"article":{"created_at":"2026-12-28T12:00:00Z","sender":"Customer","type":"note","internal":false,"preferences":{},"id":903,"sender":"Agent","type":"note","from":"Kim","body":"three","internal":false}}`)
		got := s.logged("comment", "ok")
		slices.Sort(got)
		want := []string{"comment synced", "comment synced, kept in the console: no agent wrote it", "comment synced, kept in the console: the ticket is resolved or closed"}
		if !slices.Equal(got, want) {
			t.Errorf("sync log %q", got)
		}
	})
}

// A connection downloads so many bytes an hour. A comment comes in at once
// and its files with a later poll.
func TestAConnectionDownloadsSoMuchAnHour(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSynced(t, db, nil, func(o *ticketsync.Options) { o.PerHour.Bytes = 5 })
		s.z.file = []byte("eight by")
		files := `[{"id":81,"filename":"a.txt","size":8},{"id":82,"filename":"b.txt","size":8}]`
		s.hook(`{"ticket":{"id":200,"state":"open","updated_at":"2026-12-28T11:00:00Z"},"article":{"created_at":"2026-12-28T12:00:00Z","sender":"Customer","type":"note","internal":false,"preferences":{},"id":910,"sender":"Agent","type":"note","from":"Kim","body":"see files","attachments":` + files + `}}`)
		if len(s.ft.comments[1]) != 1 || len(s.ft.attachments) != 1 {
			t.Fatalf("%d comments, %d files", len(s.ft.comments[1]), len(s.ft.attachments))
		}
		var attachments []map[string]any
		_ = json.Unmarshal([]byte(files), &attachments)
		s.z.tickets = []map[string]any{{"id": 200, "number": "90200", "title": "Router down", "group_id": 1, "state_id": 2, "priority_id": 2, "updated_at": "2026-12-28T11:00:00Z"}}
		s.z.articles["200"] = []map[string]any{{"id": 910, "sender": "Agent", "type": "note", "from": "Kim", "body": "see files", "attachments": attachments}}
		s.poll()
		s.poll()
		if len(s.ft.attachments) != 1 {
			t.Errorf("%d files within the hour", len(s.ft.attachments))
		}
		if rows := s.logged("attachment", "skipped"); len(rows) != 1 {
			t.Errorf("sync log %q", rows)
		}
		s.now = s.now.Add(time.Hour + time.Second)
		if res := s.poll(); res.Files != 1 || len(s.ft.comments[1]) != 1 || s.ft.attachments[2].Filename != "b.txt" || s.ft.attachments[2].CommentID != s.ft.attachments[1].CommentID {
			t.Errorf("an hour later: %+v, files %+v", res, s.ft.attachments)
		}
		if res := s.poll(); res.Checked != 0 {
			t.Errorf("after all files are in: %+v", res)
		}
	})
}

// The files sent with one ticket have a limit together, and the sync log
// names those left out.
func TestTheFilesOfADeliveryHaveALimitTogether(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSynced(t, db, nil)
		s.ft.tickets[7] = &ticketsync.LocalTicket{ID: 7, Title: "Logs", Status: "open", Priority: "medium"}
		big := make([]byte, 20_000_000)
		for id := int64(1); id <= 2; id++ {
			s.ft.attachments[id] = &ticketsync.LocalAttachment{Data: big, LocalAttachmentMeta: ticketsync.LocalAttachmentMeta{
				ID: id, Filename: "part" + itoa(int(id)) + ".zip", SizeBytes: int64(len(big)),
			}}
		}
		if _, err := s.svc.SyncTicket(t.Context(), s.conn.ID, 7); err != nil {
			t.Fatal(err)
		}
		if len(s.z.posted) != 2 {
			t.Errorf("%d requests with content, not one for each ticket", len(s.z.posted))
		}
		sent := s.z.posted[1]["article"].(map[string]any)["attachments"].([]any)
		if len(sent) != 1 {
			t.Fatalf("%d files sent", len(sent))
		}
		left := "part2.zip"
		if sent[0].(map[string]any)["filename"] == left {
			left = "part1.zip"
		}
		if rows := s.logged("attachment", "skipped"); len(rows) != 1 || !strings.Contains(rows[0], left) {
			t.Errorf("sync log %q", rows)
		}
	})
}
