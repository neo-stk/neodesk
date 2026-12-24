package alertreading

import (
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
)

// A reading kept in the alert history comes back as the same text the
// alert mail wrote, in the reader's language and formats; what can't be
// read leaves the stored message (#583).
func TestStoredReadingsComeBackInTheReadersWords(t *testing.T) {
	de := fakeSay(map[string]string{
		"automation.type_cpu_usage":          "CPU-Auslastung (%)",
		"automation.reading_gt":              "{metric}: {value}, über {threshold}",
		"automation.reading_date_ahead":      "{field}: {date} (noch {days})",
		"automation.reading_date_restricted": "{field}: fällig in {days} (das Datum ist geschützt)",
		"wazuh_alerts.reading":               "Wazuh-Regel {rule}, Stufe {level}, auf {device}: {description}",
		"wazuh_alerts.reading_no_device":     "Wazuh-Regel {rule}, Stufe {level}: {description}",
	})
	reader := humanize.ForAccount(humanize.Account{Language: "de", Formats: "de-DE", Zone: time.UTC})
	for _, c := range []struct {
		name, stored, want string
		ok                 bool
	}{
		{"metric", (&Reading{Metric: "cpu_usage", Op: "gt", Value: 1092.5, Threshold: 90}).Store(), "CPU-Auslastung (%): 1.092,5, über 90", true},
		{"zero value", (&Reading{Metric: "cpu_usage", Op: "gt", Value: 0, Threshold: -1}).Store(), "CPU-Auslastung (%): 0, über -1", true},
		{"date", (&DateReading{Field: "Garantieende", Date: "2027-01-05", Left: 33, Days: 60}).Store(), "Garantieende: 05.01.2027 (noch 33 Tg.)", true},
		{"restricted date", (&DateReading{Field: "Garantieende", Days: 60}).Store(), "Garantieende: fällig in 60 Tg. (das Datum ist geschützt)", true},
		{"wazuh", (&WazuhReading{Rule: "5712", Level: 10, Device: "ndlab-linux (523280558)", Description: "sshd: brute force"}).Store(),
			"Wazuh-Regel 5712, Stufe 10, auf ndlab-linux (523280558): sshd: brute force", true},
		{"wazuh without a device", (&WazuhReading{Rule: "5712", Level: 10, Description: "sshd: brute force"}).Store(),
			"Wazuh-Regel 5712, Stufe 10: sshd: brute force", true},
		{"wazuh without a level", `{"kind":"wazuh","wazuh_rule":"5712"}`, "", false},
		{"none", (*Reading)(nil).Store(), "", false},
		{"not JSON", "Rule: cpu_usage = 92.5 (gt 90)", "", false},
		{"unknown kind", `{"kind":"other"}`, "", false},
		{"metric without a value", `{"kind":"metric","metric":"cpu_usage","op":"gt","threshold":90}`, "", false},
	} {
		got, ok := TextOf(c.stored, de, reader)
		if got != c.want || ok != c.ok {
			t.Errorf("%s (%s): %q %v, want %q %v", c.name, c.stored, got, ok, c.want, c.ok)
		}
	}
}

// A security alert comes back in the reader's language, with how many the
// list leaves out (#985).
func TestAStoredSecurityReadingComesBackInTheReadersWords(t *testing.T) {
	de := fakeSay(map[string]string{
		"security_alerts.message_new_device":  "Neue Geräte ({count}): {list}",
		"security_alerts.more":                "und {count} weitere",
		"security_alerts.message_detection":   "Ungewöhnlich ({count}): {list}",
		"channels.msg.security_session_sweep": "{subject} hat viele Sitzungen geöffnet",
	})
	reader := humanize.ForAccount(humanize.Account{Language: "de", Zone: time.UTC})
	stored := SecurityReading{About: "new_device", Count: 3, Items: []string{"PC-07 (123456789)", "987654321"}}.Store()
	if got, ok := TextOf(stored, de, reader); !ok || got != "Neue Geräte (3): PC-07 (123456789), 987654321 und 1 weitere" {
		t.Errorf("%s: %q %v", stored, got, ok)
	}
	stored = SecurityReading{About: AboutDetection, Count: 1, Items: []string{Detection("session_sweep", "olga")}}.Store()
	if got, ok := TextOf(stored, de, reader); !ok || got != "Ungewöhnlich (1): olga hat viele Sitzungen geöffnet" {
		t.Errorf("%s: %q %v", stored, got, ok)
	}
	if got, ok := TextOf(SecurityReading{About: "failed_signin", Count: 1, Items: []string{"a"}}.Store(), de, reader); ok {
		t.Errorf("a language without the text: %q", got)
	}
}
