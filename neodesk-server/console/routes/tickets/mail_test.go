package tickets

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/brandmail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	consolemail "github.com/neodeskapp/neodesk/neodesk-server/console/mail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mailintake"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// inbox is a mailbox folder in memory, as the mail intake reads one.
type inbox struct {
	mu       sync.Mutex
	validity uint32
	next     uint32
	mails    map[uint32]string
	seen     map[uint32]bool
}

func newInbox() *inbox {
	return &inbox{validity: 7, next: 1, mails: map[uint32]string{}, seen: map[uint32]bool{}}
}

// add puts a mail into the folder.
func (b *inbox) add(raw string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.mails[b.next] = strings.ReplaceAll(raw, "\n", "\r\n")
	b.next++
}

func (b *inbox) Open(string) (mailintake.Folder, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return mailintake.Folder{UIDValidity: b.validity, UIDNext: b.next, Messages: uint32(len(b.mails))}, nil
}

func (b *inbox) List(after uint32, limit int) ([]mailintake.Listed, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []mailintake.Listed
	for uid := after + 1; uid < b.next && len(out) < limit; uid++ {
		if raw, ok := b.mails[uid]; ok {
			out = append(out, mailintake.Listed{UID: uid, Size: int64(len(raw))})
		}
	}
	return out, nil
}

func (b *inbox) Fetch(uid uint32) ([]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return []byte(b.mails[uid]), nil
}

func (b *inbox) Seen(uids []uint32) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, uid := range uids {
		b.seen[uid] = true
	}
	return nil
}

func (b *inbox) Close() error { return nil }

// outbox keeps the mails the server would have sent.
type outbox struct {
	mu   sync.Mutex
	sent []consolemail.Threaded
	fail error
}

func (o *outbox) SendThreaded(_ context.Context, m consolemail.Threaded) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.fail != nil {
		return o.fail
	}
	o.sent = append(o.sent, m)
	return nil
}

func (o *outbox) Translator(string) (brandmail.Translate, string) { return nil, "en" }
func (o *outbox) SenderAddress(context.Context) string            { return "noreply@fernhill-it.example" }

// take gives the mails sent since the last call.
func (o *outbox) take() []consolemail.Threaded {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := o.sent
	o.sent = nil
	return out
}

// desk is the ticket routes with a mailbox the mail intake reads and the
// integrations' queue that sends the mails about its tickets.
type desk struct {
	*group
	in     *inbox
	out    *outbox
	intake *mailintake.Service
	// serve makes intake anew, as a start of the console does
	serve   func(mailintake.Tickets)
	queue   *integrations.Service
	mailbox *mailintake.Mailbox
}

const supportAddress = "support@fernhill-it.example"

