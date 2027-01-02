package api

import (
	"sync"
	"time"

	eventsModule "github.com/neo-stk/neodesk/neodesk-server/events"
)

// A NeoDesk app names in its signed heartbeat how long its computer has
// been running (uptime_seconds). The server turns a fresh start into the
// bus event peer_started with the time the computer started, by the
// server's clock: the restart notices count a start after a restart was
// sent as the device being back, also when it came back within the
// signal server's offline timeout and was never offline for it (#769).

// freshStart is how long after its start a computer's heartbeat still
// announces it. A restart notice waits that long for the device to go
// down (restartnotices.DownWithin).
const freshStart = 30 * time.Minute

// startSlack is how far two reports of the same start may lie apart: the
// uptime counts whole seconds and the heartbeat takes a moment to arrive.
const startSlack = 5 * time.Second

// deviceStarts remembers the start each device announced last, so each
// start is announced once.
type deviceStarts struct {
	mu   sync.Mutex
	last map[string]time.Time
}

// note reports whether started is a start of the device that was not
// announced yet, and remembers it.
func (d *deviceStarts) note(deviceID string, started time.Time) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.last == nil {
		d.last = map[string]time.Time{}
	}
	if last, ok := d.last[deviceID]; ok && started.Sub(last).Abs() <= startSlack {
		return false
	}
	// Starts older than freshStart are announced no more: forget them
	for id, at := range d.last {
		if time.Since(at) > freshStart {
			delete(d.last, id)
		}
	}
	d.last[deviceID] = started
	return true
}

// noteDeviceStarted publishes peer_started for a verified heartbeat whose
// computer started within freshStart and that start was not announced
// yet. uptimeSeconds below 0 is no report.
func (s *Server) noteDeviceStarted(deviceID string, uptimeSeconds int64, now time.Time) {
	if s.eventBus == nil || uptimeSeconds < 0 || time.Duration(uptimeSeconds)*time.Second > freshStart {
		return
	}
	started := now.Add(-time.Duration(uptimeSeconds) * time.Second).UTC().Truncate(time.Millisecond)
	if !s.deviceStarts.note(deviceID, started) {
		return
	}
	s.eventBus.Publish(eventsModule.Event{
		Type: eventsModule.EventPeerStarted,
		Data: map[string]string{"id": deviceID, "started_at": started.Format("2006-01-02T15:04:05.000Z07:00")},
	})
}
