package clientaudit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/neodeskapp/neodesk/neodesk-server/cluster"
)

// The client gives every report a nonce and posts it again, with the same
// nonce, after a transport error, a 5xx or a 2xx with an error body (its
// post_audit_async, for at most two minutes). When the first post was
// stored but its answer got lost, the retry must not store the report a
// second time (#914). Nonces remembers the nonces of the reports taken.
// The API server and the console of one process share one, and the
// instances of an installation share what they remember through the KV
// (Share), so a retry is dropped wherever it lands (#1137).
//
// A nonce is first claimed (pending) while its report is written, and
// committed once the write succeeded; only a committed nonce answers a
// retry as stored, so a retry never hears "stored" for a report whose
// write then fails. A retry that meets a pending claim waits for its
// outcome, at most NonceWait, and otherwise gets a retryable answer.
//
// A report without a nonce (a stock RustDesk client) is stored each time.

// NonceWindow is how long a committed nonce is remembered, from its
// commit; the client stops retrying after two minutes.
const NonceWindow = 5 * time.Minute

// NonceWait is the longest a retry waits for the outcome of a pending
// claim of its nonce.
const NonceWait = 5 * time.Second

// maxNonces bounds the memory. At the limit a report is stored without a
// claim: a retry of it could then be stored twice, but no report is
// refused for want of memory. Committed nonces expire in commit order, so
// the limit holds only while more than maxNonces reports arrive within
// NonceWindow.
const maxNonces = 100_000

// pendingFor is how long the shared store holds a nonce whose report is
// being written. An instance that stops in the middle leaves it; a retry
// after that stores the report.
const pendingFor = time.Minute

// sharedEvery is how often a retry looks whether another instance has
// written its report.
const sharedEvery = 200 * time.Millisecond

// storedValue marks a nonce in the shared store whose report is stored; a
// pending one has its claim's own token.
const storedValue = "stored"

// maxNonceWaiters bounds the requests that wait for another request's
// claim at once; past it a duplicate gets the retryable answer at once
// instead of holding a request and a timer for up to NonceWait.
const maxNonceWaiters = 64

// Outcome is what a claim found.
type Outcome int

const (
	// Take: store the report (and Commit or Release the claim).
	Take Outcome = iota
	// Stored: a report with this nonce was stored within NonceWindow;
	// answer as stored without storing it again.
	Stored
	// Busy: another request with this nonce is still writing it; answer
	// with a retryable error.
	Busy
)

type nonceEntry struct {
	id        uint64
	committed time.Time // zero while pending
	done      chan struct{}
}

type expiry struct {
	key string
	id  uint64
	at  time.Time
}

// Nonces is the memory of the nonces of reports taken.
type Nonces struct {
	mu    sync.Mutex
	seen  map[string]*nonceEntry
	queue []expiry // committed nonces, oldest commit first
	next  uint64
	now   func() time.Time
	wait  time.Duration
	max   int
	// waiting counts the requests waiting for another one's claim, at
	// most maxWaiters
	waiting    int
	maxWaiters int
	// kv is the store the instances share, nil for one instance
	kv cluster.KV
}

// NewNonces returns an empty memory.
func NewNonces() *Nonces {
	return &Nonces{seen: map[string]*nonceEntry{}, now: time.Now, wait: NonceWait, max: maxNonces, maxWaiters: maxNonceWaiters}
}

// Share makes the memory one with those of the other instances that use
// kv; nil keeps it to this process. Call it before the server serves.
func (n *Nonces) Share(kv cluster.KV) { n.kv = kv }

// Claim is one request's hold on a nonce. The zero Claim holds nothing:
// Commit and Release do nothing.
type Claim struct {
	n   *Nonces
	key string
	id  uint64
	// token is the claim's value in the shared store, or the one it may
	// have there when the store didn't answer; "" without one
	token string
}

func nonceKey(path, hostID, nonce string) string {
	return path + "\x00" + hostID + "\x00" + nonce
}

func sharedKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return "audit:nonce:" + hex.EncodeToString(sum[:])
}

// expire drops the committed nonces older than NonceWindow. It visits only
// expired entries (and stale queue items of nonces claimed again), never
// the whole memory. Callers hold mu.
func (n *Nonces) expire(now time.Time) {
	i := 0
	for ; i < len(n.queue) && now.Sub(n.queue[i].at) >= NonceWindow; i++ {
		q := n.queue[i]
		if e, ok := n.seen[q.key]; ok && e.id == q.id {
			delete(n.seen, q.key)
		}
	}
	// The expired head is dropped without copying the rest; its slots are
	// cleared first, so the backing array holds no expired key until
	// append moves the queue to a new one
	clear(n.queue[:i])
	n.queue = n.queue[i:]
}

