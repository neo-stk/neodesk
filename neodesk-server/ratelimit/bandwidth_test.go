package ratelimit

import (
	"encoding/json"
	"io"
	"strings"
	"testing"
)

// TestBandwidthCountsWhatWentThrough: the bytes a session transferred are
// the bytes written, not the budget the limiter granted.
func TestBandwidthCountsWhatWentThrough(t *testing.T) {
	bl := NewBandwidthLimiter(1000, 250)
	if _, err := bl.WrapWriter(io.Discard).Write(make([]byte, 100)); err != nil {
		t.Fatal(err)
	}
	if got := bl.Stats().TransferredBytes; got != 100 {
		t.Errorf("transferred %d bytes, want 100", got)
	}
}

// TestBandwidthStatsNameTheirUnits: the limiter works in bytes per second;
// its statistics give the limits in bits per second (_bps) and the
// transferred amount in bytes (_bytes), as the formats standard names them.
func TestBandwidthStatsNameTheirUnits(t *testing.T) {
	bl := NewBandwidthLimiter(1000, 250)
	raw, err := json.Marshal(bl.Stats())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"transferred_bytes":0`, `"total_limit_bps":8000`, `"session_limit_bps":2000`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("stats %s, want them to hold %s", raw, want)
		}
	}
}