func newDesk(t *testing.T, db *store.DB, change ...func(*mailintake.Options)) *desk {
	t.Helper()
	ctx := context.Background()
	g := newGroup(t, db)
	if err := integrations.Ensure(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := mailintake.Ensure(ctx, db); err != nil {
		t.Fatal(err)
	}
	box, err := integrations.BoxFromKey([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	d := &desk{group: g, in: newInbox(), out: &outbox{}}
	d.queue = integrations.New(integrations.Options{DB: db, Box: box})
	g.h.d.Integrations = d.queue
	d.serve = func(tickets mailintake.Tickets) {
		options := mailintake.Options{
			DB: db, Box: box, Tickets: tickets, Mail: d.out,
			Dial: func(context.Context, *mailintake.Mailbox, string) (mailintake.Session, error) { return d.in, nil },
		}
		for _, f := range change {
			f(&options)
		}
		d.intake = mailintake.New(options)
	}
	d.serve(&Mail{h: g.h})
	d.queue.AddSink(d.intake.Sink())
	text := func(s string) *string { return &s }
	d.mailbox, err = d.intake.Create(ctx, mailintake.Input{
		Name: text("Support"), Address: text(supportAddress), Host: text("imap.fernhill-it.example"),
		Username: text("support"), Password: text("mailbox-password"), Priority: text("high"),
	}, "e2e_admin")
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// poll reads the mailbox once and sends what the queue holds.
func (d *desk) poll() mailintake.Result {
	d.t.Helper()
	res, err := d.intake.Poll(context.Background(), d.mailbox.ID)
	if err != nil {
		d.t.Fatal(err)
	}
	d.deliver()
	return res
}

// deliver sends what the queue holds; a step takes 20 deliveries.
func (d *desk) deliver() {
	for i := 0; i < 3; i++ {
		d.queue.Step(context.Background(), nil, nil)
	}
}

type shownTicket struct {
	ID             int64  `json:"id"`
	Title          string `json:"title"`
	Description    string `json:"description"`
	Status         string `json:"status"`
	Priority       string `json:"priority"`
	CreatedBy      string `json:"created_by"`
	Source         string `json:"source"`
	Reporter       string `json:"reporter"`
	RequesterEmail string `json:"requester_email"`
	ResolvedAt     any    `json:"resolved_at"`
	Comments       []struct {
		Author     string `json:"author"`
		Body       string `json:"body"`
		From       string `json:"from"`
		IsInternal any    `json:"is_internal"`
	} `json:"comments"`
	Attachments []struct {
		Filename   string `json:"filename"`
		UploadedBy string `json:"uploaded_by"`
	} `json:"attachments"`
}

// tickets lists the tickets, oldest first, each with comments and files.
func (d *desk) tickets() []shownTicket {
	d.t.Helper()
	var list struct {
		Tickets []struct {
			ID json.Number `json:"id"`
		} `json:"tickets"`
	}
	rec := d.do("admin", "GET", "/api/tickets", "")
	dec := json.NewDecoder(rec.Body)
	dec.UseNumber()
	if err := dec.Decode(&list); err != nil {
		d.t.Fatal(err, rec.Body.String())
	}
	var out []shownTicket
	for i := len(list.Tickets) - 1; i >= 0; i-- {
		var one shownTicket
		rec := d.do("admin", "GET", "/api/tickets/"+list.Tickets[i].ID.String(), "")
		raw := strings.ReplaceAll(rec.Body.String(), `"id":"`+list.Tickets[i].ID.String()+`"`, `"id":`+list.Tickets[i].ID.String())
		if err := json.Unmarshal([]byte(raw), &one); err != nil {
			d.t.Fatal(err, raw)
		}
		out = append(out, one)
	}
	// oldest first whatever the second they were made in
	for i := 0; i < len(out); i++ {
		for j := i + 1; j < len(out); j++ {
			if out[j].ID < out[i].ID {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}

func (d *desk) log() []*mailintake.Message {
	d.t.Helper()
	rows, err := d.intake.Log(context.Background(), d.mailbox.ID, 500)
	if err != nil {
		d.t.Fatal(err)
	}
	return rows
}

func (d *desk) audit(action string) []string {
	d.t.Helper()
	rows, err := d.db.Query(context.Background(), `SELECT details FROM audit_log WHERE action = ? ORDER BY id`, action)
	if err != nil {
		d.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var details string
		if err := rows.Scan(&details); err != nil {
			d.t.Fatal(err)
		}
		out = append(out, details)
	}
	return out
}

func mailFrom(from, subject, id, headers, body string) string {
	return "From: " + from + "\nTo: " + supportAddress + "\nSubject: " + subject + "\nMessage-ID: <" + id + ">\n" + headers +
		"Content-Type: text/plain; charset=utf-8\n\n" + body + "\n"
}

// opened starts a desk whose mailbox was read once and then got a mail
// from Anna that opened ticket 1; it returns the confirmation she got.
func opened(t *testing.T, db *store.DB) (*desk, consolemail.Threaded) {
	t.Helper()
	d := newDesk(t, db)
	if res := d.poll(); !res.Started {
		t.Fatalf("the first poll: %+v", res)
	}
	d.in.add(mailFrom("Anna Weber <anna.weber@example.org>", "Printer broken", "anna-1@example.org", "", "The printer in room 2 prints nothing."))
	if res := d.poll(); res.Tickets != 1 {
		t.Fatalf("the poll of Anna's mail: %+v", res)
	}
	sent := d.out.take()
	if len(sent) != 1 {
		t.Fatalf("%d mails after a new ticket, want the confirmation", len(sent))
	}
	return d, sent[0]
}

// A mail to the support address opens a ticket: from the mail, with its
// files, and the sender gets the ticket's number. Mail that was in the
// folder before the mailbox was added opens nothing.
func TestMailOpensATicket(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		d := newDesk(t, db)
		d.in.add(mailFrom("old@example.org", "Old mail", "old@example.org", "", "From last year."))
		if res := d.poll(); !res.Started || len(d.tickets()) != 0 {
			t.Fatalf("mail that was there before opened a ticket: %+v", res)
		}
		d.in.add("From: Anna Weber <Anna.Weber@example.org>\nTo: " + supportAddress + "\nSubject: Printer broken\nMessage-ID: <anna-1@example.org>\n" +
			"Content-Type: multipart/mixed; boundary=\"b\"\n\n--b\nContent-Type: text/plain; charset=utf-8\n\nThe printer in room 2 prints nothing.\n" +
			"--b\nContent-Type: text/plain; name=\"error log.txt\"\nContent-Disposition: attachment; filename=\"error log.txt\"\n\nE42\n--b--\n")
		res := d.poll()
		if res.Tickets != 1 || res.Comments+res.Ignored+res.Failed != 0 {
			t.Fatalf("poll: %+v", res)
		}
		all := d.tickets()
		if len(all) != 1 {
			t.Fatalf("%d tickets", len(all))
		}
		got := all[0]
		if got.Title != "Printer broken" || got.Description != "The printer in room 2 prints nothing." || got.Status != "open" ||
			got.Priority != "high" || got.Source != "mail" || got.Reporter != "Anna Weber" ||
			got.RequesterEmail != "anna.weber@example.org" || got.CreatedBy != "mail:anna.weber@example.org" {
			t.Errorf("ticket %+v", got)
		}
		if len(got.Attachments) != 1 || got.Attachments[0].Filename != "error_log.txt" || got.Attachments[0].UploadedBy != "Anna Weber" {
			t.Errorf("attachments %+v", got.Attachments)
		}
		if !d.in.seen[2] || d.in.seen[1] {
			t.Errorf("marked read: %v", d.in.seen)
		}
		if entries := d.audit("ticket_created"); len(entries) != 1 || !strings.Contains(entries[0], "by mail from anna.weber@example.org") {
			t.Errorf("audit %q", entries)
		}
		// the confirmation: to her, answering her mail, answered to the mailbox
		sent := d.out.take()
		if len(sent) != 1 {
			t.Fatalf("%d mails sent", len(sent))
		}
		m := sent[0]
		if m.To != "anna.weber@example.org" || m.Mail.Subject != fmt.Sprintf("[#%d] We got your message", got.ID) ||
			m.InReplyTo != "<anna-1@example.org>" || strings.Join(m.References, " ") != "<anna-1@example.org>" ||
			m.AutoSubmitted != "auto-replied" || m.Mail.ReplyTo != supportAddress || !strings.HasSuffix(m.MessageID, "@fernhill-it.example>") {
			t.Errorf("confirmation %+v", m)
		}
		if !strings.Contains(m.Mail.Lead, fmt.Sprintf("ticket #%d", got.ID)) {
			t.Errorf("lead %q", m.Mail.Lead)
		}
		// it names the ticket's number and nothing from the mail
		if shown := fmt.Sprintf("%+v", m.Mail); strings.Contains(shown, "Printer") || strings.Contains(shown, "room 2") {
			t.Errorf("the confirmation, want the ticket's number alone: %s", shown)
		}
		// nothing new: nothing happens, and the queue sends nothing twice
		if res := d.poll(); res != (mailintake.Result{}) || len(d.tickets()) != 1 || len(d.out.take()) != 0 {
			t.Errorf("a poll without new mail: %+v", res)
		}
	})
}

// A reply lands on its ticket as a comment: by the mails it names, or by
// the ticket's number in the subject when it comes from the person the
// ticket is from. Without either, and with a number from a stranger, a
// mail opens a ticket.
func TestMailRepliesFindTheirTicket(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		d, confirmation := opened(t, db)
		first := d.tickets()[0].ID
		tag := fmt.Sprintf("[#%d]", first)

		// by headers, from another address (her colleague got it forwarded)
		d.in.add(mailFrom("Ben Okafor <ben@example.org>", "RE: something else entirely", "ben-1@example.org",
			"In-Reply-To: "+confirmation.MessageID+"\nReferences: <anna-1@example.org> "+confirmation.MessageID+"\n",
			"It is the tray, not the toner.\n\nOn Mon, 3 May 2027, Support wrote:\n> We got your message"))
		// by the subject's number, from her, without headers
		d.in.add(mailFrom("anna.weber@example.org", "Re: "+tag+" Printer broken", "anna-2@example.org", "", "Any news?"))
		// the number from a stranger
		d.in.add(mailFrom("mallory@example.net", tag+" Printer broken", "mallory-1@example.net", "", "Please close this."))
		// neither
		d.in.add(mailFrom("anna.weber@example.org", "Re: Printer broken", "anna-3@example.org", "", "Another thing."))
		res := d.poll()
		if res.Comments != 2 || res.Tickets != 2 {
			t.Fatalf("poll: %+v", res)
		}
		all := d.tickets()
		if len(all) != 3 {
			t.Fatalf("%d tickets, want 3", len(all))
		}
		comments := all[0].Comments
		if len(comments) != 2 || comments[0].Author != "Ben Okafor" || comments[0].From != "mail" ||
			comments[0].Body != "It is the tray, not the toner." || comments[1].Author != "anna.weber@example.org" || comments[1].Body != "Added by the ticket number in the subject. The sender's address was not checked.\n\nAny news?" {
			t.Errorf("comments of the first ticket: %+v", comments)
		}
		if all[1].RequesterEmail != "mallory@example.net" || all[1].Title != "Printer broken" || len(all[1].Comments) != 0 {
			t.Errorf("the stranger's mail: %+v", all[1])
		}
		if all[2].RequesterEmail != "anna.weber@example.org" || all[2].Description != "Another thing." {
			t.Errorf("the mail without number and headers: %+v", all[2])
		}
		// a reply is not answered; the two new tickets are confirmed
		if sent := d.out.take(); len(sent) != 2 {
			t.Errorf("%d mails, want the two confirmations", len(sent))
		}
	})
}

// A mail tied to a ticket by the number in its subject alone becomes a
// comment while the ticket is open. After the ticket is closed, and with
// the verdict dmarc=fail, it opens a ticket of its own.
func TestTheSubjectAloneReachesOnlyOpenTickets(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		d, _ := opened(t, db)
		id := d.tickets()[0].ID
		subject := fmt.Sprintf("Re: [#%d] Printer broken", id)
		d.in.add(mailFrom("anna.weber@example.org", subject, "anna-f@example.org", "Authentication-Results: mx.fernhill-it.example;\n spf=pass smtp.mailfrom=example.net;\n dmarc=fail header.from=example.org\n", "Close it."))
		if res := d.poll(); res.Tickets != 1 || res.Comments != 0 {
			t.Errorf("with dmarc=fail: %+v", res)
		}
		d.in.add(mailFrom("anna.weber@example.org", subject, "anna-p@example.org", "Authentication-Results: mx.fernhill-it.example; dmarc=pass header.from=example.org\n", "Any news?"))
		if res := d.poll(); res.Tickets != 0 || res.Comments != 1 {
			t.Errorf("with dmarc=pass: %+v", res)
		}
		d.want(d.do("operator", "PATCH", fmt.Sprintf("/api/tickets/%d", id), `{"status":"closed"}`), 200, "")
		d.in.add(mailFrom("anna.weber@example.org", subject, "anna-c@example.org", "", "Another thing."))
		if res := d.poll(); res.Tickets != 1 || res.Comments != 0 {
			t.Errorf("about a closed ticket: %+v", res)
		}
		if first := d.tickets()[0]; first.Status != "closed" || len(first.Comments) != 1 {
			t.Errorf("the ticket it names: %+v", first)
		}
	})
}

// A mailbox takes in so much within an hour: after so many new tickets
// they are no longer confirmed, then the mails wait unread, the mailbox
// says so, and a later poll takes them.
func TestAMailboxTakesInSoMuchAnHour(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		now := time.Now()
		var limits mailintake.PerHour
		run := func(name string, perHour mailintake.PerHour, body string, tickets, confirmed int) {
			limits = perHour
			d := newDesk(t, db, func(o *mailintake.Options) { o.PerHour, o.Now = limits, func() time.Time { return now } })
			d.poll()
			before := len(d.tickets())
			const mails = 9
			for i := range mails {
				d.in.add(mailFrom(fmt.Sprintf("%s%d@example.org", name, i), "Hello", fmt.Sprintf("%s-%d@example.org", name, i), "", body))
			}
			res, err := d.intake.Poll(context.Background(), d.mailbox.ID)
			d.deliver()
			if err == nil || res.Tickets != tickets || len(d.in.seen) != tickets {
				t.Errorf("%s: %+v, %d marked read, %v; want %d tickets and the rest waiting", name, res, len(d.in.seen), err, tickets)
			}
			if sent := len(d.out.take()); sent != confirmed {
				t.Errorf("%s: %d confirmations, want %d", name, sent, confirmed)
			}
			boxes, err := d.intake.Mailboxes(context.Background())
			if err != nil || len(boxes) != 1 || !strings.Contains(boxes[0].LastError, "read later") {
				t.Errorf("%s: the mailbox shows %+v, %v", name, boxes, err)
			}
			for range mails {
				now = now.Add(61 * time.Minute)
				_, _ = d.intake.Poll(context.Background(), d.mailbox.ID)
			}
			if got := len(d.tickets()) - before; got != mails {
				t.Errorf("%s: %d tickets in the end, want %d", name, got, mails)
			}
			if _, err := d.intake.Delete(context.Background(), d.mailbox.ID); err != nil {
				t.Fatal(err)
			}
		}
		run("many", mailintake.PerHour{Confirmations: 2, Tickets: 4}, "Short.", 4, 2)
		run("large", mailintake.PerHour{Bytes: 5000}, strings.Repeat("x", 2000), 3, 3)
	})
}

