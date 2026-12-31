package devices_test

import (
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
)

// TestAvailabilityRefusesTheOldOffsetName: a day's availability asked with
// tz_offset is refused with a message that names tz_offset_minutes,
// instead of being read in the server's zone.
func TestAvailabilityRefusesTheOldOffsetName(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w, _ := world(t, db, nil, nil)
		admin := w.As("admin")
		for _, query := range []string{"?day=2026-01-01&tz_offset=-60", "?tz_offset[]=60"} {
			got := admin.Do("GET", "/api/devices/A/availability"+query, "")
			if got.Status != 400 || !strings.Contains(got.Body, "tz_offset_minutes") {
				t.Errorf("%s: %d %s, want 400 naming tz_offset_minutes", query, got.Status, got.Body)
			}
		}
	})
}

// A day the clocks change on is asked for by its start and end: the
// browser's own, or without them the server's time zone's.
func TestAvailabilityOfADayTheClocksChangeOn(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip(err)
	}
	before := serverzone.Location()
	serverzone.Set(berlin)
	t.Cleanup(func() { serverzone.Set(before) })
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w, api := world(t, db, nil, nil)
		admin := w.As("admin")
		for query, want := range map[string]string{
			"?day=2026-10-25": "?day=2026-10-25&tz_offset_minutes=-120&from=2026-10-24T22:00:00.000Z&to=2026-10-25T23:00:00.000Z",
			"?day=2026-07-01": "?day=2026-07-01&tz_offset_minutes=-120",
			"?day=2026-12-01": "?day=2026-12-01&tz_offset_minutes=-60",
			"?day=2026-10-25&tz_offset_minutes=240&from=2026-10-25T04:00:00.000Z&to=2026-10-26T04:00:00.000Z": "?day=2026-10-25&tz_offset_minutes=240&from=2026-10-25T04:00:00.000Z&to=2026-10-26T04:00:00.000Z",
		} {
			admin.Do("GET", "/api/devices/A/availability"+query, "")
			calls := api.Calls()
			target, _ := strings.CutPrefix(calls[len(calls)-1], "GET /api/peers/A/availability?")
			got, _ := url.ParseQuery(target)
			wanted, _ := url.ParseQuery(want[1:])
			if got.Encode() != wanted.Encode() {
				t.Errorf("%s asked for %s, want %s", query, target, want)
			}
		}
	})
}
