package api

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// TestAPausedComputerShowsAsPaused: a computer whose person stopped
// accepting connections leaves the signal server and sends its paused
// heartbeat, signed. The server takes it out of the live map at once,
// stores it as paused, and the list and the device say paused instead of
// online or offline; the heartbeat's fresh last_online makes it no more
// online. A plain heartbeat that says paused changes nothing (#433).
func TestAPausedComputerShowsAsPaused(t *testing.T) {
	srv, deviceID, deviceUUID, priv, responsePub, responsePriv := newConnectionModeFixture(t)
	from := &net.UDPAddr{IP: net.ParseIP("198.51.100.10"), Port: 41000}
	srv.peers.Put(&peer.Entry{ID: deviceID, UDPAddr: from, IP: from.String(), ConnType: peer.ConnUDP, LastReg: time.Now()})

	list := func() map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.handleListPeers(rec, httptest.NewRequest(http.MethodGet, "/api/peers", nil))
		var peers []map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &peers); err != nil || len(peers) != 1 {
			t.Fatalf("list %d %s: %v", rec.Code, rec.Body.String(), err)
		}
		return peers[0]
	}
	detail := func() map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/peers/"+deviceID, nil)
		req.SetPathValue("id", deviceID)
		rec := httptest.NewRecorder()
		srv.handleGetPeer(rec, req)
		var p map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
			t.Fatalf("detail %d %s: %v", rec.Code, rec.Body.String(), err)
		}
		return p
	}

	// Its usual sealed heartbeat: the answer says the server takes paused ones
	sealed := openSealedHeartbeat(t, srv, postHeartbeat(t, srv, deviceID, deviceUUID,
		sealClientHeartbeat(t, srv, deviceID, priv, 1, desktopIdentity(deviceID, deviceUUID, "normal"), responsePub)), responsePriv)
	if sealed["pause_report"] != true {
		t.Errorf("the sealed answer has no pause_report: %v", sealed)
	}
	if p := list(); p["live_online"] != true || p["paused"] != nil {
		t.Fatalf("before the pause: live_online %v, paused %v", p["live_online"], p["paused"])
	}

	// A plain heartbeat that says paused: nothing changes
	raw, _ := json.Marshal(map[string]any{"id": deviceID, "uuid": deviceUUID, "paused": true})
	req := httptest.NewRequest(http.MethodPost, "/api/heartbeat", bytes.NewReader(raw))
	req.RemoteAddr = "198.51.100.11:1234"
	srv.handleClientHeartbeat(httptest.NewRecorder(), req)
	if stored, _ := srv.db.GetPeer(deviceID); stored == nil || stored.Status == peerStatusPaused {
		t.Errorf("a plain paused heartbeat set the status: %+v", stored)
	}
	if p := list(); p["live_online"] != true || p["paused"] != nil {
		t.Errorf("after a plain paused heartbeat: live_online %v, paused %v", p["live_online"], p["paused"])
	}

	// The signed paused heartbeat
	paused := map[string]any{"id": deviceID, "uuid": deviceUUID, "paused": true}
	sealed = openSealedHeartbeat(t, srv, postHeartbeat(t, srv, deviceID, deviceUUID,
		sealClientHeartbeat(t, srv, deviceID, priv, 2, paused, responsePub)), responsePriv)
	if _, has := sealed["pause_report"]; has {
		t.Errorf("the answer to a paused heartbeat is a full one: %v", sealed)
	}
	if srv.peers.Get(deviceID) != nil {
		t.Error("the paused computer is still in the live map")
	}
	if stored, _ := srv.db.GetPeer(deviceID); stored == nil || stored.Status != peerStatusPaused {
		t.Errorf("stored status after the paused heartbeat: %+v", stored)
	}
	for name, p := range map[string]map[string]any{"list": list(), "device": detail()} {
		if p["live_online"] != false || p["paused"] != true {
			t.Errorf("%s while paused: live_online %v, paused %v", name, p["live_online"], p["paused"])
		}
	}

	// Accept connections again: it registers, and is online, not paused
	srv.peers.Put(&peer.Entry{ID: deviceID, UDPAddr: from, IP: from.String(), ConnType: peer.ConnUDP, LastReg: time.Now()})
	if err := srv.db.UpdatePeerStatus(deviceID, "ONLINE", from.IP.String(), "signal"); err != nil {
		t.Fatal(err)
	}
	if p := list(); p["live_online"] != true || p["paused"] != nil {
		t.Errorf("after the pause: live_online %v, paused %v", p["live_online"], p["paused"])
	}
}

// TestPausedOnlyWhileItsHeartbeatsCome: a paused computer that stops
// sending its paused heartbeats (switched off) is offline after
// pausedWindow, and a paused heartbeat is never a sign of being online.
func TestPausedOnlyWhileItsHeartbeatsCome(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name           string
		peer           db.Peer
		paused, online bool
	}{
		{"paused now", db.Peer{Status: peerStatusPaused, LastOnline: httpx.TimeOf(now)}, true, false},
		{"paused, last heard within the window", db.Peer{Status: peerStatusPaused, LastOnline: httpx.TimeOf(now.Add(-pausedWindow + 5*time.Second))}, true, false},
		{"paused, silent past the window", db.Peer{Status: peerStatusPaused, LastOnline: httpx.TimeOf(now.Add(-pausedWindow - time.Second))}, false, false},
		{"paused, never seen", db.Peer{Status: peerStatusPaused}, false, false},
		{"heartbeat now", db.Peer{Status: "ONLINE", LastOnline: httpx.TimeOf(now)}, false, true},
		{"disconnected now", db.Peer{Status: "OFFLINE", LastOnline: httpx.TimeOf(now)}, false, false},
		{"heartbeat past the registration timeout", db.Peer{Status: "ONLINE", LastOnline: httpx.TimeOf(now.Add(-config.RegTimeout - time.Second))}, false, false},
	}
	for _, c := range cases {
		if got := peerPaused(&c.peer); got != c.paused {
			t.Errorf("%s: paused %v, want %v", c.name, got, c.paused)
		}
		if got := heartbeatSaysOnline(&c.peer); got != c.online {
			t.Errorf("%s: online %v, want %v", c.name, got, c.online)
		}
	}
}
