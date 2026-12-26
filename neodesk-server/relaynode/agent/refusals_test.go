package agent

import (
	"fmt"
	"testing"
	"time"
)

// A refused address is told at once, then at most once a window with what
// was counted; many addresses stay within the window's reports, and those
// past the table count without their address. No refusal gets lost.
func TestRefusalReportsAreBounded(t *testing.T) {
	r := newRefusals()
	now := time.Now()
	for range 5 {
		r.note("203.0.113.9", "unknown_session")
	}
	if got := fmt.Sprint(r.take(now)); got != "[{203.0.113.9 unknown_session 5}]" {
		t.Fatalf("first report: %s", got)
	}
	r.note("203.0.113.9", "unknown_session")
	r.note("203.0.113.9", "unknown_session")
	r.note("203.0.113.9", "connection_limit")
	if got := fmt.Sprint(r.take(now.Add(time.Second))); got != "[{203.0.113.9 connection_limit 1}]" {
		t.Fatalf("within the window: %s", got)
	}
	now = now.Add(refusalWindow)
	if got := fmt.Sprint(r.take(now)); got != "[{203.0.113.9 unknown_session 2}]" {
		t.Fatalf("after the window: %s", got)
	}

	now = now.Add(2 * refusalWindow)
	r.take(now) // forgets the quiet address
	const many = maxRefusalKeys + 100
	for i := range many {
		r.note(fmt.Sprintf("10.0.%d.%d", i/250, i%250), "unknown_session")
	}
	if len(r.counts) != maxRefusalKeys+1 {
		t.Fatalf("%d addresses kept, want %d and the rest together", len(r.counts), maxRefusalKeys)
	}
	var told, noAddress int64
	for range many {
		got := r.take(now)
		if len(got) > maxRefusalReports {
			t.Fatalf("%d reports in one window", len(got))
		}
		for _, m := range got {
			told += m.Count
			if m.Addr == "" {
				noAddress += m.Count
			}
		}
		now = now.Add(refusalWindow)
	}
	if told != many || noAddress != many-maxRefusalKeys {
		t.Fatalf("told %d (%d without an address), want %d (%d)", told, noAddress, many, many-maxRefusalKeys)
	}
	if len(r.counts) != 0 {
		t.Errorf("%d addresses still kept", len(r.counts))
	}
}

// Reports that could not be sent come again with the next connection, with
// what was refused in between.
func TestUnsentRefusalReportsComeAgain(t *testing.T) {
	r := newRefusals()
	now := time.Now()
	for i := range maxRefusalReports {
		r.note(fmt.Sprintf("10.0.0.%d", i), "unknown_session")
	}
	reports := r.take(now)
	if len(reports) != maxRefusalReports {
		t.Fatalf("%d reports", len(reports))
	}
	r.untake(reports[1:])
	r.note(reports[1].Addr, "unknown_session")
	var told int64
	for _, m := range r.take(now.Add(time.Second)) {
		if m.Addr == reports[0].Addr {
			t.Errorf("%s was told already", m.Addr)
		}
		told += m.Count
	}
	if told != maxRefusalReports {
		t.Errorf("told %d after the reconnect, want the %d unsent and the new one", told, maxRefusalReports-1)
	}
}
