package api

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/audit"
	"github.com/neo-stk/neodesk/neodesk-server/auth"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/relaynode/hub"
	"github.com/neo-stk/neodesk/neodesk-server/relaynode/wire"
	"github.com/neo-stk/neodesk/neodesk-server/sites"
	"github.com/neo-stk/neodesk/neodesk-server/wake"
)

// wakeHub is the relay node hub of the wake tests: which nodes are online,
// which can wake, and what each was asked to send.
type wakeHub struct {
	online map[string]bool
	old    map[string]bool
	asked  []string
}

func (h *wakeHub) Online(node string) bool { return h.online[node] }

func (h *wakeHub) Features(node, feature string) bool {
	return h.online[node] && feature == wire.FeatureWake && !h.old[node]
}

func (h *wakeHub) Wake(_ context.Context, node, site, mac, device string) error {
	if h.old[node] {
		return hub.ErrNoWake
	}
	h.asked = append(h.asked, node+" "+site+" "+mac+" "+device)
	return nil
}

// wakeSetup is a server with two sites, a relay node each, PEERAAA1 pinned
// to the office and PEERBBB2 to the branch; PEERCCC3 is at no site. It
// returns the hub and the MACs the server itself sent packets for.
func wakeSetup(t *testing.T) (*Server, http.Handler, *audit.Logger, *wakeHub, *[]string) {
	t.Helper()
	srv, database := newInternalServer(t, nil)
	log := audit.NewLogger("")
	t.Cleanup(func() { log.Close() })
	srv.SetAuditLogger(log)
	if err := database.UpsertPeer(&db.Peer{ID: "PEERCCC3", Hostname: "host-c", Status: "OFFLINE"}); err != nil {
		t.Fatal(err)
	}
	for site, node := range map[string]string{"site-office": "node-office", "site-branch": "node-branch"} {
		if err := database.CreateSite(&db.Site{ID: site, Name: site}); err != nil {
			t.Fatal(err)
		}
		if err := database.CreateRelayNode(&db.RelayNode{ID: node, SiteID: site, Name: node + "-name", PublicKey: "key-" + node}); err != nil {
			t.Fatal(err)
		}
	}
	for device, site := range map[string]string{"PEERAAA1": "site-office", "PEERBBB2": "site-branch"} {
		if err := database.SetSitePin(db.SitePinDevice, device, site); err != nil {
			t.Fatal(err)
		}
	}
	h := &wakeHub{online: map[string]bool{"node-office": true, "node-branch": true}, old: map[string]bool{}}
	srv.wake = &wake.Router{Sites: sites.New(database), Nodes: database, Hub: h}
	var local []string
	prev := wolSendLocal
	wolSendLocal = func(mac net.HardwareAddr) error {
		local = append(local, mac.String())
		return nil
	}
	t.Cleanup(func() { wolSendLocal = prev })
	return srv, srv.InternalHandler(), log, h, &local
}

