package api

import (
	"context"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/peer"
)

// deviceState is a device as the list of devices and the single device
// answer it: the stored record and what the server knows of it right now.
// The order of the members is the order in the answer.
type deviceState struct {
	*db.Peer
	Status        int         `json:"status"`      // 1=active, 0=disabled (overrides db.Peer.Status string)
	StatusText    string      `json:"status_text"` // Original string status for admin panel
	LiveOnline    bool        `json:"live_online"`
	SignalReady   bool        `json:"signal_ready"` // Live signal transport is registered
	LiveStatus    peer.Status `json:"live_status"`
	Platform      string      `json:"platform"`
	CDAPConnected bool        `json:"cdap_connected"`
	MeshConnected bool        `json:"mesh_connected"`
	MeshNodeID    string      `json:"mesh_node_id,omitempty"`
	// KeyRefused: the device came back with another key, which the
	// signal server refuses; it takes no session and is not online.
	KeyRefused bool `json:"key_refused,omitempty"`
	// Blocked: the ID is on the blocklist (device_revoked or
	// device_blocked); the signal server refuses it, so it is not
	// online.
	Blocked string `json:"blocked,omitempty"`
	// Paused: the person stopped accepting connections on the
	// computer, which still sends its paused heartbeats (peer_paused.go)
	Paused bool `json:"paused,omitempty"`
}

// responseState is what an administrator's response does to a device.
type responseState struct {
	// ResponseBlocked: an administrator blocked new sessions to the
	// device; ResponseIsolation: pending, isolated or
	// may_have_rolled_back while it is isolated (api/response.go)
	ResponseBlocked   bool   `json:"response_blocked,omitempty"`
	ResponseIsolation string `json:"response_isolation,omitempty"`
	// ResponseUnreadable: the state couldn't be read, so no device shows
	// as not blocked or not isolated by mistake, and the console's tool
	// check refuses instead of letting a tool through
	ResponseUnreadable bool `json:"response_state_unreadable,omitempty"`
}

// deviceStateOf asks the signal map, the gateways and the blocklist about p.
func (s *Server) deviceStateOf(ctx context.Context, p *db.Peer) deviceState {
	liveOnline := s.peers.IsOnline(p.ID, config.RegTimeout)
	signalReady := liveOnline
	liveStatus := peer.StatusOffline
	keyRefused := s.peers.KeyRefused(p.ID)
	if snap, ok := s.peers.GetSnapshot(p.ID); ok && !keyRefused {
		liveStatus = snap.Status
	}
	// NeoDesk clients may be reachable through the HTTP heartbeat API
	// without a UDP/WebSocket signal entry. Use the recent DB heartbeat as
	// the liveness source in that case.
	if !liveOnline && !keyRefused && heartbeatSaysOnline(p) {
		liveOnline = true
		liveStatus = peer.StatusOnline
	}

	// CDAP overlay: device connected via CDAP gateway is online
	cdapConnected := s.deviceConnectedAnywhere(ctx, "cdap", p.ID)
	if cdapConnected && !liveOnline {
		liveOnline = true
		liveStatus = peer.StatusOnline
	}
	meshConnected := s.deviceConnectedAnywhere(ctx, "mesh", p.ID)
	if meshConnected && !liveOnline {
		liveOnline = true
		liveStatus = peer.StatusOnline
	}
	// Online by a recent heartbeat or an agent without a live signal
	// entry: the signal server may still refuse its key (L452)
	if liveOnline && !signalReady && s.keyRefused(p.ID) {
		keyRefused, liveOnline, liveStatus = true, false, peer.StatusOffline
	}
	blocked := s.blockedReason(p.ID)
	if blocked != "" {
		liveOnline, signalReady, liveStatus = false, false, peer.StatusOffline
	}
	meshNodeID := ""
	if s.meshGw != nil {
		meshNodeID = s.meshGw.MeshNodeID(p.ID)
	}

	statusInt := 1
	if p.Disabled {
		statusInt = 0
	}

	return deviceState{
		Peer:          p,
		Status:        statusInt,
		StatusText:    p.Status,
		LiveOnline:    liveOnline,
		SignalReady:   signalReady,
		LiveStatus:    liveStatus,
		Platform:      p.OS,
		CDAPConnected: cdapConnected,
		MeshConnected: meshConnected,
		MeshNodeID:    meshNodeID,
		KeyRefused:    keyRefused,
		Blocked:       blocked,
		Paused:        !liveOnline && !keyRefused && blocked == "" && peerPaused(p),
	}
}

// responseStateOf is the answer's view of the stored state st, nil for a
// device without one.
func responseStateOf(st *db.ResponseState, now time.Time) responseState {
	var out responseState
	if st != nil {
		out.ResponseBlocked = st.Blocked
		if v := isolationView(st, now); v != "none" {
			out.ResponseIsolation = v
		}
	}
	return out
}
