// Package ratelimit implements IP-based rate limiting for the NeoDesk server.
// It uses a sliding window approach: each IP tracks a list of timestamps.
// If the number of events in the window exceeds the limit, new events are rejected.
package ratelimit

import (
	"net/netip"
	"slices"
	"sync"
	"time"
)

// IPLimiter tracks registration attempts per IP address using a sliding window.
type IPLimiter struct {
	mu      sync.Mutex
	entries map[string]*ipEntry
	limit   int           // Max events per window
	window  time.Duration // Sliding window duration
	cleanup time.Duration // How often to clean stale entries
	stopCh  chan struct{}
	stopped bool
	// maxEntries is the most addresses kept at once (see makeRoom).
	maxEntries int
}

// defaultMaxEntries is how many addresses a limiter keeps at most. A flood
// of new source addresses (forged UDP sources, IPv6 networks) would
// otherwise grow the map without bound until the next cleanup.
const defaultMaxEntries = 100_000

// evictionTries is how many entries makeRoom looks at for a stale one
// before it drops one that was never refused.
const evictionTries = 16

type ipEntry struct {
	timestamps []time.Time
	blocked    bool // Temporarily blocked (too many attempts)
}

// AddressKey is the key an address counts under. An IPv6 address counts
// as its /64 network: one host commonly has a whole /64, and a new address
// for every request would otherwise never be limited. IPv4, also written
// as IPv6, and text that is no address stay as they are.
func AddressKey(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil || !addr.Is6() || addr.Is4In6() {
		return ip
	}
	network, err := addr.WithZone("").Prefix(64)
	if err != nil {
		return ip
	}
	return network.String()
}

// NewIPLimiter creates a new IP rate limiter.
//
// Parameters:
//   - limit: maximum number of events allowed per window
//   - window: sliding window duration
//   - cleanup: how often stale entries are removed
func NewIPLimiter(limit int, window, cleanup time.Duration) *IPLimiter {
	l := &IPLimiter{
		entries: make(map[string]*ipEntry),
		limit:   limit,
		window:  window,
		cleanup: cleanup,
		stopCh:  make(chan struct{}),

		maxEntries: defaultMaxEntries,
	}
	go l.cleanupLoop()
	return l
}

// Allow checks if an event from the given IP should be allowed.
// Returns true if the IP is within the rate limit, false if blocked.
// An IPv6 address counts as its /64, here and in the other methods.
//
// A limit of 0 (or negative) disables rate limiting entirely; every call
// returns true. This is useful for deployments behind a single corporate
// NAT where many devices legitimately share one public IP.
func (l *IPLimiter) Allow(ip string) bool {
	if l == nil || l.limit <= 0 {
		return true
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	now := time.Now()
	cutoff := now.Add(-l.window)

	key := AddressKey(ip)
	entry, ok := l.entries[key]
	if !ok {
		l.makeRoom(cutoff)
		entry = &ipEntry{}
		l.entries[key] = entry
	}

	// Remove expired timestamps
	fresh := entry.timestamps[:0]
	for _, ts := range entry.timestamps {
		if ts.After(cutoff) {
			fresh = append(fresh, ts)
		}
	}
	entry.timestamps = fresh

	// Check if over limit
	if len(entry.timestamps) >= l.limit {
		if !entry.blocked {
			entry.blocked = true
		}
		return false
	}

	// Allow and record
	entry.blocked = false
	entry.timestamps = append(entry.timestamps, now)
	return true
}

// makeRoom drops one entry when the limiter holds maxEntries: an address
// without events in the window if one of the first it looks at has none,
// else one that was never refused, else any. A refused address stays as
// long as there is another to drop. Map order picks the entries at random.
// The caller holds l.mu.
func (l *IPLimiter) makeRoom(cutoff time.Time) {
	if l.maxEntries <= 0 || len(l.entries) < l.maxEntries {
		return
	}
	victim, tries := "", 0
	for key, entry := range l.entries {
		stale := true
		for _, ts := range entry.timestamps {
			if ts.After(cutoff) {
				stale = false
				break
			}
		}
		if stale {
			victim = key
			break
		}
		if victim == "" || !entry.blocked {
			victim = key
		}
		if tries++; tries >= evictionTries && !entry.blocked {
			break
		}
	}
	delete(l.entries, victim)
}

// IsBlocked returns true if the IP is currently rate-limited.
func (l *IPLimiter) IsBlocked(ip string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()

	entry, ok := l.entries[AddressKey(ip)]
	if !ok {
		return false
	}

	// Prune expired timestamps
	now := time.Now()
	cutoff := now.Add(-l.window)
	fresh := entry.timestamps[:0]
	for _, ts := range entry.timestamps {
		if ts.After(cutoff) {
			fresh = append(fresh, ts)
		}
	}
	entry.timestamps = fresh

	return len(entry.timestamps) >= l.limit
}

// Limit is the number of events an address may have per window; 0 or less
// means the limiter allows everything.
func (l *IPLimiter) Limit() int {
	if l == nil {
		return 0
	}
	return l.limit
}

// Count returns the number of events in the current window for an IP.
func (l *IPLimiter) Count(ip string) int {
	l.mu.Lock()
	defer l.mu.Unlock()

	entry, ok := l.entries[AddressKey(ip)]
	if !ok {
		return 0
	}

	cutoff := time.Now().Add(-l.window)
	count := 0
	for _, ts := range entry.timestamps {
		if ts.After(cutoff) {
			count++
		}
	}
	return count
}

// Stop halts the background cleanup goroutine.
func (l *IPLimiter) Stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.stopped {
		l.stopped = true
		close(l.stopCh)
	}
}

// cleanupLoop periodically removes entries that have no recent activity.
func (l *IPLimiter) cleanupLoop() {
	ticker := time.NewTicker(l.cleanup)
	defer ticker.Stop()

	for {
		select {
		case <-l.stopCh:
			return
		case <-ticker.C:
			l.prune()
		}
	}
}

// prune removes IP entries with no timestamps in the current window.
func (l *IPLimiter) prune() {
	l.mu.Lock()
	defer l.mu.Unlock()

	cutoff := time.Now().Add(-l.window)
	for ip, entry := range l.entries {
		if !slices.ContainsFunc(entry.timestamps, func(ts time.Time) bool { return ts.After(cutoff) }) {
			delete(l.entries, ip)
		}
	}
}
