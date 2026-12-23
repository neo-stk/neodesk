package neopbx

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// eventsPBX stands in for NeoPBX with its live state and events socket.
type eventsPBX struct {
	*httptest.Server
	stateReads atomic.Int32
	dials      atomic.Int32
	conns      chan *websocket.Conn

	mu    sync.Mutex
	calls string
	// old answers the socket with 404, as a NeoPBX without it does
	old bool
}

const ringingAt31 = `{"id":"c-1","state":"ringing","direction":"inbound","from":{"number":"+493023125700"},"to":{},"ringing_device_ids":["31"],"started_at":"2026-12-06T10:00:00Z"}`

func newEventsPBX(t *testing.T) *eventsPBX {
	p := &eventsPBX{conns: make(chan *websocket.Conn, 4)}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		p.mu.Lock()
		calls, old := p.calls, p.old
		p.mu.Unlock()
		switch r.URL.Path {
		case "/api/call-control/state":
			p.stateReads.Add(1)
			_, _ = w.Write([]byte(`{"success":true,"data":{"calls":[` + calls + `],"devices":[{"id":"31","extension_id":"3"}]}}`))
		case eventsPath:
			p.dials.Add(1)
			if old {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			ctx := conn.CloseRead(context.Background())
			p.conns <- conn
			<-ctx.Done()
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(p.Close)
	return p
}

func (p *eventsPBX) set(calls string) {
	p.mu.Lock()
	p.calls = calls
	p.mu.Unlock()
}

// follow starts a cache's Run against p and waits until its socket is
// open and the state read.
func follow(t *testing.T, p *eventsPBX) (*StateCache, *Client, *websocket.Conn) {
	t.Helper()
	cache := NewStateCache(time.Millisecond, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); cache.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	c := &Client{Base: p.URL, Token: "tok", HTTP: p.Client()}
	if _, err := cache.Get(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	var conn *websocket.Conn
	select {
	case conn = <-p.conns:
	case <-time.After(10 * time.Second):
		t.Fatal("no socket was opened")
	}
	eventually(t, "the socket's state is read", func() bool { _, ok := cache.feed.state(c); return ok })
	return cache, c, conn
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("never: %s", what)
		}
	}
}

func send(t *testing.T, conn *websocket.Conn, text string) {
	t.Helper()
	if err := conn.Write(context.Background(), websocket.MessageText, []byte(text)); err != nil {
		t.Fatal(err)
	}
}

// rings is how many calls ring at extension 3.
func rings(t *testing.T, s *StateCache, c *Client) int {
	t.Helper()
	calls, err := s.Get(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	return len(At(calls, "3", "200"))
}

func TestCallsComeFromTheEventsSocket(t *testing.T) {
	p := newEventsPBX(t)
	s, c, conn := follow(t, p)
	reads := p.stateReads.Load()
	send(t, conn, `{"type":"call.ringing","data":`+ringingAt31+`}`)
	eventually(t, "the call rings", func() bool { return rings(t, s, c) == 1 })
	send(t, conn, `{"type":"call.answered","data":{"id":"c-1","state":"talking","direction":"inbound"}}`)
	eventually(t, "the answered call goes", func() bool { return rings(t, s, c) == 0 })
	if got := p.stateReads.Load(); got != reads {
		t.Errorf("the state was read %d times beside the socket", got-reads)
	}
	// NeoPBX left events out: the state has them
	p.set(ringingAt31)
	send(t, conn, `{"type":"resync"}`)
	eventually(t, "the state is read again", func() bool { return rings(t, s, c) == 1 })
}

func TestALostSocketFallsBackToReadingTheState(t *testing.T) {
	p := newEventsPBX(t)
	s, c, conn := follow(t, p)
	p.set(ringingAt31)
	_ = conn.CloseNow()
	eventually(t, "the call shows without the socket", func() bool { return rings(t, s, c) == 1 })
	if got := p.dials.Load(); got != 1 {
		t.Errorf("the socket was opened %d times without a pause", got)
	}
	// A save of the settings tries again at once
	s.Reset()
	eventually(t, "the socket opens again", func() bool { rings(t, s, c); return p.dials.Load() == 2 })
}

func TestANeoPBXWithoutTheSocketIsAskedForTheState(t *testing.T) {
	p := newEventsPBX(t)
	p.old, p.calls = true, ringingAt31
	s := NewStateCache(time.Millisecond, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.Run(ctx) }()
	defer func() { cancel(); <-done }()
	c := &Client{Base: p.URL, Token: "tok", HTTP: p.Client()}
	eventually(t, "the socket is tried", func() bool { return rings(t, s, c) == 1 && p.dials.Load() == 1 })
	for range 20 {
		time.Sleep(2 * time.Millisecond)
		if rings(t, s, c) != 1 {
			t.Fatal("the call went away")
		}
	}
	if got := p.dials.Load(); got != 1 {
		t.Errorf("the missing socket was tried %d times", got)
	}
}

// Another token, as after a save on another instance, never gets what the
// socket of the one before told.
func TestTheSocketBelongsToItsToken(t *testing.T) {
	p := newEventsPBX(t)
	p.calls = ringingAt31
	s, c, _ := follow(t, p)
	other := &Client{Base: c.Base, Token: "revoked", HTTP: c.HTTP}
	if calls, err := s.Get(context.Background(), other); CodeOf(err) != FailSignIn || err == nil {
		t.Errorf("another token got %v, %v", calls, err)
	}
}
