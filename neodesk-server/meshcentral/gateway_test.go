package meshcentral

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
)

// TestAnAddressConnectsOnlySoOften: an address that connected as often as
// MESH_RATE_LIMIT allows in a minute waits, another address doesn't.
func TestAnAddressConnectsOnlySoOften(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.MeshRateLimit = 2
	gw, err := NewGateway(cfg, nil, events.NewBus(), "limit-test-secret-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gw.Stop)
	connect := func(addr string) int {
		r := httptest.NewRequest(http.MethodGet, "/agent.ashx", nil)
		r.RemoteAddr = addr
		w := httptest.NewRecorder()
		gw.allowIP(w, r)
		return w.Code
	}
	for i, want := range []int{http.StatusOK, http.StatusOK, http.StatusTooManyRequests} {
		if got := connect("203.0.113.9:40000"); got != want {
			t.Errorf("connection %d: %d, want %d", i+1, got, want)
		}
	}
	if got := connect("203.0.113.10:40000"); got != http.StatusOK {
		t.Errorf("another address: %d", got)
	}
}

// TestANodeIsFoundWhileItsComputerIsOffline: the control channel finds a
// computer by the node id it had, without a connection of its agent.
func TestANodeIsFoundWhileItsComputerIsOffline(t *testing.T) {
	gw, _ := newTestGateway(t)
	if err := gw.db.UpsertPeer(&db.Peer{ID: "MOFFLINE1", UUID: "u-1"}); err != nil {
		t.Fatal(err)
	}
	if err := gw.db.SetConfig("mesh_node_id_MOFFLINE1", "node-of-offline"); err != nil {
		t.Fatal(err)
	}
	if got := gw.peerIDFromNode("node//node-of-offline"); got != "MOFFLINE1" {
		t.Errorf("found %q, want MOFFLINE1", got)
	}
	if got := gw.peerIDFromNode("node//node-of-nobody"); got != "" {
		t.Errorf("an unknown node is %q", got)
	}
}

// TestAPortRelayNeedsAPort: a port relay goes to a port from 1 to 65535, on
// the computer itself when no host is given.
func TestAPortRelayNeedsAPort(t *testing.T) {
	for _, port := range []int{-1, 0, 65536} {
		if host, err := relayTarget("192.0.2.5", port); err == nil {
			t.Errorf("port %d: relayed to %s", port, host)
		}
	}
	if host, err := relayTarget("", 22); err != nil || host != "127.0.0.1" {
		t.Errorf("no host: %q, %v", host, err)
	}
	if host, err := relayTarget("192.0.2.5", 65535); err != nil || host != "192.0.2.5" {
		t.Errorf("192.0.2.5:65535: %q, %v", host, err)
	}
}
