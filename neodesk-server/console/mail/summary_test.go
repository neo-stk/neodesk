package mail

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/brandmail"
)

// The summary of quiet hours is one mail listing every alert, up to 50,
// with the rest counted.
func TestAlertSummaryMailListsTheAlerts(t *testing.T) {
	w := (&Service{}).words()
	sum := AlertSummary{RuleName: "Offline", NotifyEmails: "ops@example.org"}
	for i := 0; i < 52; i++ {
		sum.Items = append(sum.Items, AlertSummaryItem{DeviceID: "PC" + strconv.Itoa(i), Severity: "warning", Message: "Offline: offline_duration = 900", TriggeredAt: "2026-12-01T23:00:00Z"})
	}
	m := alertSummaryMail(sum, w, AlertFacts{Server: "Fernhill", Base: "https://desk.example.org", Reader: brandmail.In(time.UTC)})
	if m.Subject != "Fernhill: 52 alerts of Offline in its quiet hours" {
		t.Errorf("subject %q", m.Subject)
	}
	if len(m.Details) != 51 || !strings.Contains(m.Details[0], "PC0 (Warning): Offline") || m.Details[50] != "And 2 more. The console lists them all." {
		t.Errorf("details %d, first %q, last %q", len(m.Details), m.Details[0], m.Details[len(m.Details)-1])
	}
	if m.Link != "https://desk.example.org/automation?tab=alerts" {
		t.Errorf("link %q", m.Link)
	}
	// Many alerts at once come in the same mail with words of its own
	sum.Collected = true
	m = alertSummaryMail(sum, w, AlertFacts{Server: "Fernhill", Reader: brandmail.In(time.UTC)})
	if m.Subject != "Fernhill: More alerts of Offline: 52" || strings.Contains(m.Heading+m.Lead+m.Preheader, "uiet hours") || len(m.Details) != 51 {
		t.Errorf("subject %q, heading %q, lead %q, %d details", m.Subject, m.Heading, m.Lead, len(m.Details))
	}
}

// The counts of a summary are written as the reader's language writes
// numbers: 1.302 in German.
func TestAlertSummaryMailCountsInTheReadersNumbers(t *testing.T) {
	w := (&Service{}).words()
	w.lang = "de"
	sum := AlertSummary{RuleName: "Offline", NotifyEmails: "ops@example.org"}
	for i := 0; i < 1302; i++ {
		sum.Items = append(sum.Items, AlertSummaryItem{DeviceID: "PC", Severity: "warning", Message: "Offline", TriggeredAt: "2026-12-01T23:00:00Z"})
	}
	m := alertSummaryMail(sum, w, AlertFacts{Server: "Fernhill", Reader: brandmail.In(time.UTC)})
	if !strings.Contains(m.Subject, "1.302") || !strings.Contains(m.Details[len(m.Details)-1], "1.252") {
		t.Errorf("subject %q, last line %q", m.Subject, m.Details[len(m.Details)-1])
	}
}

// The summary mail writes what each rule saw in the reader's language and
// formats, as the alert mail does; an alert from before the reading was
// kept shows its stored message (#583).
func TestAlertSummaryMailSaysTheReadingInTheReadersLanguage(t *testing.T) {
	w := (&Service{}).words()
	w.lang = "de"
	sum := AlertSummary{RuleName: "CPU", NotifyEmails: "ops@example.org", Items: []AlertSummaryItem{
		{DeviceID: "PC1", Severity: "warning", Message: "CPU: cpu_usage = 1092.5 (gt 90)", TriggeredAt: "2026-12-01T23:00:00Z",
			Reading: `{"kind":"metric","metric":"cpu_usage","op":"gt","value":1092.5,"threshold":90}`},
		{DeviceID: "PC2", Severity: "warning", Message: "CPU: cpu_usage = 95 (gt 90)", TriggeredAt: "2026-12-01T23:05:00Z"},
	}}
	m := alertSummaryMail(sum, w, AlertFacts{Server: "Fernhill", Reader: brandmail.In(time.UTC)})
	// The words come from the service's language files (none here, so
	// English), the numbers from the German reader
	want := "CPU use (%): 1.092,5, above 90"
	if len(m.Details) != 2 || !strings.HasSuffix(m.Details[0], "PC1 (Warning): "+want) || !strings.HasSuffix(m.Details[1], "PC2 (Warning): CPU: cpu_usage = 95 (gt 90)") {
		t.Errorf("details %q", m.Details)
	}
}
