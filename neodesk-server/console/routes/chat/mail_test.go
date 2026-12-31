package chat

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/brandmail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/chatstore"
	"github.com/neodeskapp/neodesk/neodesk-server/console/i18n"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/people"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
)

type sentMails struct{ list []mail.Email }

func (s *sentMails) SendEmail(_ context.Context, m mail.Email) (bool, error) {
	s.list = append(s.list, m)
	return true, nil
}
func (s *sentMails) GetPanelBaseURL() string { return "https://console.example" }

// texts are the console's languages, as the server loads them.
func texts(t *testing.T) *i18n.Bundle {
	t.Helper()
	b := i18n.New("../../static/files/lang", "en")
	b.Load()
	if got := b.Translate("de", "mail.chat.subject", nil); got == "mail.chat.subject" {
		t.Fatalf("no text for the mail: %q", got)
	}
	return b
}

// TestWaitMail: a person who waited longer than the set minutes gets the
// console a mail: to whoever has the conversation, else to those who may
// assign it and see the computer, with chat mails on. It quotes the start
// of the message unless that is off, links to the conversation, and goes
// once per wait. 0 minutes sends nothing.
func TestWaitMail(t *testing.T) {
	// Times are in the server's zone when the account has none
	t.Cleanup(serverzone.Swap(time.UTC))
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		if err := chatstore.Ensure(ctx, db); err != nil {
			t.Fatal(err)
		}
		scope := realScope(t, db)
		for name, email := range map[string]string{"anna": "anna@example.test", "ben": "ben@example.test", "cleo": "cleo@example.test", "admin": "admin@example.test"} {
			if _, err := db.Exec(ctx, `UPDATE users SET email = ? WHERE username = ?`, email, name); err != nil {
				t.Fatal(err)
			}
		}
		now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
		clock := now.Add(-20 * time.Minute)
		st := chatstore.New(db, func() time.Time { return clock })
		// anna (operator) and admin may assign and see dev1; ben sees dev2
		// only; cleo is a viewer, who may not assign
		hub := NewHub(HubOptions{Store: st, Scope: scope, Holds: func(_ context.Context, role, p string) (bool, error) {
			return p != permAssign || role != "viewer", nil
		}})
		if err := st.SetSetting(ctx, "account:1", "1,0,0"); err != nil { // admin: no chat mails
			t.Fatal(err)
		}
		long := "My printer stopped printing this morning and now it blinks red and orange and shows error E-42 forever"
		if _, err := st.Post(ctx, chatstore.Message{ConversationID: "dev1", From: chatstore.Device("dev1", "reception-01"), Text: long}, nil); err != nil {
			t.Fatal(err)
		}
		sent := &sentMails{}
		if err := hub.mailWaiting(ctx, sent, "NeoDesk", texts(t), now.Add(-10*time.Minute)); err != nil || len(sent.list) != 0 {
			t.Fatalf("after 10 minutes: %d mails, %v", len(sent.list), err)
		}
		if err := hub.mailWaiting(ctx, sent, "NeoDesk", texts(t), now); err != nil {
			t.Fatal(err)
		}
		if len(sent.list) != 1 {
			t.Fatalf("after 20 minutes: %d mails", len(sent.list))
		}
		m := sent.list[0]
		built := brandmail.Render(m.Mail, brandmail.Branding{Server: "NeoDesk"}, "https://console.example/mail/unsubscribe?t=x")
		if m.Mail.Unsubscribe != mail.NotifyChat || !m.Mail.Automatic || !strings.Contains(built.Text, "https://console.example/mail/unsubscribe?t=x") {
			t.Errorf("the mail can't be turned off from itself: %+v", m.Mail)
		}
		if strings.Join(m.To, ",") != "anna@example.test" {
			t.Errorf("to %v, want anna only (admin has chat mails off, ben doesn't see dev1, cleo may not assign)", m.To)
		}
		if m.Mail.Subject != "dev1 is waiting for an answer in the chat" || !strings.Contains(built.Text, "since 25 Nov 2026, 09:40 UTC") ||
			!strings.Contains(built.Text, "My printer stopped printing this morning and now it blinks red and orange and sh…") ||
			strings.Contains(built.Text, "E-42") || !strings.Contains(built.Text, "https://console.example/chat?c=dev1") {
			t.Errorf("mail: %s\n%s", m.Mail.Subject, built.Text)
		}
		if err := hub.mailWaiting(ctx, sent, "NeoDesk", texts(t), now.Add(time.Hour)); err != nil || len(sent.list) != 1 {
			t.Errorf("a second mail for the same wait: %d, %v", len(sent.list), err)
		}

		// An answer ends the wait; the next wait goes to the assignee, without the quote
		if _, err := st.Assign(ctx, "dev1", 6); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Post(ctx, chatstore.Message{ConversationID: "dev1", From: chatstore.User(5, "anna"), Text: "on it"}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Post(ctx, chatstore.Message{ConversationID: "dev1", From: chatstore.Device("dev1", "reception-01"), Text: "still broken"}, nil); err != nil {
			t.Fatal(err)
		}
		if err := st.SetSetting(ctx, settingMailPreview, "0"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, `INSERT INTO user_peer_grants (user_id, peer_id) VALUES (6, 'dev1')`); err != nil {
			t.Fatal(err)
		}
		if err := hub.mailWaiting(ctx, sent, "NeoDesk", texts(t), now); err != nil || len(sent.list) != 2 {
			t.Fatalf("the second wait: %d mails, %v", len(sent.list), err)
		}
		m = sent.list[1]
		if strings.Join(m.To, ",") != "ben@example.test" || m.Mail.Quote != "" {
			t.Errorf("second mail to %v: %+v", m.To, m.Mail)
		}

		// A disabled account gets no mail: the conversation it has counts
		// as nobody's
		if _, err := db.Exec(ctx, `UPDATE users SET disabled = `+db.Pick("1", "TRUE")+` WHERE username = 'ben'`); err != nil {
			t.Fatal(err)
		}
		if to, err := hub.waitRecipients(ctx, chatstore.Conversation{ID: "dev1", AssigneeID: 6}); err != nil || len(to) != 1 || to[0].Username != "anna" {
			t.Errorf("a disabled assignee: mail to %+v, %v; want anna", to, err)
		}

		if err := st.SetSetting(ctx, settingMailAfter, "0"); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Post(ctx, chatstore.Message{ConversationID: "dev1", From: chatstore.User(6, "ben"), Text: "ok"}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Post(ctx, chatstore.Message{ConversationID: "dev1", From: chatstore.Device("dev1", "reception-01"), Text: "again"}, nil); err != nil {
			t.Fatal(err)
		}
		if err := hub.mailWaiting(ctx, sent, "NeoDesk", texts(t), now.Add(time.Hour)); err != nil || len(sent.list) != 2 {
			t.Errorf("with the mail off: %d mails, %v", len(sent.list), err)
		}
	})
}

