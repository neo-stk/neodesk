package brandmail

import (
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/humanize"
	"github.com/neo-stk/neodesk/neodesk-server/serverzone"
)

// A reader without a time zone, or with one the server can't load, reads
// times in the server's time zone, never in the zone of the process.
func TestZoneFallsBackToTheServerZone(t *testing.T) {
	auckland, err := time.LoadLocation("Pacific/Auckland")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(serverzone.Swap(auckland))
	for _, name := range []string{"", "  ", "Mars/Olympus", "Local"} {
		if got := humanize.AccountZone(name); got.String() != "Pacific/Auckland" {
			t.Errorf("Zone(%q) = %s, want the server zone Pacific/Auckland", name, got)
		}
	}
	if got := humanize.AccountZone(" Europe/Berlin "); got.String() != "Europe/Berlin" {
		t.Errorf("Zone(Europe/Berlin) = %s", got)
	}
	// 11:30 UTC on 14 March is already 15 March in Auckland
	at := time.Date(2026, 3, 14, 11, 30, 0, 0, time.UTC)
	if got := Date(at, "en", In(nil)); got != "15 March 2026" {
		t.Errorf("Date with no zone = %q, want the day in the server zone", got)
	}
	if got := DateTime(at, "en", In(nil)); got != "15 Mar 2026, 00:30 NZDT" {
		t.Errorf("DateTime with no zone = %q, want the time in the server zone", got)
	}
}
