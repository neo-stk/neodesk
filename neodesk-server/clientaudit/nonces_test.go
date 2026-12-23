package clientaudit

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/cluster"
)

func testNonces(now *time.Time) *Nonces {
	n := NewNonces()
	n.now = func() time.Time { return *now }
	n.wait = 2 * time.Second
	return n
}

// A client's retry of a report this listener stored is answered without
// being stored again (neo-stk/neodesk#914); a failed store lets the
// retry through, and a report without a nonce is always taken.
func TestARetriedReportIsTakenOnce(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	n := testNonces(&now)
	ctx := context.Background()
	c, got := n.Claim(ctx, "conn", "900100001", "a1")
	if got != Take {
		t.Fatal("the first report")
	}
	c.Commit()
	c.Release() // a deferred Release after Commit keeps the nonce
	if _, got := n.Claim(ctx, "conn", "900100001", "a1"); got != Stored {
		t.Fatalf("its retry: %v", got)
	}
	for _, other := range [][2]string{{"conn", "900100002"}, {"file", "900100001"}} {
		if _, got := n.Claim(ctx, other[0], other[1], "a1"); got != Take {
			t.Fatalf("%v with the same nonce: %v", other, got)
		}
	}
	for range 2 {
		if c, got := n.Claim(ctx, "conn", "900100001", ""); got != Take || c.n != nil {
			t.Fatal("a report without a nonce (stock RustDesk)")
		}
	}
	c, _ = n.Claim(ctx, "alarm", "900100001", "b2")
	c.Release()
	if _, got := n.Claim(ctx, "alarm", "900100001", "b2"); got != Take {
		t.Fatal("the retry of a report whose store failed")
	}
	// The window counts from the commit
	now = now.Add(NonceWindow - time.Second)
	if _, got := n.Claim(ctx, "conn", "900100001", "a1"); got != Stored {
		t.Fatal("a nonce just inside the window")
	}
	now = now.Add(time.Second)
	if _, got := n.Claim(ctx, "conn", "900100001", "a1"); got != Take {
		t.Fatal("a nonce after the window")
	}
	var none *Nonces
	if c, got := none.Claim(ctx, "conn", "x", "y"); got != Take {
		t.Fatal("no memory takes every report")
	} else {
		c.Commit()
		c.Release()
	}
}

// Two requests with one nonce at once: the second never hears "stored"
// before the first stored it. It waits for the first's outcome: stored
// when the first commits, its own write when the first fails, a retryable
// answer when the first takes too long.
func TestOverlappingRequestsWaitForTheFirstOutcome(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		first func(Claim)
		want  Outcome
	}{
		{"the first stores it", Claim.Commit, Stored},
		{"the first fails", Claim.Release, Take},
		{"the first takes too long", func(Claim) {}, Busy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			n := testNonces(&now)
			n.wait = 300 * time.Millisecond
			first, _ := n.Claim(ctx, "conn", "900100001", "c1")
			answer := make(chan Outcome, 1)
			go func() {
				_, got := n.Claim(ctx, "conn", "900100001", "c1")
				answer <- got
			}()
			select {
			case got := <-answer:
				t.Fatalf("the retry answered %v while the first was still writing", got)
			case <-time.After(100 * time.Millisecond):
			}
			tc.first(first)
			if got := <-answer; got != tc.want {
				t.Fatalf("the retry: %v, want %v", got, tc.want)
			}
		})
	}
}

// A late Release of an old claim never removes a newer claim of the same
// nonce.
func TestAReleaseRemovesOnlyItsOwnClaim(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	n := testNonces(&now)
	ctx := context.Background()
	old, _ := n.Claim(ctx, "file", "900100001", "f1")
	old.Release()
	newer, got := n.Claim(ctx, "file", "900100001", "f1")
	if got != Take {
		t.Fatal("the newer claim")
	}
	old.Release()
	old.Commit()
	n.wait = 50 * time.Millisecond
	if _, got := n.Claim(ctx, "file", "900100001", "f1"); got != Busy {
		t.Fatalf("the newer claim is still pending: %v", got)
	}
	newer.Commit()
	if _, got := n.Claim(ctx, "file", "900100001", "f1"); got != Stored {
		t.Fatalf("committed by its own claim: %v", got)
	}
}

