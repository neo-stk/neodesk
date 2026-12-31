package mailintake

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/brandmail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	consolemail "github.com/neodeskapp/neodesk/neodesk-server/console/mail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mail/message"
	"github.com/neodeskapp/neodesk/neodesk-server/console/people"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ticketsync"
)

// SinkName is the sink's name in the integrations' deliveries.
const SinkName = "mailintake"

// The mails about a ticket. Each is one delivery of the integrations'
// queue, so it is retried with the queue's backoff when the mail server
// is away:
//
//	confirm  to the sender of a mail that opened a ticket: its number
//	comment  a public comment staff wrote
//	status   the ticket's status changed
//
// The person can answer each: Reply-To is the mailbox's address, the
// subject carries the ticket's number and the mail names the
// conversation's Message-IDs.
const (
	KindConfirm = "confirm"
	KindComment = "comment"
	KindStatus  = "status"
)

// Sink returns the receiver of the ticket events that mails the person
// who wrote in. Register it with the integrations service.
func (s *Service) Sink() integrations.Sink { return &sink{s: s} }

type sink struct{ s *Service }

func (k *sink) Name() string { return SinkName }

// Gone has nothing to switch off: a mailbox is switched off by a person.
func (k *sink) Gone(context.Context, string, string) {}

func eventTicket(ev integrations.Event) int64 {
	id, _ := ev.Data["id"].(string)
	n, _ := strconv.ParseInt(id, 10, 64)
	return n
}

func text(v any) string {
	s, _ := v.(string)
	return s
}

// synced reports whether an external ticket system made the change.
func synced(ev integrations.Event) bool {
	_, yes := ticketsync.SyncOrigin(text(ev.Data["origin"]))
	return yes
}

// kindOf is the mail an event asks for, "" for none. A change a mail
// made itself is never mailed back: the person's own reply, and the
// reopening that comes with it.
func kindOf(ev integrations.Event) string {
	origin := text(ev.Data["origin"])
	_, byMail := FromMail(origin)
	switch ev.Type {
	case integrations.TicketCreated:
		if byMail {
			return KindConfirm
		}
	case integrations.TicketCommented:
		comment, _ := ev.Data["comment"].(map[string]any)
		if internal, _ := comment["internal"].(bool); byMail || comment == nil || internal || origin == "device" {
			return ""
		}
		// From an external ticket system only what is meant for the person
		// who asked, an agent's reply, and that only once (ticketsync)
		forRequester, _ := comment["for_requester"].(bool)
		mailed, _ := comment["already_mailed"].(bool)
		if synced(ev) && (!forRequester || mailed) {
			return ""
		}
		return KindComment
	case integrations.TicketChanged, integrations.TicketClosed:
		if byMail || text(ev.Data["status"]) == text(ev.Data["previous_status"]) || text(ev.Data["previous_status"]) == "" {
			return ""
		}
		changed, _ := ev.Data["changed"].([]any)
		for _, c := range changed {
			if c == "status" {
				return KindStatus
			}
		}
	}
	return ""
}

// Targets names the mailbox that mails about the event's ticket: the one
// that opened it, when it is still there.
func (k *sink) Targets(ctx context.Context, ev integrations.Event) ([]string, error) {
	kind := kindOf(ev)
	ticket := eventTicket(ev)
	if kind == "" || ticket == 0 {
		return nil, nil
	}
	mailbox, err := mailboxOfTicket(ctx, k.s.o.DB, ticket)
	if err != nil || mailbox == "" {
		return nil, err
	}
	m, err := loadMailbox(ctx, k.s.o.DB, mailbox)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if kind == KindConfirm {
		if !m.Confirm {
			return nil, nil
		}
		if place, err := placeInHour(ctx, k.s.o.DB, ticket); err != nil || place > k.s.o.PerHour.Confirmations {
			return nil, err
		}
	}
	return []string{m.ID}, nil
}

// outID is the Message-ID of a delivery's mail: the same at every
// attempt, and nothing a stranger can guess.
func outID(d *integrations.Delivery, address string) string {
	local := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' {
			return r
		}
		return -1
	}, d.ID)
	return "<nd." + local + "@" + address[strings.LastIndexByte(address, '@')+1:] + ">"
}

