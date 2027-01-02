package signal

import (
	"sync"
	"time"

	pb "github.com/neo-stk/neodesk/neodesk-server/proto"
)

// The nudge (docs/device-response.md, "The nudge"): the API server asks a
// device to send a sealed heartbeat now, so a response action reaches it
// in seconds instead of at its next due heartbeat. The message carries
// nothing; what the device does comes only in the sealed answer.

// nudgeGap is the least time between two nudges to one device. Nudges
// inside it are folded into one sent at its end.
const nudgeGap = 2 * time.Second

// nudgeMessage is the RendezvousMessage of a nudge.
func nudgeMessage() *pb.RendezvousMessage {
	return &pb.RendezvousMessage{Union: &pb.RendezvousMessage_NdHeartbeatNow{NdHeartbeatNow: &pb.NdHeartbeatNow{}}}
}

// nudges holds, per device, when the last nudge went and whether one is
// waiting for the end of the gap.
type nudges struct {
	mu      sync.Mutex
	last    map[string]time.Time
	waiting map[string]bool
}

// NudgeDevice asks device id to send a sealed heartbeat now, over the
// transport it registered on, here or on the pod that holds it. It reports
// whether a nudge went out now or is folded into one due within nudgeGap;
// false when the device has no transport.
func (s *Server) NudgeDevice(id string) bool {
	if id == "" {
		return false
	}
	if _, local := s.peers.Route(id); !local && s.remotePeerOwner(id) == "" {
		return false
	}
	n := &s.nudge
	n.mu.Lock()
	if n.last == nil {
		n.last, n.waiting = map[string]time.Time{}, map[string]bool{}
	}
	now := time.Now()
	if wait := n.last[id].Add(nudgeGap).Sub(now); wait > 0 {
		if !n.waiting[id] {
			n.waiting[id] = true
			time.AfterFunc(wait, func() { s.sendNudge(id) })
		}
		n.mu.Unlock()
		return true
	}
	n.last[id] = now
	n.mu.Unlock()
	return s.sendToPeer(id, nudgeMessage())
}

// sendNudge sends the nudge that waited for the end of the gap.
func (s *Server) sendNudge(id string) {
	n := &s.nudge
	n.mu.Lock()
	delete(n.waiting, id)
	n.last[id] = time.Now()
	// Old entries go once the map grows: a gap is two seconds
	if len(n.last) > 4096 {
		for k, at := range n.last {
			if time.Since(at) > time.Minute {
				delete(n.last, k)
			}
		}
	}
	n.mu.Unlock()
	s.sendToPeer(id, nudgeMessage())
}
