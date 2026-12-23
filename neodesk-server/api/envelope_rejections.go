package api

import (
	"log"
	"sync"
	"time"
)

// envelopeRejectionLogEvery is the shortest time between two log lines
// about the rejected sealed envelopes of one device.
const envelopeRejectionLogEvery = 10 * time.Minute

// envelopeRejectionsKept is the number of devices whose rejections are
// counted before devices that have not been rejected for a while are
// dropped.
const envelopeRejectionsKept = 4096

// envelopeRejections notes the sealed envelopes (heartbeats, telemetry,
// secure HTTP) the server could not open, by kind and device. A device whose
// envelopes are all rejected (a key the server doesn't hold, a sequence
// counter below the last one the server took) sends one every few
// seconds. The first rejection of a device is logged at once, later ones
// at most once per envelopeRejectionLogEvery with the number left out in
// between, and one line says when the device's envelopes open again.
type envelopeRejections struct {
	mu      sync.Mutex
	devices map[string]*envelopeRejection
	now     func() time.Time
	logf    func(format string, args ...any)
}

type envelopeRejection struct {
	first   time.Time
	logged  time.Time
	left    int
	total   int
	touched time.Time
}

var sealedRejections = newEnvelopeRejections()

func newEnvelopeRejections() *envelopeRejections {
	return &envelopeRejections{
		devices: make(map[string]*envelopeRejection),
		now:     time.Now,
		logf:    log.Printf,
	}
}

// rejected logs the rejection of an envelope of kind ("NeoDesk heartbeat",
// "telemetry", "secure HTTP") from deviceID with the reason err, or counts
// it when the device's last line is younger than envelopeRejectionLogEvery.
func (l *envelopeRejections) rejected(kind, deviceID string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	key := kind + "|" + deviceID
	d := l.devices[key]
	if d == nil {
		l.prune(now)
		d = &envelopeRejection{first: now}
		l.devices[key] = d
	}
	d.total++
	d.touched = now
	if !d.logged.IsZero() && now.Sub(d.logged) < envelopeRejectionLogEvery {
		d.left++
		return
	}
	if d.left > 0 {
		l.logf("[api] %s envelope rejected for %s: %v (%d more rejected since the last line)",
			kind, deviceID, err, d.left)
	} else {
		l.logf("[api] %s envelope rejected for %s: %v", kind, deviceID, err)
	}
	d.logged = now
	d.left = 0
}

// span is the run of rejected envelopes of kind from deviceID since one last
// opened.
func (l *envelopeRejections) span(kind, deviceID string) span {
	l.mu.Lock()
	defer l.mu.Unlock()
	if d := l.devices[kind+"|"+deviceID]; d != nil {
		return span{first: d.first, last: d.touched}
	}
	return span{}
}

// opened ends the count of deviceID's envelopes of kind once one opened,
// with a line when any was rejected before.
func (l *envelopeRejections) opened(kind, deviceID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := kind + "|" + deviceID
	d := l.devices[key]
	if d == nil {
		return
	}
	delete(l.devices, key)
	l.logf("[api] %s envelopes of %s open again after %d rejected", kind, deviceID, d.total)
}

// prune drops the devices with no rejection for envelopeRejectionLogEvery
// once more than envelopeRejectionsKept are counted.
func (l *envelopeRejections) prune(now time.Time) {
	if len(l.devices) < envelopeRejectionsKept {
		return
	}
	for id, d := range l.devices {
		if now.Sub(d.touched) >= envelopeRejectionLogEvery {
			delete(l.devices, id)
		}
	}
}
