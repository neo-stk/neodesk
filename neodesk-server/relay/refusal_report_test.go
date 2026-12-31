package relay

import (
	"sync"
	"testing"
	"time"
)

// TestRefusedLegsAreReported: a leg without the server's key and a leg
// with a session nobody authorized are reported with the leg's address
// and why, for the integrations' security events.
func TestRefusedLegsAreReported(t *testing.T) {
	srv, _, _, addr := keyCheckRelay(t, true)
	var mu sync.Mutex
	var got []string
	srv.SetRefusalReporter(func(host, reason string) {
		mu.Lock()
		got = append(got, host+" "+reason)
		mu.Unlock()
	})
	if leg := relayLeg(t, addr, "no-key-uuid", "", ""); !closedSoon(leg) {
		t.Fatal("a leg without the key is open")
	}
	// refused once its wait for the signal server's ticket ends
	relayLeg(t, addr, "nobody-authorized-uuid", "", testServerKey)
	want := []string{"127.0.0.1 no_server_key", "127.0.0.1 unknown_session"}
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n >= len(want) {
			break
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("reported %q, want %q", got, want)
	}
}
