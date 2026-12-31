package mail

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/people"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
)

// An alert and a quiet-hours summary to an address without an account
// give their times in the server's time zone: 11:30 UTC on 14 March is
// 00:30 on 15 March in Auckland.
func TestAlertMailsUseTheServerZone(t *testing.T) {
	auckland, err := time.LoadLocation("Pacific/Auckland")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(serverzone.Swap(auckland))
	db := storetest.Migrated(t)
	storeConfig(t, db, fullConfig)
	s, transport, _ := newTestService(db, nil, Options{})
	const want = "15 Mar 2026, 00:30 NZDT"

	alert := testAlert
	alert.TriggeredAt = jsbind.String("2026-03-14T11:30:00.000Z")
	if ok, err := s.SendAlertEmail(context.Background(), alert, testRule("other@example.org")); !ok || err != nil {
		t.Fatal(ok, err)
	}
	sum := AlertSummary{RuleName: "Offline", NotifyEmails: "other@example.org",
		Items: []AlertSummaryItem{{DeviceID: "PC1", Severity: "warning", Message: "Offline", TriggeredAt: "2026-03-14T11:30:00Z"}}}
	if ok, err := s.SendAlertSummary(context.Background(), sum); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if len(transport.sends) != 2 {
		t.Fatalf("%d mails, want 2", len(transport.sends))
	}
	for _, sent := range transport.sends {
		if text := sent.mail.Text; text == nil || !strings.Contains(*text, want) {
			t.Errorf("%q does not say %q:\n%s", sent.mail.Subject, want, *text)
		}
	}
}

// An alert and a summary to an account's address follow its Formats and
// Clock, not its language's default region: en-US on a 12-hour clock reads
// "Mar 14, 2026, 11:30 AM UTC" where an English default is
// "14 Mar 2026, 11:30 UTC".
func TestAlertMailsFollowTheReadersFormats(t *testing.T) {
	t.Cleanup(serverzone.Swap(time.UTC))
	ctx := context.Background()
	db := storetest.Migrated(t)
	storeConfig(t, db, fullConfig)
	s, transport, _ := newTestService(db, nil, Options{})
	if err := people.Ensure(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO users (id, username, password_hash, role, email, preferred_language) VALUES (60, 'ada', 'x', 'admin', 'ada@example.org', 'en')`); err != nil {
		t.Fatal(err)
	}
	if err := people.SetFormats(ctx, db, 60, "en-US"); err != nil {
		t.Fatal(err)
	}
	if err := people.SetClock(ctx, db, 60, "12h"); err != nil {
		t.Fatal(err)
	}
	const want = "Mar 14, 2026, 11:30\u202fAM UTC"

	alert := testAlert
	alert.TriggeredAt = jsbind.String("2026-03-14T11:30:00.000Z")
	if ok, err := s.SendAlertEmail(ctx, alert, testRule("ada@example.org")); !ok || err != nil {
		t.Fatal(ok, err)
	}
	sum := AlertSummary{RuleName: "Offline", NotifyEmails: "ada@example.org",
		Items: []AlertSummaryItem{{DeviceID: "PC1", Severity: "warning", Message: "Offline", TriggeredAt: "2026-03-14T11:30:00Z"}}}
	if ok, err := s.SendAlertSummary(ctx, sum); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if len(transport.sends) != 2 {
		t.Fatalf("%d mails, want 2", len(transport.sends))
	}
	for _, sent := range transport.sends {
		if text := sent.mail.Text; text == nil || !strings.Contains(*text, want) {
			t.Errorf("%q does not say %q:\n%s", sent.mail.Subject, want, *text)
		}
	}
}

// A refused summary mail is worth another try. One to somebody who turned
// these mails off isn't, and neither is one without a mail server.
func TestAlertSummaryDistinguishesDeliveryFailureAndOptOut(t *testing.T) {
	db := storetest.Migrated(t)
	storeConfig(t, db, fullConfig)
	s, transport, _ := newTestService(db, nil, Options{})
	sum := AlertSummary{RuleName: "Offline", NotifyEmails: "ops@example.org", Items: []AlertSummaryItem{{Message: "Offline"}}}
	transport.sendErr = errors.New("SMTP offline")
	if ok, err := s.SendAlertSummary(t.Context(), sum); ok || err == nil {
		t.Fatalf("SMTP failure: %v %v", ok, err)
	}
	if err := s.SetUnsubscribed(t.Context(), NotifyAlert, sum.NotifyEmails, true); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.SendAlertSummary(t.Context(), sum); ok || err != nil {
		t.Fatalf("opt-out: %v %v", ok, err)
	}
	none, _, _ := newTestService(storetest.Migrated(t), nil, Options{})
	if ok, err := none.SendAlertSummary(t.Context(), sum); ok || err != nil {
		t.Fatalf("no mail server: %v %v", ok, err)
	}
}
