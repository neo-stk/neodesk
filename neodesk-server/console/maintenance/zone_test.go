package maintenance

import (
	"context"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/serverzone"
)

// A window without a zone of its own runs on the server's time zone: a
// daily window from 00:00 to 01:00 holds alerts at 11:30 UTC, which is
// 00:30 the next day in Auckland, and not at 10:30 UTC. A window with its
// own zone keeps it.
func TestWindowsUseTheServerZone(t *testing.T) {
	auckland, err := time.LoadLocation("Pacific/Auckland")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(serverzone.Swap(auckland))
	s := New(Options{})
	ctx := context.Background()
	days := []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}
	w := &Window{Schedule: Weekly, Days: days, StartTime: "00:00", DurationMin: 60}
	zone := s.ZoneOf(ctx, w)
	if zone.String() != "Pacific/Auckland" {
		t.Fatalf("ZoneOf = %s, want the server zone", zone)
	}
	if _, ok := RunningAt(w, zone, time.Date(2026, 3, 14, 11, 30, 0, 0, time.UTC)); !ok {
		t.Error("00:30 in Auckland is not in the window")
	}
	if _, ok := RunningAt(w, zone, time.Date(2026, 3, 14, 10, 30, 0, 0, time.UTC)); ok {
		t.Error("23:30 in Auckland is in the window")
	}
	own := &Window{Schedule: Weekly, Days: days, StartTime: "00:00", DurationMin: 60, TimeZone: "Europe/Berlin"}
	if got := s.ZoneOf(ctx, own).String(); got != "Europe/Berlin" {
		t.Errorf("a window's own zone gives %s", got)
	}
}
