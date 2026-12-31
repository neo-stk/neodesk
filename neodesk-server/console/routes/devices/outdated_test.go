package devices

import (
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
)

func TestMarkHeadlessOutdated(t *testing.T) {
	cases := []struct {
		name    string
		typ     string
		version string
		newest  string
		want    bool
	}{
		{"older headless is outdated", "neodesk-headless", "1.6.1", "1.7.0", true},
		{"older by scheme change", "neodesk-headless", "1.7.0", "27.1.0", true},
		{"same version is current", "neodesk-headless", "1.7.0", "1.7.0", false},
		{"newer build is not outdated", "neodesk-headless", "27.2.0", "27.1.0", false},
		{"a pre-release of the newest is not outdated", "neodesk-headless", "1.7.0", "1.7.0-rc.1", false},
		{"not a headless device", "rustdesk", "1.6.1", "1.7.0", false},
		{"no reported version", "neodesk-headless", "", "1.7.0", false},
		{"newest unknown", "neodesk-headless", "1.6.1", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := goapi.NewObject("device_type", c.typ, "version", c.version)
			markHeadlessOutdated(d, c.newest)
			if got := d.Bool("headless_outdated"); got != c.want {
				t.Errorf("headless_outdated = %v, want %v", got, c.want)
			}
			if c.want && d.Str("headless_latest") != c.newest {
				t.Errorf("headless_latest = %q, want %q", d.Str("headless_latest"), c.newest)
			}
		})
	}
}

func TestDropDoneUpdate(t *testing.T) {
	for _, c := range []struct {
		name, state, about, runs string
		kept                     bool
	}{
		{"the version before still runs", "failed", "1.7.3", "1.7.2", true},
		{"installed by hand", "failed", "1.7.3", "1.7.3", false},
		{"a newer one was installed", "rolled_back", "1.7.3", "27.1.0", false},
		{"about no version", "cannot_update", "", "1.7.2", true},
		{"still on trial", "updating", "1.7.3", "1.7.3", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			telemetry := goapi.NewObject("headless_update", goapi.NewObject("state", c.state, "version", c.about))
			dropDoneUpdate(goapi.NewObject("version", c.runs, "telemetry", telemetry))
			if telemetry.Has("headless_update") != c.kept {
				t.Errorf("kept = %v, want %v", !c.kept, c.kept)
			}
		})
	}
	dropDoneUpdate(goapi.NewObject("version", "1.7.3"))
}
