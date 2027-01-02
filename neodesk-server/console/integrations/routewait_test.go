package integrations

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// An event waits while the channels it names can't be read, but not for
// ever: after routeWait it goes to the targets that subscribe to it.
func TestAnEventWaitsOnlySoLongForTheChannelsItNames(t *testing.T) {
	each(t, func(t *testing.T, db *store.DB) {
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		s := newService(t, db, c, &audit{})
		subscriber := newReceiver(t, 200)
		webhook(t, s, subscriber.srv.URL, AlertRaised)
		tries := 0
		s.AddRouter(func(context.Context, Event) ([]string, error) { tries++; return nil, errors.New("no database") })
		s.Emit(context.Background(), Event{Type: AlertRaised})
		for waited := time.Duration(0); waited < routeWait; waited += claimStale + time.Second {
			step(s)
			if n := subscriber.count(); n != 0 {
				t.Fatalf("sent %d times after %v", n, waited)
			}
			c.add(claimStale + time.Second)
		}
		if tries != 6 {
			t.Errorf("%d tries, want 6", tries)
		}
		step(s)
		step(s)
		if n := subscriber.count(); n != 1 {
			t.Errorf("sent %d times after %v, want once", n, routeWait)
		}
	})
}
