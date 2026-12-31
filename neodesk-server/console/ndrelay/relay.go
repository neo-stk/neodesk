// Package ndrelay is the agent's connection to the console
// (services/bdRelay.js of the old console): the signal socket
// /ws/nd-signal each NeoDesk agent keeps open, through which the
// console asks the agent for things (RequestFromDevice).
//
// The open signal sockets live in this process only, as they did in Node.
package ndrelay

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ws"
	"github.com/neodeskapp/neodesk/neodesk-server/logging"
)

// The limits of the old relay.
const (
	// MaxRelayPerIP is how many signal sockets one address may hold. The
	// address is the client's as the console's TRUST_PROXY setting gives it
	// (ws.Upgrade.ClientIP).
	MaxRelayPerIP = 10
	// SignalMaxPayload is the largest message on a signal socket.
	SignalMaxPayload = 64 << 10
	// CleanupInterval is how often dead sockets are dropped.
	CleanupInterval = 30 * time.Second
	// RequestTimeout is how long RequestFromDevice waits by default.
	RequestTimeout = 15 * time.Second
	// PingInterval is how often a signal socket is pinged; one that left
	// two pings in a row unanswered is dropped (ws.Conn.Heartbeat).
	PingInterval = 30 * time.Second
)

// Clock is the time the relay sees: the old code's Date.now and setTimeout.
type Clock interface {
	Now() time.Time
	// AfterFunc calls f once after d in its own goroutine, unless the
	// timer is stopped first.
	AfterFunc(d time.Duration, f func()) Timer
}

// Timer is a pending AfterFunc.
type Timer interface {
	// Stop prevents the call; it reports whether it did.
	Stop() bool
}

type realClock struct{}

func (realClock) Now() time.Time                            { return time.Now() }
func (realClock) AfterFunc(d time.Duration, f func()) Timer { return time.AfterFunc(d, f) }

// Options configure the service.
type Options struct {
	// VerifyDevice checks the token a device presents on the signal
	// socket (verifyDeviceWsAuth; authn.Service.VerifyDeviceWSAuth). An
	// error closes the socket with 4500 "Auth error".
	VerifyDevice func(ctx context.Context, deviceID, token string) (bool, error)
	// Clock is real time when nil.
	Clock Clock
	// Random is crypto/rand when nil: request ids.
	Random io.Reader
	// PingInterval overrides PingInterval (tests).
	PingInterval time.Duration
}

// Service holds the agents' signal sockets.
type Service struct {
	opts  Options
	clock Clock
	perIP *ws.AddrCounter

	mu      sync.Mutex
	online  orderedMap[*ws.Conn]
	pending map[string]*pendingRequest
}

// New returns the service. Register adds its socket, Run its sweep.
func New(opts Options) *Service {
	if opts.Clock == nil {
		opts.Clock = realClock{}
	}
	if opts.Random == nil {
		opts.Random = rand.Reader
	}
	if opts.PingInterval <= 0 {
		opts.PingInterval = PingInterval
	}
	return &Service{
		opts: opts, clock: opts.Clock, perIP: ws.NewAddrCounter(),
		online: newOrderedMap[*ws.Conn](), pending: map[string]*pendingRequest{},
	}
}

func (s *Service) nowMillis() int64 { return s.clock.Now().UnixMilli() }

// randomUUID is crypto.randomUUID(): a version 4 UUID in lower case.
func (s *Service) randomUUID() string {
	b := make([]byte, 16)
	if _, err := io.ReadFull(s.opts.Random, b); err != nil {
		panic(fmt.Sprintf("ndrelay: random source failed: %v", err))
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b)
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// Run drops dead sockets every CleanupInterval until ctx ends (the
// "nd-relay session cleanup" job).
func (s *Service) Run(ctx context.Context) {
	var mu sync.Mutex
	var timer Timer
	var arm func()
	arm = func() {
		mu.Lock()
		defer mu.Unlock()
		if ctx.Err() != nil {
			return
		}
		timer = s.clock.AfterFunc(CleanupInterval, func() {
			if ctx.Err() != nil {
				return
			}
			s.Cleanup()
			arm()
		})
	}
	arm()
	<-ctx.Done()
	mu.Lock()
	if timer != nil {
		timer.Stop()
	}
	mu.Unlock()
}

// Cleanup is one sweep: devices whose signal socket is no longer open are
// forgotten.
func (s *Service) Cleanup() {
	s.mu.Lock()
	defer s.mu.Unlock()
	var dead []string
	s.online.each(func(id string, c *ws.Conn) {
		if !c.Open() {
			dead = append(dead, id)
		}
	})
	for _, id := range dead {
		s.online.delete(id)
	}
}

// Counts are the numbers of listed signal sockets and pending requests,
// for tests.
func (s *Service) Counts() (online, requests int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.online.len(), len(s.pending)
}

// stringify is JSON.stringify for the messages the relay sends.
func stringify(v any) (string, error) {
	b, err := httpx.Marshal(v)
	return string(b), err
}

func logf(format string, args ...any) { logging.Logf("console", format, args...) }

// orderedMap is a JavaScript Map: keys keep the order they were first
// set in; setting a key again keeps its place.
type orderedMap[V any] struct {
	keys []string
	vals map[string]V
}

func newOrderedMap[V any]() orderedMap[V] { return orderedMap[V]{vals: map[string]V{}} }

func (m *orderedMap[V]) get(k string) (V, bool) {
	v, ok := m.vals[k]
	return v, ok
}

func (m *orderedMap[V]) set(k string, v V) {
	if _, ok := m.vals[k]; !ok {
		m.keys = append(m.keys, k)
	}
	m.vals[k] = v
}

func (m *orderedMap[V]) delete(k string) {
	if _, ok := m.vals[k]; !ok {
		return
	}
	delete(m.vals, k)
	for i, key := range m.keys {
		if key == k {
			m.keys = append(m.keys[:i], m.keys[i+1:]...)
			return
		}
	}
}

func (m *orderedMap[V]) len() int { return len(m.keys) }

// each calls f for every entry in order; f must not change the map.
func (m *orderedMap[V]) each(f func(k string, v V)) {
	for _, k := range append([]string(nil), m.keys...) {
		if v, ok := m.vals[k]; ok {
			f(k, v)
		}
	}
}
