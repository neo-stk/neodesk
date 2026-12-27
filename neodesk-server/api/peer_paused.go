package api

import (
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// A computer whose person chose Stop accepting connections takes no
// session and leaves the signal server, but its app still talks to the
// API. Instead of its usual heartbeat it sends a paused one, signed and
// without telemetry, every heartbeat interval, and the device list shows
// it as paused instead of offline (neo-stk/neodesk#433). An app sends
// paused heartbeats only to a server whose sealed heartbeat answer said
// pause_report: an older server would take them for a sign of life.

// peerStatusPaused is the status stored for a paused computer.
const peerStatusPaused = "PAUSED"

// pausedWindow is how long after its last paused heartbeat a computer
// shows as paused. The app sends one every 15 seconds, so a computer that
// was switched off while paused shows as offline after a minute.
const pausedWindow = 2 * config.RegTimeout

// markPeerPaused stores that the computer is paused, and when it said so.
// Its live entry goes at once: the computer left the signal server when it
// paused, and the sweeper would otherwise mark it degraded, critical and
// offline over the next half minute. A computer whose key the signal
// server refuses stays as it is, as its heartbeats make it no more online.
func (s *Server) markPeerPaused(id, ip string) {
	if s.keyRefused(id) {
		return
	}
	if s.peers != nil {
		s.peers.Remove(id)
	}
	_ = s.db.UpdatePeerStatus(id, peerStatusPaused, ip, "heartbeat")
}

// peerPaused reports whether the computer's last word was a paused
// heartbeat within pausedWindow.
func peerPaused(p *db.Peer) bool {
	return p.Status == peerStatusPaused && !p.LastOnline.IsZero() && time.Since(p.LastOnline.Time) <= pausedWindow
}

// heartbeatSaysOnline reports whether the computer's last heartbeat makes
// it online without a live signal entry: one within the registration
// timeout that was not a paused one. OFFLINE is no heartbeat either: a
// MeshCentral or CDAP agent that disconnects stores it with the current
// time, and the next heartbeat stores ONLINE again.
func heartbeatSaysOnline(p *db.Peer) bool {
	return p.Status != peerStatusPaused && p.Status != "OFFLINE" && !p.LastOnline.IsZero() && time.Since(p.LastOnline.Time) <= config.RegTimeout
}
