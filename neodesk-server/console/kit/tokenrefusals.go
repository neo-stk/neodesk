package kit

import (
	"context"
	"strconv"
	"sync"
	"time"
)

// TokenRefusals keeps track of device requests whose access token was
// refused (RequireDeviceToken), by address. Someone trying tokens shows
// up three ways: a log line per address and minute that says how many
// more there were, a count in the metrics, and, when an address reaches
// DeviceTokenRefusalLimit refusals within DeviceTokenRefusalWindow, one
// call of the limit function (an audit entry and a security event) per
// window. A token the server couldn't look up (its database failed) is no
// refusal: it is counted and logged apart and never reaches the limit.
type TokenRefusals struct {
	mu     sync.Mutex
	byAddr map[string]*tokenWindow
	// failures is the window of the lookups that failed
	failures tokenWindow
	now      func() time.Time
	log      *Logger
	// count is told about every refusal, failed says a lookup failed (the
	// metrics); nil counts none
	count func(failed bool)
	// limit is told when an address reaches the limit, overflow when the
	// tracker counted it in its overflow bucket (more addresses than it
	// keeps apart); nil tells nobody
	limit func(ctx context.Context, address string, refusals int, overflow bool)
}

// tokenWindow is what one address did in its window.
type tokenWindow struct {
	start    time.Time
	refusals int
	// logged is when its last log line was written; skipped counts the
	// refusals since without a line
	logged  time.Time
	skipped int
}

// The limit of refused device tokens: as many as the sign-in lockout's
// failed attempts, in its window.
const (
	DeviceTokenRefusalLimit  = 10
	DeviceTokenRefusalWindow = 15 * time.Minute
	// tokenLogEvery is how often one address gets a log line
	tokenLogEvery = time.Minute
	// maxTokenAddresses is how many addresses are kept apart. Past it,
	// the addresses whose window passed go; a new address then counts in
	// the overflow bucket, together with every other one that didn't fit.
	maxTokenAddresses = 10000
)

// overflowAddress is the key of the overflow bucket.
const overflowAddress = "*"

// NewTokenRefusals returns the tracker. count and limit may be nil; a nil
// log logs nothing, a nil now is time.Now.
func NewTokenRefusals(log *Logger, now func() time.Time, count func(failed bool),
	limit func(ctx context.Context, address string, refusals int, overflow bool)) *TokenRefusals {
	if now == nil {
		now = time.Now
	}
	return &TokenRefusals{byAddr: map[string]*tokenWindow{}, now: now, log: log, count: count, limit: limit}
}

// Note counts a refused device token from address, for why ("Invalid or
// unbound access token"); failed says the lookup failed.
func (t *TokenRefusals) Note(ctx context.Context, address, why string, failed bool) {
	if t == nil {
		return
	}
	if t.count != nil {
		t.count(failed)
	}
	now := t.now()
	t.mu.Lock()
	if failed {
		line, skipped := t.failures.line(now)
		t.mu.Unlock()
		if line && t.log != nil {
			t.log.Warn("Could not check a device token" + more(skipped) + ": " + why)
		}
		return
	}
	key := address
	w := t.byAddr[key]
	if w == nil && len(t.byAddr) >= maxTokenAddresses {
		for a, old := range t.byAddr {
			if a != overflowAddress && now.Sub(old.start) >= DeviceTokenRefusalWindow {
				delete(t.byAddr, a)
			}
		}
		if len(t.byAddr) >= maxTokenAddresses {
			key = overflowAddress
			w = t.byAddr[key]
		}
	}
	if w == nil {
		w = &tokenWindow{start: now}
		t.byAddr[key] = w
	}
	if now.Sub(w.start) >= DeviceTokenRefusalWindow {
		// a new window; the log lines go on by their own minute
		w.start, w.refusals = now, 0
	}
	w.refusals++
	refusals := w.refusals
	line, skipped := w.line(now)
	t.mu.Unlock()
	if line && t.log != nil {
		if key == overflowAddress {
			t.log.Warn("Refused a device token from " + address + ", one of more addresses than are told apart" + more(skipped) + ": " + why)
		} else {
			t.log.Warn("Refused a device token from " + address + more(skipped) + ": " + why)
		}
	}
	if refusals == DeviceTokenRefusalLimit && t.limit != nil {
		t.limit(ctx, address, refusals, key == overflowAddress)
	}
}

// line reports whether the window writes a log line now, with how many
// went without one since the last.
func (w *tokenWindow) line(now time.Time) (bool, int) {
	if now.Sub(w.logged) < tokenLogEvery {
		w.skipped++
		return false, 0
	}
	skipped := w.skipped
	w.logged, w.skipped = now, 0
	return true, skipped
}

func more(skipped int) string {
	if skipped == 0 {
		return ""
	}
	return " (" + strconv.Itoa(skipped) + " more since the last line)"
}

// RateRefusals logs the requests the console's rate limits refuse (429):
// a line per address and limiter a minute that says how many more there
// were, and a count in the metrics. It keeps maxTokenAddresses keys apart
// and counts the rest in one overflow bucket; when they are used up, the
// keys whose last line is a minute old go.
type RateRefusals struct {
	mu    sync.Mutex
	byKey map[string]*tokenWindow
	now   func() time.Time
	log   *Logger
	count func(limiter string)
}

// NewRateRefusals returns the logger; count may be nil.
func NewRateRefusals(log *Logger, now func() time.Time, count func(limiter string)) *RateRefusals {
	if now == nil {
		now = time.Now
	}
	return &RateRefusals{byKey: map[string]*tokenWindow{}, now: now, log: log, count: count}
}

// Note counts a request of address the limiter refused.
func (r *RateRefusals) Note(address, limiter string) {
	if r == nil {
		return
	}
	if r.count != nil {
		r.count(limiter)
	}
	now := r.now()
	key := limiter + "|" + address
	r.mu.Lock()
	w := r.byKey[key]
	if w == nil && len(r.byKey) >= maxTokenAddresses {
		for k, old := range r.byKey {
			if now.Sub(old.logged) >= tokenLogEvery {
				delete(r.byKey, k)
			}
		}
		if len(r.byKey) >= maxTokenAddresses {
			key = limiter + "|" + overflowAddress
			w = r.byKey[key]
		}
	}
	if w == nil {
		w = &tokenWindow{}
		r.byKey[key] = w
	}
	line, skipped := w.line(now)
	r.mu.Unlock()
	if line && r.log != nil {
		r.log.Warn("Rate limit " + limiter + " refused a request from " + address + more(skipped))
	}
}