// TestWaitMailSpeaksTheRecipientsLanguage: each recipient gets the mail in
// the language of the account (A242, the lead's call on question 1); an
// account without a language, or with one the console doesn't have, gets
// English.
func TestWaitMailSpeaksTheRecipientsLanguage(t *testing.T) {
	// Times are in the server's zone when the account has none
	t.Cleanup(serverzone.Swap(time.UTC))
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		if err := chatstore.Ensure(ctx, db); err != nil {
			t.Fatal(err)
		}
		scope := realScope(t, db)
		for name, lang := range map[string]string{"anna": "de", "admin": "xx"} {
			if _, err := db.Exec(ctx, `UPDATE users SET email = ?, preferred_language = ? WHERE username = ?`, name+"@example.test", lang, name); err != nil {
				t.Fatal(err)
			}
		}
		now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
		clock := now.Add(-20 * time.Minute)
		st := chatstore.New(db, func() time.Time { return clock })
		hub := NewHub(HubOptions{Store: st, Scope: scope, Holds: func(_ context.Context, role, p string) (bool, error) {
			return p != permAssign || role != "viewer", nil
		}})
		if _, err := st.Post(ctx, chatstore.Message{ConversationID: "dev1", From: chatstore.Device("dev1", "reception-01"), Text: "Der Drucker blinkt"}, nil); err != nil {
			t.Fatal(err)
		}
		sent := &sentMails{}
		if err := hub.mailWaiting(ctx, sent, "NeoDesk", texts(t), now); err != nil {
			t.Fatal(err)
		}
		byTo := map[string]string{}
		for _, m := range sent.list {
			b := brandmail.Render(m.Mail, brandmail.Branding{Server: "NeoDesk"}, "")
			byTo[strings.Join(m.To, ",")] = b.Subject + "\n" + b.Text + "\n" + b.HTML
		}
		if len(sent.list) != 2 {
			t.Fatalf("%d mails, want one per language: %q", len(sent.list), byTo)
		}
		de := byTo["anna@example.test"]
		for _, want := range []string{"dev1 wartet im Chat auf eine Antwort", "seit 25.11.2026, 09:40 UTC", "Der Drucker blinkt", "https://console.example/chat?c=dev1"} {
			if !strings.Contains(de, want) {
				t.Errorf("anna's mail has no %q:\n%s", want, de)
			}
		}
		en := byTo["admin@example.test"]
		for _, want := range []string{"dev1 is waiting for an answer in the chat", "since 25 Nov 2026, 09:40 UTC", "Der Drucker blinkt"} {
			if !strings.Contains(en, want) {
				t.Errorf("admin's mail has no %q:\n%s", want, en)
			}
		}
		// Each mail says its language, and the quote is labelled in it
		for _, m := range sent.list {
			lang, label := "en", "They wrote:"
			if strings.Join(m.To, ",") == "anna@example.test" {
				lang, label = "de", "Die Nachricht:"
			}
			b := brandmail.Render(m.Mail, brandmail.Branding{Server: "NeoDesk"}, "")
			if b.Lang != lang || !strings.Contains(b.HTML, `<html lang="`+lang+`" dir="ltr"`) {
				t.Errorf("%v: Lang %q, page starts %.100q", m.To, b.Lang, b.HTML)
			}
			if !strings.Contains(b.HTML, label+"</p><blockquote") {
				t.Errorf("%v: the quote is not labelled %q", m.To, label)
			}
		}
	})
}