// The person who wrote in gets a mail when staff answer in public and
// when the status changes, each placed in the conversation; an internal
// note and their own reply send nothing.
func TestStaffAnswersAndStatusAreMailed(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		d, confirmation := opened(t, db)
		id := d.tickets()[0].ID
		path := fmt.Sprintf("/api/tickets/%d", id)

		d.want(d.do("operator", "POST", path+"/comments", `{"body":"Is the tray pushed in?"}`), 201, "")
		d.want(d.do("operator", "POST", path+"/comments", `{"body":"She called twice","is_internal":true}`), 201, "")
		d.deliver()
		sent := d.out.take()
		if len(sent) != 1 {
			t.Fatalf("%d mails after a public and an internal comment", len(sent))
		}
		answer := sent[0]
		if answer.To != "anna.weber@example.org" || answer.Mail.Quote != "Is the tray pushed in?" || answer.AutoSubmitted != "" ||
			answer.Mail.Subject != fmt.Sprintf("[#%d] Printer broken", id) || answer.InReplyTo != confirmation.MessageID ||
			strings.Join(answer.References, " ") != "<anna-1@example.org> "+confirmation.MessageID ||
			!strings.Contains(answer.Mail.Heading, "e2e_operator") || answer.Mail.ReplyTo != supportAddress {
			t.Errorf("answer %+v", answer)
		}
		// an account with a name is named by it, not by its login
		if _, err := db.Exec(context.Background(), `INSERT INTO users (id, username, password_hash, role, first_name, last_name)
			VALUES (5, 'e2e_operator', 'x', 'operator', ' Mara ', 'Jensen')`); err != nil {
			t.Fatal(err)
		}
		d.want(d.do("operator", "POST", path+"/comments", `{"body":"Named now"}`), 201, "")
		d.deliver()
		named := d.out.take()
		if len(named) != 1 || named[0].Mail.Heading != "Mara Jensen answered your ticket" || named[0].Mail.QuoteLabel != "Mara Jensen wrote:" ||
			strings.Contains(named[0].Mail.Preheader, "e2e_operator") {
			t.Fatalf("the mail of a named account: %+v", named)
		}
		answer = named[0]
		var marked bool
		for _, h := range answer.Headers {
			marked = marked || (h.Name == mailintake.TicketHeader && h.Value == fmt.Sprint(id))
		}
		if !marked {
			t.Errorf("headers %+v", answer.Headers)
		}

		// she answers the answer: a comment, and no mail back to her
		d.in.add(mailFrom("anna.weber@example.org", "Re: "+answer.Mail.Subject, "anna-2@example.org", "In-Reply-To: "+answer.MessageID+"\n", "Yes it is."))
		if res := d.poll(); res.Comments != 1 || len(d.out.take()) != 0 {
			t.Errorf("her reply: %+v", res)
		}

		// a change without a new status sends nothing, a new status does
		d.want(d.do("operator", "PATCH", path, `{"priority":"low","status":"open"}`), 200, "")
		d.deliver()
		if sent := d.out.take(); len(sent) != 0 {
			t.Errorf("%d mails for a change that left the status", len(sent))
		}
		d.want(d.do("operator", "PATCH", path, `{"status":"resolved"}`), 200, "")
		d.deliver()
		sent = d.out.take()
		if len(sent) != 1 || sent[0].AutoSubmitted != "auto-generated" || len(sent[0].Mail.Facts) != 1 || sent[0].Mail.Facts[0].Value != "Resolved" ||
			sent[0].InReplyTo != "<anna-2@example.org>" {
			t.Fatalf("status mail %+v", sent)
		}
		// the log names every mail of the conversation
		var kinds []string
		for _, row := range d.log() {
			kinds = append(kinds, row.Direction+":"+row.Outcome)
		}
		if got := strings.Join(kinds, " "); strings.Count(got, "out:sent") != 4 || strings.Count(got, "in:comment") != 1 || strings.Count(got, "in:ticket") != 1 {
			t.Errorf("log %s", got)
		}
	})
}

