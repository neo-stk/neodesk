package channels

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/alertreading"
	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
)

// TestAlertSaysTheReadingInTheChannelsLanguage: an alert whose event
// carries what the rule saw reads in the channel's language with its
// numbers, the measure by its name, also after the queue stored the event
// as JSON; in every language nothing is left to fill in (#583).
func TestAlertSaysTheReadingInTheChannelsLanguage(t *testing.T) {
	o := options(t)
	p := alert()
	p.Event.Data["metric"], p.Event.Data["op"], p.Event.Data["value"], p.Event.Data["threshold"] = "cpu_usage", ">=", 1092.5, 90.0
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var queued integrations.Payload
	if err := json.Unmarshal(raw, &queued); err != nil {
		t.Fatal(err)
	}
	for lang, want := range map[string]string{"de": "CPU-Auslastung (%): 1.092,5, mindestens 90", "en": "CPU use (%): 1,092.5, at or above 90"} {
		for _, payload := range []integrations.Payload{p, queued} {
			if m := o.Compose(&integrations.Target{Name: "Ops", Settings: map[string]any{"language": lang}}, payload); m.Text != want {
				t.Errorf("%s: %q, want %q", lang, m.Text, want)
			}
		}
	}
	files, _ := filepath.Glob(filepath.Join(langDir, "*.json"))
	for _, f := range files {
		lang := strings.TrimSuffix(filepath.Base(f), ".json")
		m := o.Compose(&integrations.Target{Name: "Ops", Settings: map[string]any{"language": lang}}, queued)
		if strings.ContainsAny(m.Text, "{}") || strings.Contains(m.Text, "cpu_usage") || strings.Contains(m.Text, "<!channel>") {
			t.Errorf("%s: %q", lang, m.Text)
		}
	}
	// An event without the reading keeps its message
	if m := o.Compose(&integrations.Target{Name: "Ops", Settings: map[string]any{"language": "de"}}, alert()); !strings.Contains(m.Text, "CPU is at 97 %") {
		t.Errorf("without a reading: %q", m.Text)
	}
}

// TestDateAlertSaysTheDateInTheChannelsLanguage: a date field alert reads
// with the field's label, the date in the channel's format and the days
// to it; a restricted field's alert without its date (#646).
func TestDateAlertSaysTheDateInTheChannelsLanguage(t *testing.T) {
	o := options(t)
	p := alert()
	p.Event.Data = map[string]any{"rule_id": "4", "rule_name": "Warranty", "severity": "warning", "message": "Warranty: warranty = 2027-01-05, in 33 days (within 60 days)",
		"metric": "date_field_within", "field": "warranty", "field_label": "Warranty end", "days": int64(60), "date": "2027-01-05", "days_left": int64(33)}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var queued integrations.Payload
	if err := json.Unmarshal(raw, &queued); err != nil {
		t.Fatal(err)
	}
	for lang, want := range map[string]string{"de": "Warranty end: 05.01.2027 (noch 33 Tg.)", "en": "Warranty end: 5 Jan 2027 (33 days left)"} {
		for _, payload := range []integrations.Payload{p, queued} {
			if m := o.Compose(&integrations.Target{Name: "Ops", Settings: map[string]any{"language": lang}}, payload); m.Text != want {
				t.Errorf("%s: %q, want %q", lang, m.Text, want)
			}
		}
	}
	delete(queued.Event.Data, "date")
	delete(queued.Event.Data, "days_left")
	if m := o.Compose(&integrations.Target{Name: "Ops", Settings: map[string]any{"language": "en"}}, queued); m.Text != "Warranty end: due within 60 days (the date is restricted)" {
		t.Errorf("restricted: %q", m.Text)
	}
	files, _ := filepath.Glob(filepath.Join(langDir, "*.json"))
	for _, f := range files {
		lang := strings.TrimSuffix(filepath.Base(f), ".json")
		for _, left := range []float64{33, 0, -3} {
			q := queued
			q.Event.Data = map[string]any{}
			for k, v := range queued.Event.Data {
				q.Event.Data[k] = v
			}
			q.Event.Data["date"], q.Event.Data["days_left"] = "2027-01-05", left
			m := o.Compose(&integrations.Target{Name: "Ops", Settings: map[string]any{"language": lang}}, q)
			if strings.ContainsAny(m.Text, "{}") || strings.Contains(m.Text, "warranty =") || !strings.Contains(m.Text, "Warranty end") {
				t.Errorf("%s, %v days left: %q", lang, left, m.Text)
			}
		}
	}
}

