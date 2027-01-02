package remoterelay

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/ws/wstest"
)

// A device whose new sessions an administrator blocked gets neither a
// viewer nor an agent socket (409), and a block that can't be read
// refuses them too (500). Another device opens as before.
func TestBlockedDevicesSocketsAreRefused(t *testing.T) {
	var unreadable atomic.Bool
	svc, addr, _ := testRelay(t, func(o *Options) {
		o.SessionsBlocked = func(_ context.Context, id string) (bool, error) {
			if unreadable.Load() {
				return false, errors.New("disk on fire")
			}
			return id == "dev1", nil
		}
	})
	status := func(target string, header http.Header) int {
		t.Helper()
		c, res, err := wstest.Dial(addr, target, header)
		if err != nil {
			t.Fatal(err)
		}
		if c != nil {
			c.Close(1000)
			return http.StatusSwitchingProtocols
		}
		return res.StatusCode
	}
	if got := status("/ws/remote-viewer/dev1", operator); got != http.StatusConflict {
		t.Errorf("viewer of a blocked device: %d", got)
	}
	token, _ := svc.IssueRemoteAgentToken("dev1")
	if got := status("/ws/remote-agent/dev1?token="+token, nil); got != http.StatusConflict {
		t.Errorf("agent of a blocked device: %d", got)
	}
	if got := status("/ws/remote-viewer/dev2", operator); got != http.StatusSwitchingProtocols {
		t.Errorf("viewer of a device without a block: %d", got)
	}
	unreadable.Store(true)
	if got := status("/ws/remote-viewer/dev2", operator); got != http.StatusInternalServerError {
		t.Errorf("viewer with an unreadable block: %d", got)
	}
	token, _ = svc.IssueRemoteAgentToken("dev2")
	if got := status("/ws/remote-agent/dev2?token="+token, nil); got != http.StatusInternalServerError {
		t.Errorf("agent with an unreadable block: %d", got)
	}
}