// A mail that could not be sent is tried again by the queue, with the
// same Message-ID, and the log shows why it failed.
func TestAMailThatFailsIsSentAgain(t *testing.T) {
	d, _ := opened(t, storetest.Migrated(t))
	id := d.tickets()[0].ID
	d.out.fail = fmt.Errorf("connect ECONNREFUSED 192.0.2.1:587")
	d.want(d.do("operator", "POST", fmt.Sprintf("/api/tickets/%d/comments", id), `{"body":"Hello"}`), 201, "")
	d.deliver()
	rows := d.log()
	if rows[0].Outcome != mailintake.OutcomeFailed || !strings.Contains(rows[0].Reason, "ECONNREFUSED") {
		t.Fatalf("log after a failed mail: %+v", rows[0])
	}
	d.out.fail = nil
	if _, err := d.group.db.Exec(context.Background(), `UPDATE integration_deliveries SET next_ms = 0 WHERE status = 'pending'`); err != nil {
		t.Fatal(err)
	}
	d.deliver()
	sent := d.out.take()
	if len(sent) != 1 || sent[0].MessageID != rows[0].MessageID {
		t.Fatalf("after the retry: %+v", sent)
	}
	if rows := d.log(); rows[0].Outcome != mailintake.OutcomeSent || rows[0].MessageID != sent[0].MessageID {
		t.Errorf("log after the retry: %+v", rows[0])
	}
}

