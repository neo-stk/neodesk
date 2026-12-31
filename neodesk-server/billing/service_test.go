package billing

import (
	"testing"
	"time"
)

func TestRoundUpMinutes(t *testing.T) {
	if got := roundUpMinutes(61, 1); got != 2 {
		t.Fatalf("got %d want 2", got)
	}
	if got := roundUpMinutes(601, 10); got != 20 {
		t.Fatalf("got %d want 20", got)
	}
	if got := roundUpMinutes(600, 10); got != 10 {
		t.Fatalf("got %d want 10", got)
	}
}

func TestSweepStalePendingRelays(t *testing.T) {
	svc := NewService(nil, nil, 1, false)
	svc.pending["old"] = &pendingRelay{OrgID: "org1", createdAt: time.Now().Add(-11 * time.Minute)}
	svc.pending["fresh"] = &pendingRelay{OrgID: "org1", createdAt: time.Now()}

	svc.sweepStalePending()

	if _, ok := svc.pending["old"]; ok {
		t.Fatal("stale pending relay should be removed")
	}
	if _, ok := svc.pending["fresh"]; !ok {
		t.Fatal("fresh pending relay should remain")
	}
}
