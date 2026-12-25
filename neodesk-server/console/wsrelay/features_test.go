package wsrelay

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/ws/wstest"
)

// TestBridgeEndsWhenAFeatureIsTakenAway: a session keeps the client
// features it started with, so the bridge of an account ends once one of
// them is taken away. A feature given back, or one that was off from the
// start, changes nothing.
func TestBridgeEndsWhenAFeatureIsTakenAway(t *testing.T) {
	for _, c := range []struct {
		name          string
		before, after []string
		ends          bool
	}{
		{"remote control taken away", []string{"audio"}, []string{"audio", "remote_control"}, true},
		{"audio given back", []string{"audio"}, nil, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			check := wstest.Goroutines(t)
			defer check()
			var mu sync.Mutex
			off := c.before
			looked := make(chan struct{}, 1)
			opts := scopedOptions()
			opts.SessionCheck = 10 * time.Millisecond
			opts.FeaturesOff = func(_ context.Context, userID int64) ([]string, error) {
				if userID != 21 {
					t.Errorf("features of account %d", userID)
				}
				select {
				case looked <- struct{}{}:
				default:
				}
				mu.Lock()
				defer mu.Unlock()
				return slices.Clone(off), nil
			}
			h := newHarness(t, opts)
			defer h.close()
			client := h.dial("/ws/relay?transport=message", scopedHeader())
			defer client.Drop()
			_ = client.Binary(rendezvousBytes(18, "TARGET01"))
			waitFor(t, "the message at the server", func() bool { return len(h.sig.received(1)) > 0 })
			// A few checks pass while nothing changes
			for range 3 {
				<-looked
			}
			if closed, _, _ := client.Closed(); closed {
				t.Fatal("the bridge ended before anything changed")
			}
			mu.Lock()
			off = c.after
			mu.Unlock()
			if c.ends {
				if !client.Wait(5*time.Second, func(_ []wstest.Frame, closed bool) bool { return closed }) {
					t.Fatal("the bridge stays open")
				}
				return
			}
			for range 3 {
				<-looked
			}
			if closed, _, _ := client.Closed(); closed {
				t.Error("the bridge ended")
			}
			client.Close(1000)
		})
	}
}