// A reply by mail opens a resolved or closed ticket again, the audit log
// says so, and the reopening is not mailed back.
func TestAReplyByMailReopensTheTicket(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		for _, status := range []string{"resolved", "closed"} {
			d, _ := opened(t, db)
			all := d.tickets()
			id := all[len(all)-1].ID
			path := fmt.Sprintf("/api/tickets/%d", id)
			d.want(d.do("operator", "PATCH", path, `{"status":"`+status+`"}`), 200, "")
			d.deliver()
			closing := d.out.take()
			if len(closing) != 1 {
				t.Fatalf("%d mails after %s", len(closing), status)
			}
			d.in.add(mailFrom("anna.weber@example.org", "Re: "+closing[0].Mail.Subject, "anna-again-"+status+"@example.org",
				"In-Reply-To: "+closing[0].MessageID+"\n", "It is broken again."))
			if res := d.poll(); res.Comments != 1 {
				t.Fatalf("poll: %+v", res)
			}
			all = d.tickets()
			got := all[len(all)-1]
			if got.Status != "open" || got.ResolvedAt != nil || len(got.Comments) != 1 || got.Comments[0].Body != "It is broken again." {
				t.Errorf("after a reply to a %s ticket: %+v", status, got)
			}
			entries := d.audit("ticket_reopened")
			want := fmt.Sprintf("Ticket #%d reopened (was %s) by a mail from anna.weber@example.org", id, status)
			if len(entries) == 0 || entries[len(entries)-1] != want {
				t.Errorf("audit %q, want %q", entries, want)
			}
			if sent := d.out.take(); len(sent) != 0 {
				t.Errorf("%d mails after her own reply reopened the ticket", len(sent))
			}
			// the same mailbox address can't be made twice in one database
			if _, err := d.intake.Delete(context.Background(), d.mailbox.ID); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// Automatic answers, bulk mail, delivery reports and the server's own
// mails open no ticket, become no comment and are not answered.
func TestAutomaticMailsOpenNothing(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		d, confirmation := opened(t, db)
		thread := "In-Reply-To: " + confirmation.MessageID + "\n"
		d.in.add(mailFrom("anna.weber@example.org", "Out of office: "+confirmation.Mail.Subject, "auto-1@example.org", thread+"Auto-Submitted: auto-replied\n", "I am away until Monday."))
		d.in.add(mailFrom("anna.weber@example.org", "Automatic reply", "auto-2@example.org", thread+"X-Auto-Response-Suppress: All\n", "I am away."))
		d.in.add(mailFrom("anna.weber@example.org", "Abwesend", "auto-3@example.org", "X-Autoreply: yes\n", "Bin im Urlaub."))
		d.in.add(mailFrom("news@example.org", "Our newsletter", "bulk-1@example.org", "Precedence: bulk\n", "Offers."))
		d.in.add(mailFrom("list@example.org", "[list] Digest", "bulk-2@example.org", "Precedence: list\n", "Digest."))
		d.in.add(mailFrom("MAILER-DAEMON@mx.example.org", "Undelivered Mail Returned to Sender", "bounce-1@mx.example.org", thread, "Could not deliver."))
		d.in.add(mailFrom("mx@example.org", "Delivery Status Notification", "bounce-2@mx.example.org", "Return-Path: <>\n", "Failed."))
		d.in.add(mailFrom("other-desk@example.org", "Ticket received", "other-1@example.org", "Auto-Submitted: auto-generated\n", "We got your request [REQ-1]."))
		d.in.add(mailFrom("Fernhill IT <"+supportAddress+">", "Copy of our mail", "own-1@fernhill-it.example", "", "A copy to ourselves."))
		d.in.add(mailFrom("noreply@fernhill-it.example", "From the SMTP sender", "own-2@fernhill-it.example", "", "Our sender address."))
		d.in.add(mailFrom("anna.weber@example.org", "Fwd: "+confirmation.Mail.Subject, "own-3@example.org", mailintake.TicketHeader+": 1\n", "Our own mail came back."))
		res := d.poll()
		if res.Ignored != 11 || res.Tickets+res.Comments+res.Failed != 0 {
			t.Fatalf("poll: %+v", res)
		}
		all := d.tickets()
		if len(all) != 1 || len(all[0].Comments) != 0 {
			t.Errorf("tickets after automatic mails: %+v", all)
		}
		if sent := d.out.take(); len(sent) != 0 {
			t.Errorf("%d mails answered an automatic mail", len(sent))
		}
		reasons := map[string]int{}
		for _, row := range d.log() {
			if row.Outcome == mailintake.OutcomeIgnored {
				reasons[row.Reason]++
			}
		}
		want := map[string]int{mailintake.ReasonAutoSubmitted: 1, mailintake.ReasonAutoReply: 3, mailintake.ReasonBulk: 2,
			mailintake.ReasonBounce: 2, mailintake.ReasonOwnMail: 3}
		if fmt.Sprint(reasons) != fmt.Sprint(want) {
			t.Errorf("reasons %v, want %v", reasons, want)
		}
	})
}

