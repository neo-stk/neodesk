package signal

import (
	"log"
	"net"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/ratelimit"
)

// The TCP connections of an address are limited per minute, which stops a
// flood before it costs a key exchange. Normal use opens many: each session
// takes one or two of the caller and one of the device, and so does each
// connection through a tunnel, for everybody behind a shared address
// together. So an address that proved itself gets knownConnsPerLimit times
// the limit (SIGNAL_RATE_LIMIT_PER_IP), and only the others the limit
// itself.
const (
	knownConnsPerLimit = 60
	// knownAddressTTL is how long an address stays known after its last
	// session.
	knownAddressTTL = time.Hour
	// maxKnownAddresses caps the memory of the list.
	maxKnownAddresses = 10000
	// knownEvictionTries is how many entries note looks at for the oldest
	// one when the list is full.
	knownEvictionTries = 16
)

// knownAddresses are the addresses a session was started or answered from
// over TCP. A TCP connection shows that its sender is at the address, which
// a UDP packet doesn't, so a registration alone never puts one here. An
// IPv6 address counts as its /64, as in the limiters.
type knownAddresses struct {
	mu   sync.Mutex
	seen map[string]time.Time
	max  int
	ttl  time.Duration
}

func newKnownAddresses(ttl time.Duration, max int) *knownAddresses {
	return &knownAddresses{seen: make(map[string]time.Time), max: max, ttl: ttl}
}

// note makes host known from now on, or longer known. When the list is
// full, an expired entry makes room, or the oldest of a few.
func (k *knownAddresses) note(host string, now time.Time) {
	key := ratelimit.AddressKey(host)
	k.mu.Lock()
	defer k.mu.Unlock()
	if _, ok := k.seen[key]; !ok && len(k.seen) >= k.max {
		victim, oldest, tries := "", time.Time{}, 0
		for other, at := range k.seen {
			if victim == "" || at.Before(oldest) {
				victim, oldest = other, at
			}
			if tries++; tries >= knownEvictionTries || now.Sub(oldest) >= k.ttl {
				break
			}
		}
		delete(k.seen, victim)
	}
	k.seen[key] = now
}

// has reports whether host is known.
func (k *knownAddresses) has(host string, now time.Time) bool {
	key := ratelimit.AddressKey(host)
	k.mu.Lock()
	defer k.mu.Unlock()
	at, ok := k.seen[key]
	if ok && now.Sub(at) >= k.ttl {
		delete(k.seen, key)
		return false
	}
	return ok
}

// noteCallerAddress makes the address of a caller known whose session the
// server admitted over TCP. A controller-only client without an identity
// (ALLOW_LEGACY_OUTBOUND) proves nothing.
func (s *Server) noteCallerAddress(addr *net.UDPAddr, initiatorID string) {
	if addr == nil || isLegacyOutboundInitiator(initiatorID) {
		return
	}
	s.known.note(addr.IP.String(), time.Now())
}

// noteDeviceAddress makes the address of a device known that answered a
// pending session over TCP from the address it is registered at.
func (s *Server) noteDeviceAddress(targetID string, addr *net.UDPAddr) {
	if s.senderSpeaksForPeer(targetID, addr) {
		s.known.note(addr.IP.String(), time.Now())
	}
}

// allowSignalConnection counts a new TCP connection from clientHost and
// reports whether the server takes it.
func (s *Server) allowSignalConnection(clientHost string) bool {
	if s.limiter.Limit() <= 0 {
		return true
	}
	now := time.Now()
	limit, allowed := s.limiter.Limit(), false
	if s.known.has(clientHost, now) {
		limit = s.knownLimiter.Limit()
		allowed, _ = s.knownLimiter.Allow(ratelimit.AddressKey(clientHost), now)
	} else {
		allowed = s.limiter.Allow(signalLimiterKey("conn", clientHost, ""))
	}
	if !allowed {
		if record, suppressed := s.connRefusals.note(ratelimit.AddressKey(clientHost), now); record {
			log.Printf("[signal] Connection from %s refused: more than %d in a minute (SIGNAL_RATE_LIMIT_PER_IP), %d more since the last line",
				clientHost, limit, suppressed)
		}
	}
	return allowed
}