// At the limit a report is taken without a claim; expired nonces free
// their places through the queue, each claim visiting only those.
func TestAFullMemoryTakesReportsAndFreesExpiredNonces(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	n := testNonces(&now)
	n.max = 3
	ctx := context.Background()
	for _, nonce := range []string{"n1", "n2", "n3"} {
		c, got := n.Claim(ctx, "conn", "900100001", nonce)
		if got != Take {
			t.Fatal(nonce)
		}
		c.Commit()
		now = now.Add(time.Minute)
	}
	c, got := n.Claim(ctx, "conn", "900100001", "n4")
	if got != Take || c.n != nil {
		t.Fatalf("at the limit: %v, claim %v", got, c.n != nil)
	}
	c.Commit()
	if len(n.seen) != 3 {
		t.Fatalf("at the limit the memory holds %d", len(n.seen))
	}
	if _, got := n.Claim(ctx, "conn", "900100001", "n4"); got != Take {
		t.Fatal("a report taken at the limit isn't remembered")
	}
	// n1 was committed at 12:00; at 12:05 it expires and frees a place
	now = time.Date(2026, 12, 11, 12, 5, 0, 0, time.UTC)
	c, got = n.Claim(ctx, "conn", "900100001", "n5")
	if got != Take || c.n == nil {
		t.Fatal("an expired nonce frees its place")
	}
	if _, ok := n.seen[nonceKey("conn", "900100001", "n1")]; ok || len(n.queue) != 2 {
		t.Fatalf("n1 expired: queue %d", len(n.queue))
	}
	if _, got := n.Claim(ctx, "conn", "900100001", "n2"); got != Stored {
		t.Fatal("n2 is still inside its window")
	}
}

