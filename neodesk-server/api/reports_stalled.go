package api

import (
	"log"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// A computer can be online and still report nothing: the ID server sees it,
// while its sealed heartbeats don't arrive or don't open. The device page
// says so, and why.

const (
	// reportsStalledAfter is how old the last sealed heartbeat of an online
	// computer has to be. It seals one every 60 to 90 seconds and says only
	// who it is in between.
	reportsStalledAfter = 15 * time.Minute
	// reportsStalledFor is how long the reason has to last, so one that comes
	// up after a day off isn't marked in its first minutes.
	reportsStalledFor = 5 * time.Minute
)

// Why the reports of an online computer are missing.
const (
	// stalledRejected: they arrive and the server can't open them
	stalledRejected = "rejected"
	// stalledUnsealed: the app has no key of the server and says only who it is
	stalledUnsealed = "unsealed"
	// stalledMissing: no heartbeat arrives at all
	stalledMissing = "missing"
)

// reportsStalled is reports_stalled of a device's telemetry.
type reportsStalled struct {
	Reason string `json:"reason"`
	// Since is when the last sealed heartbeat arrived
	Since httpx.Time `json:"since"`
}

// span is a run of heartbeats of one kind.
type span struct{ first, last time.Time }

func (s span) lasts(now time.Time) bool {
	return !s.last.IsZero() && now.Sub(s.first) >= reportsStalledFor && now.Sub(s.last) < reportsStalledFor
}

// unsealedHeartbeats notes how long a device that sealed heartbeats before has
// sent only plain ones. Each sealed one starts over. The zero value is ready to
// use.
type unsealedHeartbeats struct {
	mu    sync.Mutex
	spans map[string]span
}

func (u *unsealedHeartbeats) note(deviceID string, now time.Time) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.spans == nil {
		u.spans = make(map[string]span)
	}
	if len(u.spans) >= envelopeRejectionsKept {
		for id, s := range u.spans {
			if now.Sub(s.last) >= reportsStalledFor {
				delete(u.spans, id)
			}
		}
	}
	s := u.spans[deviceID]
	if now.Sub(s.last) >= reportsStalledFor {
		s.first = now
	}
	s.last = now
	u.spans[deviceID] = s
}

func (u *unsealedHeartbeats) sealed(deviceID string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	delete(u.spans, deviceID)
}

func (u *unsealedHeartbeats) of(deviceID string) span {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.spans[deviceID]
}

// reportsStalledOf says why an online computer that sealed heartbeats before
// has sent none that opens for a while, nil when all is well or it is not
// known.
func (s *Server) reportsStalledOf(deviceID string, now time.Time) *reportsStalled {
	if !s.peers.IsOnline(deviceID, config.RegTimeout) {
		return nil
	}
	identity, err := s.db.GetTelemetrySnapshot(deviceID, db.VerifiedIdentityKind)
	if err != nil || identity == nil || identity.ReceivedAt.IsZero() || now.Sub(identity.ReceivedAt.Time) < reportsStalledAfter {
		return nil
	}
	stalled := func(reason string) *reportsStalled {
		return &reportsStalled{Reason: reason, Since: identity.ReceivedAt}
	}
	switch {
	case sealedRejections.span("NeoDesk heartbeat", deviceID).lasts(now):
		return stalled(stalledRejected)
	case s.unsealed.of(deviceID).lasts(now):
		return stalled(stalledUnsealed)
	}
	// Nothing arrives. How long it has been online is in the availability
	// history only
	if now.Sub(startTime) < reportsStalledAfter || !s.db.IsAvailabilityHistoryEnabled() {
		return nil
	}
	changes, err := s.db.GetPeerAvailabilityEvents(deviceID, now.Add(-reportsStalledAfter), now)
	if err != nil {
		log.Printf("[api] availability of %s: %v", deviceID, err)
		return nil
	}
	if len(changes) > 0 {
		return nil
	}
	return stalled(stalledMissing)
}