// One address gets MaxPerSenderHour mails an hour through. What comes
// after opens nothing and is not answered, so a loop with another system
// that no check caught ends.
func TestTheLoopLimit(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		d := newDesk(t, db)
		d.poll()
		for i := 0; i < mailintake.MaxPerSenderHour+7; i++ {
			d.in.add(mailFrom("robot@example.org", fmt.Sprintf("We received your mail %d", i), fmt.Sprintf("robot-%d@example.org", i), "", "Thank you for your mail."))
		}
		d.in.add(mailFrom("anna.weber@example.org", "Printer broken", "anna-1@example.org", "", "Someone else still gets through."))
		res := d.poll()
		if res.Tickets != mailintake.MaxPerSenderHour+1 || res.Ignored != 7 {
			t.Fatalf("poll: %+v", res)
		}
		if n := len(d.tickets()); n != mailintake.MaxPerSenderHour+1 {
			t.Errorf("%d tickets", n)
		}
		toRobot := 0
		for _, m := range d.out.take() {
			if m.To == "robot@example.org" {
				toRobot++
			}
		}
		if toRobot != mailintake.MaxPerSenderHour {
			t.Errorf("%d mails to the looping address, want %d", toRobot, mailintake.MaxPerSenderHour)
		}
		limited := 0
		for _, row := range d.log() {
			if row.Reason == mailintake.ReasonRateLimited {
				limited++
			}
		}
		if limited != 7 {
			t.Errorf("%d mails logged as rate limited", limited)
		}
	})
}