// TestWaitMailIsBranded: the mail comes in the server's branded layout,
// as the invite does: its name or logo, its accent colour on the one
// button and on the quote, and a footer that says why the mail came and
// where to turn it off.
func TestWaitMailIsBranded(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		if err := chatstore.Ensure(ctx, db); err != nil {
			t.Fatal(err)
		}
		scope := realScope(t, db)
		if _, err := db.Exec(ctx, `UPDATE users SET email = 'anna@example.test' WHERE username = 'anna'`); err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
		clock := now.Add(-20 * time.Minute)
		st := chatstore.New(db, func() time.Time { return clock })
		hub := NewHub(HubOptions{Store: st, Scope: scope, Holds: func(_ context.Context, role, p string) (bool, error) {
			return p != permAssign || role != "viewer", nil
		}})
		if _, err := st.Post(ctx, chatstore.Message{ConversationID: "dev1", From: chatstore.Device("dev1", "reception-01"), Text: "The printer blinks"}, nil); err != nil {
			t.Fatal(err)
		}
		sent := &sentMails{}
		if err := hub.mailWaiting(ctx, sent, "Acme Desk", texts(t), now); err != nil || len(sent.list) == 0 {
			t.Fatalf("%d mails, %v", len(sent.list), err)
		}
		built := brandmail.Render(sent.list[0].Mail, brandmail.Branding{Server: "Acme Desk", Accent: "#ff0000"}, "")
		light, _ := brandmail.Palettes("#ff0000")
		for _, want := range []string{`role="presentation"`, `>Acme Desk</td>`, `bgcolor="` + light.Button + `"`, `href="https://console.example/chat?c=dev1"`,
			`border-left: 3px solid ` + light.Button + `;`, "The printer blinks", "Chat notifications"} {
			if !strings.Contains(built.HTML, want) {
				t.Errorf("the mail has no %s", want)
			}
		}
		if built.Subject != "dev1 is waiting for an answer in the chat" || !strings.Contains(built.Text, "Chat notifications") {
			t.Errorf("subject %q, text %q", built.Subject, built.Text)
		}
	})
}

// refusingMails is a mail server that refuses every mail.
type refusingMails struct{ tried int }

func (r *refusingMails) SendEmail(context.Context, mail.Email) (bool, error) {
	r.tried++
	return false, errors.New("the mail server refuses the mail")
}
func (r *refusingMails) GetPanelBaseURL() string { return "https://console.example" }

