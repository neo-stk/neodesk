package channels

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
)

// The end of a maintenance window reads as one message with its devices
// and the alerts it held; the summary of a rule's quiet hours goes to the
// rule's channels like its alerts.
func TestMaintenanceAndSummaryMessages(t *testing.T) {
	o := options(t)
	p := alert()
	p.Event.Type, p.Event.Device, p.Event.Subject = integrations.MaintenanceEnded, nil, "Patch night"
	// the data as it arrives: JSON, numbers as float64
	raw, _ := json.Marshal(map[string]any{"window_id": "mw_1", "note": "Windows updates", "scope": []string{"tag:servers", "PC-7"}, "held_alerts": 1234})
	p.Event.Data = map[string]any{}
	_ = json.Unmarshal(raw, &p.Event.Data)
	de := o.Compose(&integrations.Target{Name: "Ops", Settings: map[string]any{"language": "de"}}, p)
	if de.Title != "Wartung beendet: Patch night" || de.Text != "Windows updates" {
		t.Errorf("German: %q %q", de.Title, de.Text)
	}
	if len(de.Facts) != 2 || de.Facts[0] != (Fact{"Geräte", "tag:servers, PC-7"}) || de.Facts[1].Value != "1.234" {
		t.Errorf("facts: %#v", de.Facts)
	}
	if got, err := Router(nil)(context.Background(), integrations.Event{Type: integrations.AlertSummary}); got != nil || err != nil {
		t.Errorf("a summary without a rule: %v %v", got, err)
	}
}