// TestQuietSummarySaysTheReadingsInTheChannelsLanguage: the alert.summary
// message at the end of a rule's quiet hours lists what the rule saw for
// each alert in the channel's language, also after the queue stored the
// event as JSON. An alert without a kept reading keeps its stored message,
// and the list ends after 20 alerts (#803).
func TestQuietSummarySaysTheReadingsInTheChannelsLanguage(t *testing.T) {
	o := options(t)
	cpu := (&alertreading.Reading{Metric: "cpu_usage", Op: "gt", Value: 97.25, Threshold: 90}).Store()
	due := (&alertreading.DateReading{Field: "Warranty end", Date: "2027-01-05", Left: 33, Days: 60}).Store()
	type item struct {
		AlertID     int64  `json:"alert_id"`
		DeviceID    string `json:"device_id"`
		Severity    string `json:"severity"`
		Message     string `json:"message"`
		TriggeredAt string `json:"triggered_at"`
		Reading     string `json:"reading,omitempty"`
	}
	p := alert()
	p.Event.Type, p.Event.Device, p.Event.Subject = integrations.AlertSummary, nil, "CPU above 90 %"
	p.Event.Data = map[string]any{"rule_id": "4", "rule_name": "CPU above 90 %", "count": 3,
		"alerts": []item{
			{1, "123456789", "critical", "CPU high: cpu_usage = 97.25 (gt 90)", "2026-12-03 23:10:00", cpu},
			{2, "123456788", "warning", "Warranty: warranty = 2027-01-05, in 33 days (within 60 days)", "2026-12-03 23:20:00", due},
			{3, "123456787", "critical", "CPU high: cpu_usage = 95 (gt 90)", "2026-12-03 23:30:00", ""},
		},
		"text": "CPU high: cpu_usage = 97.25 (gt 90)\nWarranty: warranty = 2027-01-05, in 33 days (within 60 days)\nCPU high: cpu_usage = 95 (gt 90)"}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var queued integrations.Payload
	if err := json.Unmarshal(raw, &queued); err != nil {
		t.Fatal(err)
	}
	for lang, want := range map[string]string{
		"de": "CPU-Auslastung (%): 97,25, über 90\nWarranty end: 05.01.2027 (noch 33 Tg.)\nCPU high: cpu_usage = 95 (gt 90)",
		"en": "CPU use (%): 97.25, above 90\nWarranty end: 5 Jan 2027 (33 days left)\nCPU high: cpu_usage = 95 (gt 90)",
	} {
		for _, payload := range []integrations.Payload{p, queued} {
			if m := o.Compose(&integrations.Target{Name: "Ops", Settings: map[string]any{"language": lang}}, payload); m.Text != want {
				t.Errorf("%s: %q, want %q", lang, m.Text, want)
			}
		}
	}

	many := make([]item, 25)
	for i := range many {
		many[i] = item{AlertID: int64(i + 1), Message: "stored", Reading: cpu}
	}
	queued.Event.Data["alerts"] = many
	m := o.Compose(&integrations.Target{Name: "Ops", Settings: map[string]any{"language": "en"}}, queued)
	if lines := strings.Split(m.Text, "\n"); len(lines) != 21 || lines[20] != "…" || lines[0] != "CPU use (%): 97.25, above 90" {
		t.Errorf("25 alerts: %d lines, %q", len(lines), m.Text)
	}
	// An event of an older server without the list keeps its text
	delete(queued.Event.Data, "alerts")
	if m := o.Compose(&integrations.Target{Name: "Ops", Settings: map[string]any{"language": "de"}}, queued); !strings.HasPrefix(m.Text, "CPU high: cpu_usage = 97.25") {
		t.Errorf("without the list: %q", m.Text)
	}
}
