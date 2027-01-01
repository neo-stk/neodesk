package attestation

import (
	"slices"
	"testing"
)

func TestCandidatesBracketIPv6(t *testing.T) {
	c := Network{SignalPort: 21116, RelayPort: 21117, SignalHostEnv: "fd00::5", APIURL: "http://[fd00::6]:21114/api"}.candidates()
	for _, want := range []string{"ws://[fd00::5]:21118", "ws://[fd00::6]:21118", "ws://localhost:21118"} {
		if !slices.Contains(c.signal, want) {
			t.Errorf("%s is not in %v", want, c.signal)
		}
	}
	if !slices.Contains(c.relay, "ws://[fd00::5]:21119") {
		t.Errorf("relay addresses %v", c.relay)
	}
}
