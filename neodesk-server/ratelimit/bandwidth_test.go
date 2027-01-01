package ratelimit

import (
	"io"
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
