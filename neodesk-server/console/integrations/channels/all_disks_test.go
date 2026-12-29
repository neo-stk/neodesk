package channels

import (
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
)

// An alert that saw all disks together, from an app that doesn't tell its
// fullest one, says so: nobody looks for a full system disk that isn't
// there.
func TestAlertSaysAllDisksTogether(t *testing.T) {
	o := options(t)
	p := alert()
	d := p.Event.Data
	d["metric"], d["measure"], d["op"], d["value"], d["threshold"] = "disk_usage", "disk_usage_all", "gt", 87.0, 80.0
	for lang, want := range map[string]string{"de": "Festplattenauslastung, alle Laufwerke zusammen (%): 87, über 80", "en": "Disk use, all disks together (%): 87, above 80"} {
		m := o.Compose(&integrations.Target{Name: "Ops", Settings: map[string]any{"language": lang}}, p)
		if !strings.Contains(m.Text, want) {
			t.Errorf("%s: %q lacks %q", lang, m.Text, want)
		}
	}
}
