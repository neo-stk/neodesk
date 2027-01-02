package channels

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
)

// On the first real server a German channel got "Fernhill proof: Wazuh
// rule 5710, level 5, on ndlab-linux: …" and, for the ticket the alert
// opened, "Status: open" and "Priorität: medium". An alert raised from a
// Wazuh alert reads in the channel's language with the device by its
// name and id, and a ticket's status and priority are words of that
// language too, also after the queue stored the event as JSON.
func TestWazuhAlertAndItsTicketSpeakTheChannelsLanguage(t *testing.T) {
	o := options(t)
	p := alert()
	p.Event.Device = &integrations.Device{ID: "523280558", Name: "ndlab-linux"}
	p.Event.Data = map[string]any{"rule_id": "7", "rule_name": "Fernhill proof", "severity": "warning", "source": "wazuh", "metric": "wazuh_alert",
		"message": "Fernhill proof: Wazuh rule 5710, level 5, on ndlab-linux (523280558): sshd: Attempt to login using a non-existent user",
		"wazuh": map[string]any{"rule_id": "5710", "level": 5, "agent_name": "ndlab-linux",
			"description": "sshd: Attempt to login using a non-existent user"}}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var queued integrations.Payload
	if err := json.Unmarshal(raw, &queued); err != nil {
		t.Fatal(err)
	}
	for lang, want := range map[string]string{
		"de": "Wazuh-Regel 5710, Stufe 5, auf ndlab-linux (523280558): sshd: Attempt to login using a non-existent user",
		"en": "Wazuh rule 5710, level 5, on ndlab-linux (523280558): sshd: Attempt to login using a non-existent user",
	} {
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
		if strings.ContainsAny(m.Text, "{}") || !strings.Contains(m.Text, "5710") || !strings.Contains(m.Text, "ndlab-linux (523280558)") {
			t.Errorf("%s: %q", lang, m.Text)
		}
	}

	ticket := alert()
	ticket.Event.Type = integrations.TicketCreated
	ticket.Event.Data = map[string]any{"id": "2", "status": "open", "priority": "medium", "description": "Wazuh hat Regel 5710 ausgelöst"}
	m := o.Compose(&integrations.Target{Name: "Ops", Settings: map[string]any{"language": "de"}}, ticket)
	facts := map[string]string{}
	for _, f := range m.Facts {
		facts[f.Label] = f.Value
	}
	if facts["Status"] != "Offen" || facts["Priorität"] != "Mittel" {
		t.Errorf("ticket facts in German: %+v", m.Facts)
	}
	// A value the language has no word for stays as it came
	ticket.Event.Data["status"] = "waiting_on_vendor"
	m = o.Compose(&integrations.Target{Name: "Ops", Settings: map[string]any{"language": "de"}}, ticket)
	for _, f := range m.Facts {
		if f.Label == "Status" && f.Value != "waiting_on_vendor" {
			t.Errorf("unknown status: %q", f.Value)
		}
	}
}