func wakeCall(t *testing.T, handler http.Handler, device, mac string) map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/peers/"+device+"/wol", strings.NewReader(`{"mac":"`+mac+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "127.0.0.1:0"
	req = req.WithContext(WithIdentity(req.Context(), Identity{Username: "apikey:console-bridge", Role: auth.RoleAdmin, Actor: "alice"}))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("wake %s: %d %s", device, rec.Code, rec.Body.String())
	}
	var answer map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	return answer
}

// TestWakeOfADeviceAtASiteLeavesFromItsNode: the packet for a device at a
// site is sent by the site's relay node, not by the server and not by the
// node of another site; the answer and the audit entry name the device,
// the account and the node.
func TestWakeOfADeviceAtASiteLeavesFromItsNode(t *testing.T) {
	_, handler, log, h, local := wakeSetup(t)

	answer := wakeCall(t, handler, "PEERBBB2", "aa:bb:cc:dd:ee:0f")
	if want := []string{"node-branch site-branch AA:BB:CC:DD:EE:0F PEERBBB2"}; strings.Join(h.asked, "|") != strings.Join(want, "|") {
		t.Errorf("asked %q, want %q", h.asked, want)
	}
	if len(*local) != 0 {
		t.Errorf("the server sent packets for %v too", *local)
	}
	node, _ := answer["node"].(map[string]any)
	site, _ := answer["site"].(map[string]any)
	if answer["via"] != "node" || node["id"] != "node-branch" || node["name"] != "node-branch-name" || site["id"] != "site-branch" || answer["reason"] != nil {
		t.Errorf("answer %v", answer)
	}

	events := log.Recent(1)
	if len(events) != 1 {
		t.Fatalf("events %+v", events)
	}
	e := events[0]
	if e.Actor != "alice" || e.Target != "PEERBBB2" {
		t.Errorf("entry by %q about %q, want alice about PEERBBB2", e.Actor, e.Target)
	}
	for key, want := range map[string]string{"action": "wol", "mac": "aa:bb:cc:dd:ee:0f", "via": "node", "node_id": "node-branch", "node": "node-branch-name", "site_id": "site-branch"} {
		if e.Details[key] != want {
			t.Errorf("entry %s = %q, want %q (%v)", key, e.Details[key], want, e.Details)
		}
	}
}

// TestWakeFallsBackToTheServer: a device without a site, or whose site's
// node is offline or too old, is woken from the server as before, and the
// answer and the audit entry say why no node sent the packet.
func TestWakeFallsBackToTheServer(t *testing.T) {
	_, handler, log, h, local := wakeSetup(t)
	h.online["node-office"] = false
	h.old["node-branch"] = true

	for device, reason := range map[string]string{
		"PEERCCC3": wake.ReasonNoSite,
		"PEERAAA1": wake.ReasonNodeOffline,
		"PEERBBB2": wake.ReasonNodeOutdated,
	} {
		*local, h.asked = nil, nil
		answer := wakeCall(t, handler, device, "aa:bb:cc:dd:ee:0f")
		if len(*local) != 1 || (*local)[0] != "aa:bb:cc:dd:ee:0f" {
			t.Errorf("%s: the server sent %v, want the one packet", device, *local)
		}
		if len(h.asked) != 0 {
			t.Errorf("%s: a node was asked: %v", device, h.asked)
		}
		if answer["via"] != "server" || answer["reason"] != reason || answer["success"] != true {
			t.Errorf("%s: answer %v, want via server because %s", device, answer, reason)
		}
		if reason == wake.ReasonNodeOutdated {
			if node, _ := answer["node"].(map[string]any); node["id"] != "node-branch" {
				t.Errorf("%s: the answer does not name the node to update: %v", device, answer)
			}
		}
		e := log.Recent(1)[0]
		if e.Target != device || e.Actor != "alice" || e.Details["via"] != "server" || e.Details["reason"] != reason || e.Details["node_id"] != "" {
			t.Errorf("%s: entry %+v", device, e)
		}
	}
}

// TestWakeOfALinkedDeviceUsesTheLinkedDevicesSite: a mesh agent without a
// site of its own that is linked to a device at a site is woken by that
// site's node.
func TestWakeOfALinkedDeviceUsesTheLinkedDevicesSite(t *testing.T) {
	srv, _, _, h, local := wakeSetup(t)
	agent := &db.Peer{ID: "MESH0001", LinkedPeerID: "PEERAAA1"}
	route, err := srv.sendWake(context.Background(), agent, "AA-BB-CC-DD-EE-0F")
	if err != nil {
		t.Fatal(err)
	}
	if route.Via != wake.ViaNode || route.Node.ID != "node-office" || len(*local) != 0 {
		t.Errorf("route %+v, local %v", route, *local)
	}
	if want := "node-office site-office AA:BB:CC:DD:EE:0F PEERAAA1"; len(h.asked) != 1 || h.asked[0] != want {
		t.Errorf("asked %q, want %q", h.asked, want)
	}
}

// TestWakeRefusesAnAddressNoDeviceHas: a hardware address that isn't six
// bytes is the caller's mistake, and no packet goes out for it.
func TestWakeRefusesAnAddressNoDeviceHas(t *testing.T) {
	_, handler, _, h, local := wakeSetup(t)
	for _, mac := range []string{"02:00:5e:10:00:00:00:01", "aa:bb:cc:dd:ee", "nonsense"} {
		req := httptest.NewRequest(http.MethodPost, "/api/peers/PEERCCC3/wol", strings.NewReader(`{"mac":"`+mac+`"}`))
		req.RemoteAddr = "127.0.0.1:0"
		req = req.WithContext(WithIdentity(req.Context(), Identity{Username: "apikey:console-bridge", Role: auth.RoleAdmin, Actor: "alice"}))
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid MAC address") {
			t.Errorf("%s: %d %s, want 400 that names the address", mac, rec.Code, rec.Body.String())
		}
	}
	if len(*local) != 0 || len(h.asked) != 0 {
		t.Errorf("packets went out: %v %v", *local, h.asked)
	}
}
