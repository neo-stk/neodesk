package ratelimit

import (
	"math"
	"sync"
)

// ConnLimiter limits the number of concurrent connections per IP address.
// Used to prevent a single IP from exhausting relay resources. An IPv6
// address counts as its /64, as in IPLimiter.
type ConnLimiter struct {
	mu      sync.Mutex
	active  map[string]int32
	maxConn int32
}

// NewConnLimiter creates a connection limiter with the given max connections
// per IP, none below 0.
func NewConnLimiter(maxPerIP int) *ConnLimiter {
	return &ConnLimiter{
		active:  make(map[string]int32),
		maxConn: int32(min(max(maxPerIP, 0), math.MaxInt32)),
	}
}

// Acquire attempts to register a new connection from the given IP.
// Returns true if the connection is allowed, false if the IP is at its limit.
func (l *ConnLimiter) Acquire(ip string) bool {
	ip = AddressKey(ip)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.active[ip] >= l.maxConn {
		return false
	}
	l.active[ip]++
	return true
}

// Release decrements the active connection count for the given IP.
// Must be called when a relay connection closes.
func (l *ConnLimiter) Release(ip string) {
	ip = AddressKey(ip)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.active[ip]--
	if l.active[ip] <= 0 {
		delete(l.active, ip)
	}
}

// AtLimit reports whether ip already holds as many connections as it may, so
// the next Acquire would be refused. It changes no counter.
func (l *ConnLimiter) AtLimit(ip string) bool {
	ip = AddressKey(ip)
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.active[ip] >= l.maxConn
}

// TotalActive returns the total number of active connections across all IPs.
func (l *ConnLimiter) TotalActive() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	total := 0
	for _, v := range l.active {
		total += int(v)
	}
	return total
}
