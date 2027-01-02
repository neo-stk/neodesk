package mail

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/brandmail"
	"github.com/neo-stk/neodesk/neodesk-server/console/mail/message"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

func threaded() Threaded {
	return Threaded{
		To:        "anna.weber@example.org",
		Mail:      brandmail.Mail{Subject: "[#12] Printer broken", Heading: "Mara answered your ticket", Lead: "Ticket #12", ReplyTo: "support@fernhill-it.example"},
		MessageID: "<nd.dlv_0a1b2c@fernhill-it.example>", InReplyTo: "<anna-1@example.org>",
		References:    []string{"<anna-1@example.org>", "<nd.dlv_first@fernhill-it.example>"},
		AutoSubmitted: "auto-replied",
		Headers:       []message.Header{{Name: "X-NeoDesk-Ticket", Value: "12"}},
	}
}

// A mail of a conversation goes out with the Message-ID its sender chose
// and names the mails it follows, so the answer to it finds its ticket.
func TestSendThreadedPlacesTheMailInItsConversation(t *testing.T) {
	db := storetest.Migrated(t)
	storeConfig(t, db, fullConfig)
	s, transport, _ := newTestService(db, nil, Options{})
	if err := s.SendThreaded(context.Background(), threaded()); err != nil {
		t.Fatal(err)
	}
	if len(transport.sends) != 1 {
		t.Fatalf("%d mails sent", len(transport.sends))
	}
	out := transport.sends[0].mail
	if len(out.To) != 1 || out.To[0] != "anna.weber@example.org" || out.ReplyTo != "support@fernhill-it.example" ||
		out.MessageID != "<nd.dlv_0a1b2c@fernhill-it.example>" || out.Subject != "[#12] Printer broken" {
		t.Errorf("mail %+v", out)
	}
	// the message as it goes to the mail server
	built, err := message.Build(message.Mail{From: out.From, To: out.To, Subject: out.Subject, Text: out.Text, HTML: out.HTML,
		ReplyTo: out.ReplyTo, Headers: out.Headers, MessageIDDomain: out.MessageIDDomain, MessageID: out.MessageID}, message.Options{})
	if err != nil {
		t.Fatal(err)
	}
	head, _, _ := strings.Cut(string(built.Raw), "\r\n\r\n")
	head = strings.ReplaceAll(head, "\r\n ", " ")
	for _, line := range []string{
		"Message-ID: <nd.dlv_0a1b2c@fernhill-it.example>",
		"In-Reply-To: <anna-1@example.org>",
		"References: <anna-1@example.org> <nd.dlv_first@fernhill-it.example>",
		"Auto-Submitted: auto-replied",
		"X-NeoDesk-Ticket: 12",
		"Reply-To: support@fernhill-it.example",
		"Subject: [#12] Printer broken",
	} {
		if !strings.Contains(head+"\r\n", line+"\r\n") {
			t.Errorf("no header line %q in:\n%s", line, head)
		}
	}
	if built.MessageID != "<nd.dlv_0a1b2c@fernhill-it.example>" || strings.Count(head, "Message-ID:") != 1 {
		t.Errorf("Message-ID %q", built.MessageID)
	}

	// a mail a person wrote says nothing about being automatic
	plain := threaded()
	plain.AutoSubmitted = ""
	if err := s.SendThreaded(context.Background(), plain); err != nil {
		t.Fatal(err)
	}
	for _, h := range transport.sends[1].mail.Headers {
		if h.Name == "Auto-Submitted" {
			t.Errorf("a person's answer is marked %q", h.Value)
		}
	}
}

// What can't be sent is answered, so the queue tries again: the mail
// server's error, no mail server at all, and a recipient that is no
// address. A Message-ID that is none has one made.
func TestSendThreadedAnswersWhatWentWrong(t *testing.T) {
	db := storetest.Migrated(t)
	s, transport, _ := newTestService(db, nil, Options{})
	if err := s.SendThreaded(context.Background(), threaded()); !errors.Is(err, ErrNoSMTP) {
		t.Errorf("without a mail server: %v", err)
	}
	storeConfig(t, db, fullConfig)
	s.ResetTransporter()
	transport.sendErr = errors.New("connect ECONNREFUSED")
	if err := s.SendThreaded(context.Background(), threaded()); err == nil || err.Error() != "connect ECONNREFUSED" {
		t.Errorf("a refused connection: %v", err)
	}
	transport.sendErr = nil
	for _, to := range []string{"", "Anna <anna@example.org>", "a@example.org, b@example.org", "anna@example.org\r\nBcc: x@example.org"} {
		m := threaded()
		m.To = to
		if err := s.SendThreaded(context.Background(), m); err == nil {
			t.Errorf("sent to %q", to)
		}
	}
	for _, id := range []string{"", "no brackets@example.org", "<a@b>\r\nBcc: x@example.org", "<two words@example.org>"} {
		built, err := message.Build(message.Mail{From: "from@example.com", To: []string{"a@example.org"}, Subject: "x", MessageID: id}, message.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if built.MessageID == id || !strings.HasSuffix(built.MessageID, "@example.com>") {
			t.Errorf("Message-ID %q was taken as %q", id, built.MessageID)
		}
	}
}