// Claim takes the nonce of a report `path` from `hostID` before it is
// written. Take comes with a Claim to Commit after the write and Release
// otherwise (a deferred Release after Commit does nothing). A shared store
// that doesn't answer refuses no report: the claim then holds in this
// process only.
func (n *Nonces) Claim(ctx context.Context, path, hostID, nonce string) (Claim, Outcome) {
	if n == nil {
		return Claim{}, Take
	}
	c, outcome := n.claimHere(ctx, path, hostID, nonce)
	if n.kv == nil || c.n == nil {
		return c, outcome
	}
	switch outcome = n.claimShared(ctx, &c); outcome {
	case Stored:
		c.commitHere()
		return Claim{}, Stored
	case Busy:
		c.releaseHere()
		return Claim{}, Busy
	}
	return c, Take
}

// claimShared takes the nonce c holds here in the shared store too.
func (n *Nonces) claimShared(ctx context.Context, c *Claim) Outcome {
	token := uuid.NewString()
	until := time.Now().Add(n.wait)
	for {
		current, set, err := n.kv.SetNX(ctx, sharedKey(c.key), token, pendingFor)
		switch {
		case ctx.Err() != nil:
			// The store may have taken it without telling
			_ = n.kv.DelIf(context.WithoutCancel(ctx), sharedKey(c.key), token)
			return Busy
		case err != nil:
			// The store may have taken it without telling: Commit marks
			// the report stored there and Release clears it
			c.token = token
			return Take
		case set:
			c.token = token
			return Take
		case current == storedValue:
			return Stored
		case time.Now().After(until):
			return Busy
		}
		select {
		case <-ctx.Done():
			return Busy
		case <-time.After(sharedEvery):
		}
	}
}

// claimHere is Claim within this process.
func (n *Nonces) claimHere(ctx context.Context, path, hostID, nonce string) (Claim, Outcome) {
	nonce = strings.TrimSpace(nonce)
	if nonce == "" || len(nonce) > 128 {
		return Claim{}, Take
	}
	key := nonceKey(path, hostID, nonce)
	var timer <-chan time.Time
	for {
		n.mu.Lock()
		now := n.now()
		n.expire(now)
		e, ok := n.seen[key]
		switch {
		case !ok:
			if len(n.seen) >= n.max {
				n.mu.Unlock()
				return Claim{}, Take
			}
			n.next++
			n.seen[key] = &nonceEntry{id: n.next, done: make(chan struct{})}
			c := Claim{n: n, key: key, id: n.next}
			n.mu.Unlock()
			return c, Take
		case !e.committed.IsZero():
			n.mu.Unlock()
			return Claim{}, Stored
		}
		if n.waiting >= n.maxWaiters {
			n.mu.Unlock()
			return Claim{}, Busy
		}
		n.waiting++
		done := e.done
		n.mu.Unlock()
		if timer == nil {
			timer = time.After(n.wait)
		}
		var outcome Outcome
		waited := true
		select {
		case <-done:
			// committed or released: look again
			waited = false
		case <-timer:
			outcome = Busy
		case <-ctx.Done():
			outcome = Busy
		}
		n.mu.Lock()
		n.waiting--
		n.mu.Unlock()
		if waited {
			return Claim{}, outcome
		}
	}
}

// Commit marks the claimed nonce as stored, from now on for NonceWindow,
// here and in the shared store.
func (c Claim) Commit() {
	if c.token != "" {
		if err := c.n.kv.Set(context.Background(), sharedKey(c.key), storedValue, NonceWindow); err != nil {
			log.Printf("[audit] the shared store doesn't know that a device's report is stored; a retry on another instance after a minute stores it again: %v", err)
		}
	}
	c.commitHere()
}

func (c Claim) commitHere() {
	if c.n == nil {
		return
	}
	n := c.n
	n.mu.Lock()
	defer n.mu.Unlock()
	e, ok := n.seen[c.key]
	if !ok || e.id != c.id || !e.committed.IsZero() {
		return
	}
	e.committed = n.now()
	n.queue = append(n.queue, expiry{key: c.key, id: c.id, at: e.committed})
	close(e.done)
}

// Release gives up a claim whose report was not stored, so a retry stores
// it. It removes only this claim, and only while it is pending.
func (c Claim) Release() {
	if c.token != "" {
		// Its token is gone from the store once the report is committed
		_ = c.n.kv.DelIf(context.Background(), sharedKey(c.key), c.token)
	}
	c.releaseHere()
}

func (c Claim) releaseHere() {
	if c.n == nil {
		return
	}
	n := c.n
	n.mu.Lock()
	defer n.mu.Unlock()
	e, ok := n.seen[c.key]
	if !ok || e.id != c.id || !e.committed.IsZero() {
		return
	}
	delete(n.seen, c.key)
	close(e.done)
}
