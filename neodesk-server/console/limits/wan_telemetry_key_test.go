package limits

import (
	"net/http"
	"testing"
	"time"
)

// Every app asks for the branding once a minute, and an app without the
// server's key seals nothing. So 60 apps behind one address leave the key a
// budget of its own, on the client API port and on the console's.
func TestTheServersKeyHasItsOwnLimit(t *testing.T) {
	now := time.UnixMilli(1_750_000_000_000)
	clientAPI := wanHandler(WANOptions{Now: func() time.Time { return now }}, nil)
	console := newSet(&clock{}, nil).AppLevel()(http.HandlerFunc(ok))
	for name, c := range map[string]struct {
		get   func(path string) int
		other int
	}{
		"client API": {func(path string) int { return hit(clientAPI, wanRequest("GET", path, -1)).Code }, 60},
		"console":    {func(path string) int { return hit(console, request("GET", path, "203.0.113.1")).Code }, 100},
	} {
		for i := 1; i <= c.other; i++ {
			if code := c.get("/api/branding"); code != http.StatusOK {
				t.Fatalf("%s: branding %d: %d, want 200", name, i, code)
			}
		}
		if code := c.get("/api/branding"); code != http.StatusTooManyRequests {
			t.Errorf("%s: branding %d: %d, want 429", name, c.other+1, code)
		}
		for i := 1; i <= TelemetryKeysPerAddress; i++ {
			if code := c.get("/api/telemetry/key?nonce=x"); code != http.StatusOK {
				t.Fatalf("%s: key %d: %d, want 200", name, i, code)
			}
		}
		if code := c.get("/api/telemetry/key?nonce=x"); code != http.StatusTooManyRequests {
			t.Errorf("%s: key %d: %d, want 429", name, TelemetryKeysPerAddress+1, code)
		}
	}
}