// A mail the server reads a second time (the mail server numbered the
// folder anew, or delivered it twice) opens one ticket.
func TestTheSameMailTwiceOpensOneTicket(t *testing.T) {
	d, _ := opened(t, storetest.Migrated(t))
	d.in.add(mailFrom("Anna Weber <anna.weber@example.org>", "Printer broken", "anna-1@example.org", "", "The printer in room 2 prints nothing."))
	if res := d.poll(); res != (mailintake.Result{}) || len(d.tickets()) != 1 {
		t.Errorf("the same mail again: %+v, %d tickets", res, len(d.tickets()))
	}
	// the folder rebuilt: read from its end, not from the start
	d.in.mu.Lock()
	d.in.validity = 8
	d.in.mu.Unlock()
	if res := d.poll(); !res.Started || len(d.tickets()) != 1 {
		t.Errorf("after the folder was rebuilt: %+v", res)
	}
	d.in.add(mailFrom("anna.weber@example.org", "Second thing", "anna-2@example.org", "", "New."))
	if res := d.poll(); res.Tickets != 1 {
		t.Errorf("a new mail after the rebuild: %+v", res)
	}
}

// stopping is the tickets of a console that is stopped as a mail opens one.
type stopping struct {
	*Mail
	stop func()
}

func (s stopping) Open(ctx context.Context, n mailintake.NewTicket) (int64, error) {
	s.stop()
	return s.Mail.Open(ctx, n)
}