// Past the budget of waiters a duplicate gets the retryable answer at
// once instead of holding a request for up to NonceWait.
func TestDuplicatesPastTheWaiterBudgetAreAnsweredAtOnce(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	n := testNonces(&now)
	n.maxWaiters = 1
	n.wait = 2 * time.Second
	ctx := context.Background()
	first, _ := n.Claim(ctx, "conn", "900100001", "w1")
	waiter := make(chan Outcome, 1)
	go func() {
		_, got := n.Claim(ctx, "conn", "900100001", "w1")
		waiter <- got
	}()
	for start := time.Now(); ; {
		n.mu.Lock()
		w := n.waiting
		n.mu.Unlock()
		if w == 1 {
			break
		}
		if time.Since(start) > time.Second {
			t.Fatal("the first duplicate never waited")
		}
		time.Sleep(5 * time.Millisecond)
	}
	start := time.Now()
	if _, got := n.Claim(ctx, "conn", "900100001", "w1"); got != Busy {
		t.Fatalf("past the budget: %v, want Busy", got)
	}
	if waited := time.Since(start); waited > 200*time.Millisecond {
		t.Fatalf("past the budget the answer took %v", waited)
	}
	first.Commit()
	if got := <-waiter; got != Stored {
		t.Fatalf("the waiter within the budget: %v, want Stored", got)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.waiting != 0 {
		t.Fatalf("%d waiters left counted", n.waiting)
	}
}

// Expired queue slots are cleared before the queue moves past them, so the
// backing array keeps no expired key.
func TestExpiredQueueSlotsKeepNoKey(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	n := testNonces(&now)
	ctx := context.Background()
	for _, nonce := range []string{"q1", "q2", "q3"} {
		c, _ := n.Claim(ctx, "conn", "900100001", nonce)
		c.Commit()
		now = now.Add(time.Minute)
	}
	backing := n.queue[:cap(n.queue)]
	now = time.Date(2026, 12, 11, 12, 6, 30, 0, time.UTC) // q1 and q2 expired
	n.Claim(ctx, "conn", "900100001", "q4")
	if len(n.queue) != 1 || n.queue[0].key != nonceKey("conn", "900100001", "q3") {
		t.Fatalf("queue %v", n.queue)
	}
	for i := range 2 {
		if backing[i].key != "" {
			t.Errorf("slot %d still holds %q", i, backing[i].key)
		}
	}
}

// Two instances that share a store take a report once between them
// (#1137): a retry on the second waits for the first's write and is then
// answered as stored, and a failed write lets it through. A store that is
// gone refuses nothing.
func TestInstancesShareTheirNonces(t *testing.T) {
	ctx := context.Background()
	kv := cluster.NewMemKV()
	a, b := NewNonces(), NewNonces()
	a.Share(kv)
	b.Share(kv)
	b.wait = 300 * time.Millisecond

	first, got := a.Claim(ctx, "conn", "900100001", "s1")
	if got != Take {
		t.Fatalf("the first post: %v", got)
	}
	if _, got := b.Claim(ctx, "conn", "900100001", "s1"); got != Busy {
		t.Fatalf("its retry elsewhere during the write: %v, want Busy", got)
	}
	first.Commit()
	first.Release()
	for range 2 {
		if _, got := b.Claim(ctx, "conn", "900100001", "s1"); got != Stored {
			t.Fatalf("its retry elsewhere: %v, want Stored", got)
		}
	}
	failed, _ := a.Claim(ctx, "conn", "900100001", "s2")
	failed.Release()
	if _, got := b.Claim(ctx, "conn", "900100001", "s2"); got != Take {
		t.Fatalf("the retry of a report whose write failed: %v, want Take", got)
	}
	a.Share(brokenKV{kv})
	if c, got := a.Claim(ctx, "conn", "900100001", "s3"); got != Take {
		t.Fatalf("without the store: %v, want Take", got)
	} else {
		c.Commit()
	}
	if _, got := a.Claim(ctx, "conn", "900100001", "s3"); got != Stored {
		t.Fatalf("its retry on the same instance: %v, want Stored", got)
	}
}

type brokenKV struct{ cluster.KV }

func (brokenKV) SetNX(context.Context, string, string, time.Duration) (string, bool, error) {
	return "", false, errors.New("no answer")
}

// deafKV stores a claim, but its answer doesn't arrive.
type deafKV struct{ cluster.KV }

func (k deafKV) SetNX(ctx context.Context, key, value string, ttl time.Duration) (string, bool, error) {
	_, _, _ = k.KV.SetNX(ctx, key, value, ttl)
	return "", false, errors.New("i/o timeout")
}

// TestAClaimTheStoreKeptWithoutAnswering: the store took the claim, but the
// answer timed out. The report counts as stored for the other instances
// once it is written, and a claim given up is free again.
func TestAClaimTheStoreKeptWithoutAnswering(t *testing.T) {
	ctx := context.Background()
	kv := cluster.NewMemKV()
	a, b := NewNonces(), NewNonces()
	b.wait = 0
	a.Share(deafKV{kv})
	b.Share(kv)
	c, outcome := a.Claim(ctx, "/api/audit/conn", "D1", "written")
	if outcome != Take {
		t.Fatalf("a claim without an answer: %v, want Take", outcome)
	}
	c.Commit()
	if _, outcome = b.Claim(ctx, "/api/audit/conn", "D1", "written"); outcome != Stored {
		t.Errorf("a retry on another instance: %v, want Stored", outcome)
	}
	c, _ = a.Claim(ctx, "/api/audit/conn", "D1", "given up")
	c.Release()
	if _, outcome = b.Claim(ctx, "/api/audit/conn", "D1", "given up"); outcome != Take {
		t.Errorf("a retry of a report that was not written: %v, want Take", outcome)
	}
}