// Deliver sends the mail of one event.
func (k *sink) Deliver(ctx context.Context, d *integrations.Delivery, ev integrations.Event) integrations.Attempt {
	start := time.Now()
	fail := func(err string, final bool) integrations.Attempt {
		return integrations.Attempt{Err: err, Final: final, Duration: time.Since(start)}
	}
	s := k.s
	kind := kindOf(ev)
	m, err := loadMailbox(ctx, s.o.DB, d.TargetID)
	if errors.Is(err, ErrNotFound) {
		return fail("the mailbox is gone", true)
	}
	if err != nil {
		return fail("the mailbox could not be read", false)
	}
	t, err := s.o.Tickets.Find(ctx, eventTicket(ev))
	if err != nil {
		return fail("the ticket could not be read", false)
	}
	if t == nil || t.Email == "" || kind == "" {
		return fail("the ticket is gone or has no address to write to", true)
	}
	if s.o.Mail == nil {
		return fail("mail is off on this server", true)
	}
	ids, err := thread(ctx, s.o.DB, t.ID)
	if err != nil {
		return fail("the ticket's mails could not be read", false)
	}
	id := outID(d, m.Address)
	out := consolemail.Threaded{
		To: t.Email, Mail: s.mailOf(ctx, kind, m, t, ev), MessageID: id,
		Headers: []message.Header{{Name: TicketHeader, Value: itoa(t.ID)}, {Name: "X-Auto-Response-Suppress", Value: "All"}},
	}
	for _, known := range ids {
		if known != id {
			out.InReplyTo = known
			out.References = append(out.References, known)
		}
	}
	// the first mail of the conversation and its newest ones
	if n := len(out.References); n > 12 {
		out.References = append([]string{out.References[0]}, out.References[n-11:]...)
	}
	switch kind {
	case KindConfirm:
		out.AutoSubmitted = "auto-replied"
	case KindStatus:
		out.AutoSubmitted = "auto-generated"
	}
	row := &Message{ID: "out_" + d.ID, MailboxID: m.ID, Direction: Out, MessageID: id, TicketID: t.ID, Address: t.Email,
		Subject: out.Mail.Subject, Outcome: OutcomeSent, Reason: kind}
	if err := s.o.Mail.SendThreaded(ctx, out); err != nil {
		row.Outcome, row.Reason = OutcomeFailed, clip(kind+": "+oneLine(err.Error()), 300)
		s.saveOut(ctx, row)
		return fail(failure(err), errors.Is(err, consolemail.ErrNoSMTP))
	}
	s.saveOut(ctx, row)
	return integrations.Attempt{OK: true, Duration: time.Since(start)}
}

// saveOut writes the log's row of a mail sent, over the row of an
// earlier attempt.
func (s *Service) saveOut(ctx context.Context, row *Message) {
	ctx = context.WithoutCancel(ctx)
	_, _ = s.o.DB.Exec(ctx, `DELETE FROM mailintake_messages WHERE id = ?`, row.ID)
	if err := record(ctx, s.o.DB, row, s.tick()); err != nil {
		s.logError("Noting a mail of ticket #"+itoa(row.TicketID)+":", err)
	}
}

// mailOf is what a mail about a ticket says, in the console's default
// language.
func (s *Service) mailOf(ctx context.Context, kind string, m *Mailbox, t *Ticket, ev integrations.Event) brandmail.Mail {
	var translate brandmail.Translate
	lang := ""
	if s.o.Mail != nil {
		translate, lang = s.o.Mail.Translator("")
	}
	author := text(mapOf(ev.Data["comment"])["author"])
	if !synced(ev) {
		// The name an external ticket system gave is no user name here
		author = s.staffName(ctx, author)
	}
	return TicketMail(kind, translate, lang, MailFacts{
		Number: t.ID, Title: t.Title, Address: m.Address, Status: text(ev.Data["status"]),
		Author: author, Comment: text(mapOf(ev.Data["comment"])["body"]),
	})
}

// staffName is how a mail names the staff member with the user name:
// their first and last name when the account has them, else the user
// name. A person outside reads the mail, and a login name is not theirs
// to see where a name is known.
func (s *Service) staffName(ctx context.Context, username string) string {
	if username == "" {
		return username
	}
	var first, last sql.NullString
	if err := s.o.DB.QueryRow(ctx, `SELECT first_name, last_name FROM users WHERE username = ?`, username).Scan(&first, &last); err != nil {
		return username
	}
	return people.Name(first.String, last.String, username)
}

