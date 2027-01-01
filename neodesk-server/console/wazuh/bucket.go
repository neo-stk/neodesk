package wazuh

import (
	"context"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/wait"
)

// DefaultBudget is how many requests a connection sends a minute when it
// names no budget of its own. Wazuh's API takes 300 a minute from all its
// users together and then blocks every one of them for the rest of the
// minute; 30 leaves room for the dashboard and everyone else.
const DefaultBudget = 30

// MaxBudget is the highest budget a connection may name: Wazuh's own
// limit.
const MaxBudget = 300

// bucket is a token bucket: perMinute tokens come back evenly over a
// minute, and up to perMinute are kept. Every request of a connection,
// to the API and to the indexer, takes one. The bucket lives in one
// process: each instance of a NeoDesk cluster has its own.
//
// When Wazuh answers 429 its limit was hit (by anyone), and it refuses
// every API user until its minute is over: block closes the bucket until
// then, so no request of the connection adds to it.
type bucket struct {
	mu        sync.Mutex
	perMinute int
	tokens    float64
	last      time.Time
	now       func() time.Time
	// closed is when a 429 lets requests through again, per target: a 429
	// of the indexer doesn't close the manager's API, nor the other way
	// round. The tokens are shared.
	closed map[string]time.Time
	// waiting is how many requests wait for a token now
	waiting int
}

// limitedError is a request that would have to wait for the end of a
// rate limit beyond its context's deadline.
type limitedError struct{ until time.Time }

func (e *limitedError) Error() string { return "Wazuh's rate limit" }

func newBucket(perMinute int, now func() time.Time) *bucket {
	if perMinute <= 0 {
		perMinute = DefaultBudget
	}
	return &bucket{perMinute: perMinute, tokens: float64(perMinute), last: now(), now: now, closed: map[string]time.Time{}}
}

// setRate changes the budget; the tokens kept stay, up to the new size.
func (b *bucket) setRate(perMinute int) {
	if perMinute <= 0 {
		perMinute = DefaultBudget
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refill()
	b.perMinute = perMinute
	if b.tokens > float64(perMinute) {
		b.tokens = float64(perMinute)
	}
}

func (b *bucket) refill() {
	now := b.now()
	if elapsed := now.Sub(b.last); elapsed > 0 {
		b.tokens += elapsed.Minutes() * float64(b.perMinute)
		if b.tokens > float64(b.perMinute) {
			b.tokens = float64(b.perMinute)
		}
	}
	b.last = now
}

// blockFor closes the bucket for one target for d (a 429) and answers
// until when. A shorter block than one already there changes nothing.
func (b *bucket) blockFor(target string, d time.Duration) time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	until := b.now().Add(d)
	if until.After(b.closed[target]) {
		b.closed[target] = until
	}
	return b.closed[target]
}

// reserveFor takes a token for a request to one target and says how long
// to wait before using it: zero when one was there and the bucket is open.
// The token is taken either way, so requests that wait are served in order.
func (b *bucket) reserveFor(target string) (time.Duration, time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refill()
	b.tokens--
	var d time.Duration
	if b.tokens < 0 {
		d = time.Duration(-b.tokens / float64(b.perMinute) * float64(time.Minute))
	}
	if shut := b.closed[target].Sub(b.now()); shut > d {
		d = shut
	}
	return d, b.closed[target]
}

// giveBack returns a token a request that waited did not use.
func (b *bucket) giveBack() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tokens++
}

// WaitFor takes a token for a request to one target, waiting for it when
// the budget is used up or a rate limit closed the bucket, and answers how
// long it waited. It gives up when ctx ends, and at once with a
// *limitedError when a rate limit lasts longer than ctx may wait. A request
// that wakes looks again: a 429 that came while it waited closes the bucket
// for it too.
//
// Only the target's own rate limit holds it.
func (b *bucket) WaitFor(ctx context.Context, target string) (time.Duration, error) {
	d, closed := b.reserveFor(target)
	var waited time.Duration
	for d > 0 {
		if deadline, ok := ctx.Deadline(); ok && closed.After(b.now()) && deadline.Before(closed) {
			b.giveBack()
			return waited, &limitedError{until: closed}
		}
		if err := b.sleep(ctx, d); err != nil {
			b.giveBack()
			return waited, err
		}
		waited += d
		b.mu.Lock()
		closed = b.closed[target]
		d = closed.Sub(b.now())
		b.mu.Unlock()
	}
	return waited, nil
}

func (b *bucket) sleep(ctx context.Context, d time.Duration) error {
	b.mu.Lock()
	b.waiting++
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.waiting--
		b.mu.Unlock()
	}()
	return wait.Sleep(ctx, d)
}

// closedUntil is when a rate limit Wazuh set ends; in the past when none
// holds.
func (b *bucket) closedUntil() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.closed[TargetAPI]
}

// Waiting is how many requests wait for a token now.
func (b *bucket) Waiting() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.waiting
}
