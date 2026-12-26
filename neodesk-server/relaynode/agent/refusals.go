package agent

import (
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/relaynode/wire"
)

const (
	// refusalWindow is how long an address's refusals for one reason are
	// counted before central hears of them again; the first is told at
	// once.
	refusalWindow = time.Minute
	// maxRefusalKeys is how many addresses and reasons the node keeps
	// apart. Past it a refusal counts for its reason alone, without the
	// address.
	maxRefusalKeys = 256
	// maxRefusalReports is how many reports go out in one refusalWindow.
	maxRefusalReports = 30
)

type refusalKey struct{ addr, reason string }

type refusalCount struct {
	n    int64
	told time.Time // zero before the first report
}

// refusals are the client connections the node's relay refused and has
// not told central about. note is called on a refused connection's own
// goroutine and never waits; the control connection sends what take gives
// (reportRefusals). It keeps counting while the node is offline.
type refusals struct {
	mu     sync.Mutex
	counts map[refusalKey]*refusalCount
	// wake holds a value while there may be something to take
	wake chan struct{}
	// window and sent are the reports of the current refusalWindow
	window time.Time
	sent   int
}

func newRefusals() *refusals {
	return &refusals{counts: map[refusalKey]*refusalCount{}, wake: make(chan struct{}, 1)}
}

// note counts a refused connection from addr.
func (r *refusals) note(addr, reason string) {
	r.mu.Lock()
	k := refusalKey{addr, reason}
	c := r.counts[k]
	if c == nil && len(r.counts) >= maxRefusalKeys {
		k.addr = ""
		c = r.counts[k]
	}
	if c == nil {
		c = &refusalCount{}
		r.counts[k] = c
	}
	c.n++
	r.mu.Unlock()
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// take gives the reports due at now, at most what is left of the window's
// maxRefusalReports; the rest keeps counting. Addresses that were quiet
// for a window are forgotten.
func (r *refusals) take(now time.Time) []wire.Refused {
	r.mu.Lock()
	defer r.mu.Unlock()
	if now.Sub(r.window) >= refusalWindow {
		r.window, r.sent = now, 0
	}
	var out []wire.Refused
	for k, c := range r.counts {
		if !c.told.IsZero() && now.Sub(c.told) < refusalWindow {
			continue
		}
		if c.n == 0 {
			delete(r.counts, k)
			continue
		}
		if r.sent >= maxRefusalReports {
			continue
		}
		r.sent++
		out = append(out, wire.Refused{Addr: k.addr, Reason: k.reason, Count: c.n})
		c.n, c.told = 0, now
	}
	return out
}

// untake counts reports of take again that didn't go out, due at once.
func (r *refusals) untake(unsent []wire.Refused) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range unsent {
		k := refusalKey{m.Addr, m.Reason}
		c := r.counts[k]
		if c == nil {
			c = &refusalCount{}
			r.counts[k] = c
		}
		c.n += m.Count
		c.told = time.Time{}
	}
	r.sent = max(0, r.sent-len(unsent))
}

// reportRefusals sends the refused connections over c until done: new ones
// at once, counted ones when their window has passed.
func (a *Agent) reportRefusals(c *wire.Conn, done <-chan struct{}) {
	t := time.NewTicker(a.cfg.StatsInterval)
	defer t.Stop()
	for {
		reports := a.refusals.take(time.Now())
		for i, m := range reports {
			if c.Write(m, writeTimeout) != nil {
				a.refusals.untake(reports[i:])
				return
			}
		}
		select {
		case <-done:
			return
		case <-a.refusals.wake:
		case <-t.C:
		}
	}
}
