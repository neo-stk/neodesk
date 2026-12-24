package db

import (
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// TestRaiseTelemetryCommandIDs: a server's commands continue at the time it
// started, with and without earlier commands, and never go back.
func TestRaiseTelemetryCommandIDs(t *testing.T) {
	panelGroupStores(t, func(t *testing.T, database Database) {
		queue := func() int64 {
			t.Helper()
			id, err := database.QueueTelemetryCommand(&TelemetryCommand{DeviceID: "IDS1", Command: "collect.metrics", Args: `{}`,
				ExpiresAt: httpx.TimeOf(time.Now().Add(time.Hour))})
			if err != nil {
				t.Fatal(err)
			}
			return id
		}
		raise := func(at time.Time) {
			t.Helper()
			if err := database.RaiseTelemetryCommandIDs(at); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() { _ = database.HardDeletePeer("IDS1") })

		start := time.Now()
		raise(start)
		first := queue()
		if first <= start.UnixMicro() {
			t.Fatalf("the first command has id %d, want one above %d", first, start.UnixMicro())
		}
		later := start.Add(time.Minute)
		raise(later)
		second := queue()
		if second <= later.UnixMicro() {
			t.Fatalf("after another start the id is %d, want one above %d", second, later.UnixMicro())
		}
		// A clock that was set back
		raise(start)
		if third := queue(); third <= second {
			t.Fatalf("the ids went back from %d to %d", second, third)
		}
		// JavaScript and JSON readers keep integers up to 2^53
		if second > 1<<53 {
			t.Fatalf("id %d is above 2^53", second)
		}
	})
}
