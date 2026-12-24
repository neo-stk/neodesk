package signal

import "testing"

// TestRelayAddressBusy covers when the signal server names the per-address
// relay limit as the reason a tunnel's next connection was refused: only for
// a relay it can count (a local, non-clustered one) and only when the
// address is already at its limit.
func TestRelayAddressBusy(t *testing.T) {
	atLimit := func(string) bool { return true }
	underLimit := func(string) bool { return false }

	cases := []struct {
		name      string
		clustered bool
		peek      func(string) bool
		want      bool
	}{
		{"at the limit on a local relay", false, atLimit, true},
		{"under the limit", false, underLimit, false},
		{"no relay to ask", false, nil, false},
		{"clustered relay this server can't count", true, atLimit, false},
	}
	for _, c := range cases {
		s := &Server{relayAddressAtLimit: c.peek}
		if c.clustered {
			s.cl = &clusterLink{}
		}
		if got := s.relayAddressBusy("203.0.113.7"); got != c.want {
			t.Errorf("%s: relayAddressBusy = %v, want %v", c.name, got, c.want)
		}
	}
}
