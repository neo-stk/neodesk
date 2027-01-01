package signal

import (
	"log"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/events"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// punchHoleRefused is the answer to a punch hole the admission refused:
// offline, and for a blocked or an unverified device the reason too
// (other_failure, which clients show), so the viewer says why on every path.
func punchHoleRefused(reason string) *pb.RendezvousMessage {
	msg := punchHoleFailureResponse(pb.PunchHoleResponse_OFFLINE)
	if reason == refuseDeviceBlocked || reason == refuseDeviceUnverified {
		msg.GetPunchHoleResponse().OtherFailure = reason
	}
	return msg
}

// The block of new sessions (docs/device-response.md 5.1) is asked for on
// every session request, so it is held in memory: read from the database
// once, kept for blockCacheTTL, and dropped at once when a response event
// names the device. The event bus reaches every pod, as device approval
// does, so every pod drops it.

// blockCacheTTL bounds how long a pod trusts its copy without an event.
const blockCacheTTL = time.Minute

type blockEntry struct {
	blocked bool
	at      time.Time
}

type blockCache struct {
	mu sync.Mutex
	m  map[string]blockEntry
	// forgotten counts forgetBlock: what was read before one may be old
	forgotten uint64
}

// sessionsBlocked reports whether an administrator blocked new sessions
// to the device. A state that can't be read blocks, as a device that
// can't be read takes no session; that answer is not kept.
func (s *Server) sessionsBlocked(targetID string) bool {
	if s.db == nil || targetID == "" {
		return false
	}
	c := &s.blocks
	blocked := false
	// An event during the read makes the answer old: it is read again, and
	// never kept
	for range 3 {
		c.mu.Lock()
		if e, ok := c.m[targetID]; ok && time.Since(e.at) < blockCacheTTL {
			c.mu.Unlock()
			return e.blocked
		}
		forgotten := c.forgotten
		c.mu.Unlock()
		st, err := s.db.Response().GetResponseState(targetID)
		if err != nil {
			log.Printf("[signal] Target %s response state lookup failed: %v", targetID, err)
			return true
		}
		blocked = st != nil && st.Blocked
		if c.keep(targetID, blocked, forgotten) {
			break
		}
	}
	return blocked
}

// keep holds the answer read when forgotten was the count; false when an
// event came since.
func (c *blockCache) keep(targetID string, blocked bool, forgotten uint64) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.forgotten != forgotten {
		return false
	}
	if c.m == nil || len(c.m) > 100000 {
		c.m = map[string]blockEntry{}
	}
	c.m[targetID] = blockEntry{blocked: blocked, at: time.Now()}
	return true
}

// forgetBlock drops the device's copy of its block.
func (s *Server) forgetBlock(id string) {
	s.blocks.mu.Lock()
	delete(s.blocks.m, id)
	s.blocks.forgotten++
	s.blocks.mu.Unlock()
}

// startBlockListener drops a device's copy whenever a response event
// names it.
func (s *Server) startBlockListener() {
	if s.eventBus == nil {
		return
	}
	sub := s.eventBus.Subscribe(events.EventDeviceResponse)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer s.eventBus.Unsubscribe(sub)
		for {
			select {
			case <-s.ctx.Done():
				return
			case ev, ok := <-sub.Ch:
				if !ok {
					return
				}
				s.forgetBlock(ev.Data["device_id"])
			}
		}
	}()
}
