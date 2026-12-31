package api

import (
	"net/http"
	"strings"
	"testing"
)

// TestPeerAvailabilityRefusesTheOldOffsetName: the server refuses a day's
// availability asked with tz_offset with a message that names
// tz_offset_minutes.
func TestPeerAvailabilityRefusesTheOldOffsetName(t *testing.T) {
	srv, _ := newInternalServer(t, nil)
	status, body := asConsole(t, srv, http.MethodGet, "/api/peers/PEERAAA1/availability?day=2026-01-01&tz_offset=-60", "")
	if status != http.StatusBadRequest || !strings.Contains(body, "tz_offset_minutes") {
		t.Errorf("availability with tz_offset: %d %s, want 400 naming tz_offset_minutes", status, body)
	}
}

// A day the clocks go back on has 25 hours: from and to give them, where
// one offset loses the last hour. Without a day's times they are refused.
func TestPeerAvailabilityTakesTheDaysStartAndEnd(t *testing.T) {
	srv, _ := newInternalServer(t, nil)
	const path = "/api/peers/PEERAAA1/availability?day=2026-10-25&tz_offset_minutes=-60"
	status, body := asConsole(t, srv, http.MethodGet, path+"&from=2026-10-24T22:00:00.000Z&to=2026-10-25T23:00:00.000Z", "")
	if status != http.StatusOK || !strings.Contains(body, `"from":"2026-10-24T22:00:00.000Z"`) || !strings.Contains(body, `"to":"2026-10-25T23:00:00.000Z"`) {
		t.Errorf("a day of 25 hours: %d %s", status, body)
	}
	for _, query := range []string{"&from=2026-10-24T22:00:00Z", "&from=x&to=y", "&from=2026-10-25T23:00:00Z&to=2026-10-24T22:00:00Z", "&from=2026-10-01T00:00:00Z&to=2026-10-25T00:00:00Z"} {
		if status, body := asConsole(t, srv, http.MethodGet, path+query, ""); status != http.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", query, status, body)
		}
	}
}