// TestWaitingReachesTheChannelsWhenTheMailFails: the hook the notification
// channels hang on hears of a person who waits also while the mail server
// refuses the mail about it.
func TestWaitingReachesTheChannelsWhenTheMailFails(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		if err := chatstore.Ensure(ctx, db); err != nil {
			t.Fatal(err)
		}
		scope := realScope(t, db)
		if _, err := db.Exec(ctx, `UPDATE users SET email = ? WHERE username = ?`, "anna@example.test", "anna"); err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
		clock := now.Add(-20 * time.Minute)
		st := chatstore.New(db, func() time.Time { return clock })
		hub := NewHub(HubOptions{Store: st, Scope: scope, Holds: func(context.Context, string, string) (bool, error) { return true, nil }})
		if _, err := st.Post(ctx, chatstore.Message{ConversationID: "dev1", From: chatstore.Device("dev1", "reception-01"), Text: "The printer blinks red"}, nil); err != nil {
			t.Fatal(err)
		}
		var heard []string
		hub.onWaiting.Store(&waitingHook{fn: func(_ context.Context, c chatstore.Conversation, preview string) {
			heard = append(heard, c.ID+": "+preview)
		}})
		mails := &refusingMails{}
		err := hub.mailWaiting(ctx, mails, "NeoDesk", texts(t), now)
		if err == nil || mails.tried == 0 {
			t.Fatalf("the mail should have been tried and refused: %v, %d tries", err, mails.tried)
		}
		if len(heard) != 1 || heard[0] != "dev1: The printer blinks red" {
			t.Errorf("the channels heard %q", heard)
		}
	})
}

// The waiting mail gives its time in the recipient's Formats and Clock:
// en-US on a 12-hour clock reads "Nov 25, 2026, 9:40 AM UTC", not the
// English default "25 Nov 2026, 09:40 UTC".
func TestWaitMailFollowsTheRecipientsFormats(t *testing.T) {
	t.Cleanup(serverzone.Swap(time.UTC))
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		if err := chatstore.Ensure(ctx, db); err != nil {
			t.Fatal(err)
		}
		scope := realScope(t, db)
		if _, err := db.Exec(ctx, `UPDATE users SET email = 'admin@example.test', preferred_language = 'en' WHERE username = 'admin'`); err != nil {
			t.Fatal(err)
		}
		var id int64
		if err := db.QueryRow(ctx, `SELECT id FROM users WHERE username = 'admin'`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		if err := people.Ensure(ctx, db); err != nil {
			t.Fatal(err)
		}
		if err := people.SetFormats(ctx, db, id, "en-US"); err != nil {
			t.Fatal(err)
		}
		if err := people.SetClock(ctx, db, id, "12h"); err != nil {
			t.Fatal(err)
		}
		now := time.Date(2026, 11, 25, 10, 0, 0, 0, time.UTC)
		clock := now.Add(-20 * time.Minute)
		st := chatstore.New(db, func() time.Time { return clock })
		hub := NewHub(HubOptions{Store: st, Scope: scope, Holds: func(context.Context, string, string) (bool, error) { return true, nil }})
		if _, err := st.Post(ctx, chatstore.Message{ConversationID: "dev1", From: chatstore.Device("dev1", "reception-01"), Text: "Hello"}, nil); err != nil {
			t.Fatal(err)
		}
		sent := &sentMails{}
		if err := hub.mailWaiting(ctx, sent, "NeoDesk", texts(t), now); err != nil {
			t.Fatal(err)
		}
		for _, m := range sent.list {
			if strings.Join(m.To, ",") != "admin@example.test" {
				continue
			}
			b := brandmail.Render(m.Mail, brandmail.Branding{Server: "NeoDesk"}, "")
			if !strings.Contains(b.Text, "since Nov 25, 2026, 9:40 AM UTC") {
				t.Errorf("the mail is not in the recipient's formats:\n%s", b.Text)
			}
			return
		}
		t.Fatalf("no mail to the admin: %d mails", len(sent.list))
	})
}

// TestAWholeQuoteHasNoEllipsis: a short message with many line breaks is
// quoted whole, so nothing follows it.
func TestAWholeQuoteHasNoEllipsis(t *testing.T) {
	db := storetest.Migrated(t)
	ctx := context.Background()
	if err := chatstore.Ensure(ctx, db); err != nil {
		t.Fatal(err)
	}
	st := chatstore.New(db, time.Now)
	msg, err := st.Post(ctx, chatstore.Message{ConversationID: "dev1", From: chatstore.Device("dev1", ""), Text: "Hello" + strings.Repeat("\n", mailPreview) + "there"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	key := func(key string, _ map[string]any) string { return key }
	m := NewHub(HubOptions{Store: st}).waitMail(ctx, chatstore.Conversation{ID: "dev1", LastMessageID: msg.ID}, "NeoDesk", "en", "", true, key, brandmail.In(time.UTC))
	if m.Quote != "Hello there" {
		t.Errorf("quote %q", m.Quote)
	}
}