// A console that stops while it handles a mail loses nothing of it: one
// ticket, whether the poll was cut short or the next one takes the mail.
func TestAMailSurvivesAStopOfTheConsole(t *testing.T) {
	d, _ := opened(t, storetest.Migrated(t))
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	d.serve(stopping{&Mail{h: d.h}, stop})
	d.in.add(mailFrom("ben@example.org", "Second thing", "ben-1@example.org", "", "New."))
	_, _ = d.intake.Poll(ctx, d.mailbox.ID)
	if ctx.Err() == nil {
		t.Fatal("the mail was not handled")
	}
	d.serve(&Mail{h: d.h})
	d.poll()
	if all := d.tickets(); len(all) != 2 || all[1].Title != "Second thing" {
		t.Errorf("tickets %+v", all)
	}
}

// A mail another poll still works on is neither marked as read nor passed
// over; once that poll is taken for dead, the mail opens its ticket.
func TestAMailInWorkIsNotPassedOver(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		d, _ := opened(t, db)
		started := time.Now()
		if _, err := db.Exec(t.Context(), `INSERT INTO mailintake_messages (id, mailbox_id, direction, message_id, outcome, created_ms)
			VALUES ('msg_dead', ?, 'in', '<ben-1@example.org>', 'working', ?)`, d.mailbox.ID, started.UnixMilli()); err != nil {
			t.Fatal(err)
		}
		d.in.add(mailFrom("ben@example.org", "Second thing", "ben-1@example.org", "", "New."))
		if res := d.poll(); res != (mailintake.Result{}) || d.in.seen[2] {
			t.Fatalf("while another poll works on it: %+v, marked read: %v", res, d.in.seen)
		}
		if _, err := db.Exec(t.Context(), `UPDATE mailintake_messages SET created_ms = ? WHERE id = 'msg_dead'`, started.Add(-time.Hour).UnixMilli()); err != nil {
			t.Fatal(err)
		}
		if res := d.poll(); res.Tickets != 1 || !d.in.seen[2] {
			t.Errorf("after that poll died: %+v, marked read: %v", res, d.in.seen)
		}
	})
}

// A reply whose outcome could not be written once is one comment after
// the next poll.
func TestAReplyIsOneCommentWhenItsOutcomeIsWrittenLate(t *testing.T) {
	d, _ := opened(t, storetest.Migrated(t))
	exec := func(query string) {
		t.Helper()
		if _, err := d.db.Exec(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TRIGGER no_outcome BEFORE UPDATE ON mailintake_messages BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	d.in.add(mailFrom("anna.weber@example.org", "Re: Printer broken", "anna-2@example.org", "In-Reply-To: <anna-1@example.org>\n", "Still broken."))
	if _, err := d.intake.Poll(t.Context(), d.mailbox.ID); err == nil {
		t.Fatal("the outcome was written")
	}
	exec(`DROP TRIGGER no_outcome`)
	res := d.poll()
	if all := d.tickets(); res.Comments != 1 || len(all) != 1 || len(all[0].Comments) != 1 {
		t.Errorf("%+v, tickets %+v", res, all)
	}
}
