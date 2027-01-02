package mail

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/alertreading"
	"github.com/neo-stk/neodesk/neodesk-server/console/i18n"
	"github.com/neo-stk/neodesk/neodesk-server/console/jsbind"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// An alert mail says what the rule saw in the reader's language and
// number format, the measure by its name, and not the stored English
// message with the metric's key (#583). Without a reading the stored
// message stays.
func TestAlertMailSaysTheReadingInTheReadersLanguage(t *testing.T) {
	b := i18n.New(filepath.Join("..", "static", "files", "lang"), "en")
	b.Load()
	db := storetest.Migrated(t)
	storeConfig(t, db, fullConfig)
	if _, err := db.Exec(context.Background(), `INSERT INTO users (username, password_hash, role, email, preferred_language) VALUES ('ops', 'x', 'admin', 'ops@example.org', 'de')`); err != nil {
		t.Fatal(err)
	}
	s, transport, _ := newTestService(db, nil, Options{Texts: func() *i18n.Bundle { return b }})
	alert := testAlert
	alert.Message = jsbind.String("High CPU: cpu_usage = 92.5 (gt 90)")
	alert.Reading = &alertreading.Reading{Metric: "cpu_usage", Op: "gt", Value: 1092.5, Threshold: 90}
	if ok, err := s.SendAlertEmail(context.Background(), alert, testRule("ops@example.org, other@example.org")); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if len(transport.sends) != 2 {
		t.Fatalf("%d mails", len(transport.sends))
	}
	for i, want := range []string{"CPU-Auslastung (%): 1.092,5, über 90", "CPU use (%): 1,092.5, above 90"} {
		text := *transport.sends[i].mail.Text
		if !strings.Contains(text, want) || strings.Contains(text, "cpu_usage") {
			t.Errorf("mail %d says no %q, or the metric's key:\n%s", i, want, text)
		}
	}

	// A date field alert: the field's label, the date and the days in the
	// reader's formats (#646)
	transport.sends = nil
	alert.Reading = nil
	alert.DateReading = &alertreading.DateReading{Field: "Warranty end", Date: "2027-01-05", Left: 33, Days: 60}
	if ok, err := s.SendAlertEmail(context.Background(), alert, testRule("ops@example.org, other@example.org")); !ok || err != nil {
		t.Fatal(ok, err)
	}
	for i, want := range []string{"Warranty end: 05.01.2027 (noch 33 Tg.)", "Warranty end: 5 Jan 2027 (33 days left)"} {
		if text := *transport.sends[i].mail.Text; !strings.Contains(text, want) {
			t.Errorf("date mail %d says no %q:\n%s", i, want, text)
		}
	}

	transport.sends = nil
	alert.DateReading = nil
	if ok, err := s.SendAlertEmail(context.Background(), alert, testRule("other@example.org")); !ok || err != nil {
		t.Fatal(ok, err)
	}
	if text := *transport.sends[0].mail.Text; !strings.Contains(text, "High CPU: cpu_usage = 92.5 (gt 90)") {
		t.Errorf("without a reading the stored message is gone:\n%s", text)
	}
}
