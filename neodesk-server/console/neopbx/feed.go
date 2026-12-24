package neopbx

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// eventsPath is NeoPBX's events socket for programs, opened with the
// link's token. A NeoPBX older than the socket answers 404.
const eventsPath = "/ws/api-events"

const (
	// feedCheck is how often an open socket is pinged and looked at.
	feedCheck = 30 * time.Second
	// feedReread is how often the state is read again beside the events,
	// in case NeoPBX dropped one under load.
	feedReread = time.Minute
	// feedIdle closes the socket when nobody asked for calls this long.
	feedIdle = 2 * time.Minute
	// feedRetry is the wait after the first failure; it doubles up to
	// feedRetryMax, and an old NeoPBX waits that long at once.
	feedRetry    = 5 * time.Second
	feedRetryMax = 10 * time.Minute
	// maxFrame limits one event.
	maxFrame = 1 << 20
)

// feed keeps NeoPBX's live state from its events socket: Run holds one
// socket while people ask for their calls. While it is not live, whoever
// asks reads the state over HTTP as before.
type feed struct {
	now func() time.Time
	// want carries the client Run opens the socket with.
	want chan *Client

	mu sync.Mutex
	// of is whose state it is (feedKey), "" while no socket is open.
	of    string
	live  bool
	stop  context.CancelFunc
	calls map[string]liveCall
	owner map[string]string
	// asked is when somebody last asked for the state.
	asked time.Time
	// failures counts the sockets that failed in a row, next is when the
	// next one may open.
	failures int
	next     time.Time
}

func feedKey(c *Client) string { return c.Base + "\n" + c.Token }

// state is the live state as the events tell it; ok is false while the
// socket is not open for c. Then it asks Run to open one, unless the last
// one failed a moment ago.
func (f *feed) state(c *Client) (liveState, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	f.asked = now
	if f.of != "" && f.of != feedKey(c) {
		// The settings changed, perhaps on another instance
		f.stop()
		return liveState{}, false
	}
	if f.of == "" {
		if !now.Before(f.next) {
			select {
			case f.want <- c:
			default:
			}
		}
		return liveState{}, false
	}
	if !f.live {
		return liveState{}, false
	}
	var s liveState
	for _, call := range f.calls {
		s.Calls = append(s.Calls, call)
	}
	for id, ext := range f.owner {
		s.Devices = append(s.Devices, liveDevice{ID: id, ExtensionID: ext})
	}
	return s, true
}

// reset closes the socket and lets the next one open at once.
func (f *feed) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stop != nil {
		f.stop()
	}
	select {
	case <-f.want:
	default:
	}
	f.failures, f.next = 0, time.Time{}
}

// Run keeps NeoPBX's events socket open while people ask for their calls,
// until ctx ends.
func (s *StateCache) Run(ctx context.Context) {
	f := s.feed
	for {
		select {
		case <-ctx.Done():
			return
		case c := <-f.want:
			f.follow(ctx, c)
		}
	}
}

// follow holds one socket until it ends.
func (f *feed) follow(ctx context.Context, c *Client) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	f.mu.Lock()
	f.of, f.stop = feedKey(c), cancel
	f.mu.Unlock()
	err := f.read(ctx, c)
	stopped := ctx.Err() != nil

	f.mu.Lock()
	defer f.mu.Unlock()
	wasLive := f.live
	f.of, f.live, f.stop, f.calls, f.owner = "", false, nil, nil, nil
	if err == nil || stopped {
		return
	}
	if wasLive {
		f.failures = 0
	}
	wait := min(feedRetry<<min(f.failures, 10), feedRetryMax)
	if errors.Is(err, errNoSocket) {
		wait = feedRetryMax
	}
	f.failures++
	f.next = f.now().Add(wait)
}

// errNoSocket is a NeoPBX without the events socket.
var errNoSocket = errors.New("neopbx: no events socket")

// read opens the socket, reads the state and follows the events. It
// returns nil when nobody asks for the state any more.
func (f *feed) read(ctx context.Context, c *Client) error {
	conn, err := dialEvents(ctx, c)
	if err != nil {
		return err
	}
	defer func() { _ = conn.CloseNow() }()

	// The socket opens before the state is read, so no change falls
	// between the two: what happens meanwhile waits in frames
	frames := make(chan []byte, 1024)
	ended := make(chan error, 1)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		for {
			_, b, err := conn.Read(ctx)
			if err != nil {
				ended <- err
				return
			}
			select {
			case frames <- b:
			case <-ctx.Done():
				ended <- ctx.Err()
				return
			}
		}
	}()
	if err := f.load(ctx, c); err != nil {
		return err
	}
	check, reread := time.NewTicker(feedCheck), time.NewTicker(feedReread)
	defer check.Stop()
	defer reread.Stop()
	for {
		select {
		case err := <-ended:
			return err
		case b := <-frames:
			if f.apply(b) {
				if err := f.load(ctx, c); err != nil {
					return err
				}
			}
		case <-reread.C:
			if err := f.load(ctx, c); err != nil {
				return err
			}
		case <-check.C:
			f.mu.Lock()
			idle := f.now().Sub(f.asked) > feedIdle
			f.mu.Unlock()
			if idle {
				return nil
			}
			pctx, done := context.WithTimeout(ctx, Timeout)
			err := conn.Ping(pctx)
			done()
			if err != nil {
				return err
			}
		}
	}
}

// dialEvents opens the events socket with the link's HTTP client, so the
// address guard holds for it too and no redirect is followed.
func dialEvents(ctx context.Context, c *Client) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()
	client := *c.HTTP
	client.Timeout = 0
	conn, res, err := websocket.Dial(ctx, c.Base+eventsPath, &websocket.DialOptions{HTTPClient: &client,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + c.Token}, "User-Agent": {userAgent}}})
	if err != nil {
		if res != nil && res.StatusCode == http.StatusNotFound {
			return nil, errNoSocket
		}
		return nil, err
	}
	conn.SetReadLimit(maxFrame)
	return conn, nil
}

// load reads the whole state.
func (f *feed) load(ctx context.Context, c *Client) error {
	s, err := c.liveState(ctx)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls, f.owner = map[string]liveCall{}, map[string]string{}
	for _, call := range s.Calls {
		f.calls[call.ID] = call
	}
	for _, d := range s.Devices {
		f.owner[d.ID] = d.ExtensionID
	}
	f.live = true
	return nil
}

// apply takes one event; it reports whether the state has to be read
// again: NeoPBX left events out, or lost or found its phones.
func (f *feed) apply(b []byte) (again bool) {
	var ev struct {
		Type string          `json:"type"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(b, &ev) != nil {
		return true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case ev.Type == "resync" || ev.Type == "pbx.link":
		return true
	case ev.Type == "device.registration":
		var d liveDevice
		if json.Unmarshal(ev.Data, &d) != nil {
			return true
		}
		if d.ID != "" {
			f.owner[d.ID] = d.ExtensionID
		}
	case strings.HasPrefix(ev.Type, "call."):
		// Each event carries the whole call
		var call liveCall
		if json.Unmarshal(ev.Data, &call) != nil {
			return true
		}
		switch call.State {
		case "ringing", "routing":
			f.calls[call.ID] = call
		default:
			delete(f.calls, call.ID)
		}
	}
	return false
}