func mapOf(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

// MailFacts are what a mail about a ticket is written from.
type MailFacts struct {
	Number int64
	Title  string
	// Address is the mailbox's address, where answers go.
	Address string
	// Status is the ticket's new status (status mail).
	Status string
	// Author and Comment are the staff member's name and what they wrote
	// (comment mail).
	Author, Comment string
}

// english are the mails' texts without language files.
var english = map[string]string{
	"mailintake.mail.confirm_heading":   "We got your message",
	"mailintake.mail.confirm_lead":      "Your request is ticket #{number}. We will get back to you.",
	"mailintake.mail.comment_heading":   "{name} answered your ticket",
	"mailintake.mail.comment_lead":      "Ticket #{number}: {title}",
	"mailintake.mail.comment_quote":     "{name} wrote:",
	"mailintake.mail.status_heading":    "The status of your ticket changed",
	"mailintake.mail.status_lead":       "Ticket #{number}: {title}",
	"mailintake.mail.status_label":      "Status",
	"mailintake.mail.reply_hint":        "Reply to this mail to answer. Your reply is added to the ticket.",
	"mailintake.mail.reopen_hint":       "Reply to this mail to open the ticket again.",
	"mailintake.mail.why":               "You get this mail because you wrote to {address}.",
	"tickets.status_open":               "Open",
	"tickets.status_in_progress":        "In progress",
	"tickets.status_resolved":           "Resolved",
	"tickets.status_closed":             "Closed",
	"mailintake.mail.comment_preheader": "{name} answered ticket #{number}.",
}

// TicketMail is the mail of a kind. t gives the texts of lang; a key it
// lacks is written in English. The confirmation names the ticket's number
// and nothing from the mail it answers.
func TicketMail(kind string, t brandmail.Translate, lang string, f MailFacts) brandmail.Mail {
	say := func(key string, vars map[string]any) string {
		if t != nil {
			if v := t(key, vars); v != "" && v != key {
				return v
			}
		}
		out := english[key]
		for name, value := range vars {
			out = strings.ReplaceAll(out, "{"+name+"}", text(value))
		}
		return out
	}
	if kind == KindConfirm {
		f.Title = say("mailintake.mail.confirm_heading", nil)
	}
	vars := map[string]any{"number": itoa(f.Number), "title": f.Title, "address": f.Address, "name": f.Author}
	mail := brandmail.Mail{
		Kind: "ticket-" + kind, T: t, Lang: lang, ReplyTo: f.Address,
		Subject: SubjectTag(f.Number) + " " + f.Title,
		Why:     say("mailintake.mail.why", vars),
	}
	switch kind {
	case KindConfirm:
		mail.Heading = say("mailintake.mail.confirm_heading", vars)
		mail.Lead = say("mailintake.mail.confirm_lead", vars)
		mail.Preheader = mail.Lead
		mail.Details = []string{say("mailintake.mail.reply_hint", vars)}
	case KindComment:
		mail.Heading = say("mailintake.mail.comment_heading", vars)
		mail.Lead = say("mailintake.mail.comment_lead", vars)
		mail.QuoteLabel, mail.Quote = say("mailintake.mail.comment_quote", vars), f.Comment
		mail.Preheader = say("mailintake.mail.comment_preheader", vars)
		mail.Details = []string{say("mailintake.mail.reply_hint", vars)}
	case KindStatus:
		mail.Heading = say("mailintake.mail.status_heading", vars)
		mail.Lead = say("mailintake.mail.status_lead", vars)
		status := say("tickets.status_"+f.Status, nil)
		if status == "" {
			status = f.Status
		}
		mail.Facts = []brandmail.Fact{{Label: say("mailintake.mail.status_label", nil), Value: status}}
		mail.Preheader = mail.Facts[0].Label + ": " + status
		hint := "mailintake.mail.reply_hint"
		if f.Status == "resolved" || f.Status == "closed" {
			hint = "mailintake.mail.reopen_hint"
		}
		mail.Details = []string{say(hint, vars)}
	}
	return mail
}
