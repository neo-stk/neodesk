package wake

import (
	"context"
	"errors"
	"fmt"
	"net"
	"reflect"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/relaynode/hub"
	"github.com/neo-stk/neodesk/neodesk-server/relaynode/wire"
)

// world is two sites with their nodes and the devices at them.
type world struct {
	sites   map[string]*db.Site       // device id -> site
	nodes   map[string][]db.RelayNode // site id -> nodes
	online  map[string]bool
	wakes   map[string]bool // node id -> names the wake feature
	refuse  map[string]error
	asked   []string // "node site mac device" of every Hub.Wake
	local   int
	localTo error
}

func (w *world) DeviceSite(id string, _ net.IP) *db.Site { return w.sites[id] }

func (w *world) ListRelayNodes(site string) ([]db.RelayNode, error) { return w.nodes[site], nil }

func (w *world) Online(node string) bool { return w.online[node] }

func (w *world) Features(node, feature string) bool {
	return w.online[node] && feature == wire.FeatureWake && w.wakes[node]
}

func (w *world) Wake(_ context.Context, node, site, mac, device string) error {
	w.asked = append(w.asked, fmt.Sprintf("%s %s %s %s", node, site, mac, device))
	return w.refuse[node]
}

func (w *world) sendLocal() error {
	w.local++
	return w.localTo
}

func newWorld() (*world, *Router) {
	office := &db.Site{ID: "site-office", Name: "Office"}
	branch := &db.Site{ID: "site-branch", Name: "Branch"}
	w := &world{
		sites: map[string]*db.Site{"DEV-OFFICE": office, "DEV-BRANCH": branch, "DEV-EMPTY": {ID: "site-empty", Name: "Empty"}},
		nodes: map[string][]db.RelayNode{
			"site-office": {{ID: "node-office", SiteID: "site-office", Name: "office-1"}},
			"site-branch": {{ID: "node-branch", SiteID: "site-branch", Name: "branch-1"}},
		},
		online: map[string]bool{"node-office": true, "node-branch": true},
		wakes:  map[string]bool{"node-office": true, "node-branch": true},
		refuse: map[string]error{},
	}
	return w, &Router{Sites: w, Nodes: w, Hub: w}
}

var mac = net.HardwareAddr{0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0x0F}

func send(t *testing.T, w *world, r *Router, device string) Result {
	t.Helper()
	w.asked, w.local = nil, 0
	res, err := r.Send(context.Background(), Device{ID: device, IP: "192.168.7.20:4711"}, mac, w.sendLocal)
	if err != nil {
		t.Fatalf("%s: %v", device, err)
	}
	return res
}

// The packet for a device leaves from the node of the device's own site,
// from no other node and not from the server.
func TestThePacketLeavesFromTheNodeOfTheDevicesSite(t *testing.T) {
	w, r := newWorld()
	for device, want := range map[string]Result{
		"DEV-OFFICE": {Via: ViaNode, Site: &Ref{"site-office", "Office"}, Node: &Ref{"node-office", "office-1"}},
		"DEV-BRANCH": {Via: ViaNode, Site: &Ref{"site-branch", "Branch"}, Node: &Ref{"node-branch", "branch-1"}},
	} {
		got := send(t, w, r, device)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, want %+v", device, got, want)
		}
		ask := want.Node.ID + " " + want.Site.ID + " AA:BB:CC:DD:EE:0F " + device
		if len(w.asked) != 1 || w.asked[0] != ask {
			t.Errorf("%s: asked %q, want only %q", device, w.asked, ask)
		}
		if w.local != 0 {
			t.Errorf("%s: the server sent %d packets too", device, w.local)
		}
	}
}

// Without a site, without a node or with the node offline, the server
// sends the packet as it always did and the result says why.
func TestTheServerSendsWhenNoNodeCan(t *testing.T) {
	w, r := newWorld()
	w.online["node-branch"] = false
	for device, want := range map[string]Result{
		"":            {Via: ViaServer, Reason: ReasonNoDevice},
		"DEV-NOWHERE": {Via: ViaServer, Reason: ReasonNoSite},
		"DEV-EMPTY":   {Via: ViaServer, Reason: ReasonNoNode, Site: &Ref{"site-empty", "Empty"}},
		"DEV-BRANCH":  {Via: ViaServer, Reason: ReasonNodeOffline, Site: &Ref{"site-branch", "Branch"}, Node: &Ref{"node-branch", "branch-1"}},
	} {
		got := send(t, w, r, device)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %+v, want %+v", device, got, want)
		}
		if w.local != 1 {
			t.Errorf("%q: the server sent %d packets, want 1", device, w.local)
		}
		if len(w.asked) != 0 {
			t.Errorf("%q: asked %q", device, w.asked)
		}
	}
	// No router at all (relay nodes off) is a server without sites
	for _, r := range []*Router{nil, {}} {
		w.local = 0
		got, err := r.Send(context.Background(), Device{ID: "DEV-OFFICE"}, mac, w.sendLocal)
		if err != nil || got.Via != ViaServer || got.Reason != ReasonNoSite || w.local != 1 {
			t.Errorf("no router: %+v %v, %d local packets", got, err, w.local)
		}
	}
	// The server's own failure is the wake's
	w.localTo = errors.New("network is unreachable")
	if _, err := r.Send(context.Background(), Device{ID: "DEV-NOWHERE"}, mac, w.sendLocal); err == nil {
		t.Error("a failed local send is no error")
	}
}

// A node of a release before wake-on-LAN is never asked: the server sends
// and the result says the node needs an update.
func TestAnOlderNodeIsNotAskedAndNamedAsOutdated(t *testing.T) {
	w, r := newWorld()
	w.wakes["node-office"] = false
	got := send(t, w, r, "DEV-OFFICE")
	want := Result{Via: ViaServer, Reason: ReasonNodeOutdated, Site: &Ref{"site-office", "Office"}, Node: &Ref{"node-office", "office-1"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, want %+v", got, want)
	}
	if len(w.asked) != 0 || w.local != 1 {
		t.Errorf("asked %q, %d local packets", w.asked, w.local)
	}
	// The hub's own word for it counts the same
	w.wakes["node-office"] = true
	w.refuse["node-office"] = hub.ErrNoWake
	if got := send(t, w, r, "DEV-OFFICE"); got.Reason != ReasonNodeOutdated || w.local != 1 {
		t.Errorf("ErrNoWake: %+v, %d local packets", got, w.local)
	}
	// A second node of the site that can send takes over
	w.refuse["node-office"] = nil
	w.wakes["node-office"] = false
	w.nodes["site-office"] = append(w.nodes["site-office"], db.RelayNode{ID: "node-office-2", SiteID: "site-office", Name: "office-2"})
	w.online["node-office-2"], w.wakes["node-office-2"] = true, true
	if got := send(t, w, r, "DEV-OFFICE"); got.Via != ViaNode || got.Node.ID != "node-office-2" || w.local != 0 {
		t.Errorf("second node: %+v, %d local packets", got, w.local)
	}
}

// A node that refuses (a device of another site) sends nothing; the
// server sends and the result carries the node's reason.
func TestARefusalOfTheNodeIsReported(t *testing.T) {
	w, r := newWorld()
	w.refuse["node-office"] = fmt.Errorf("%w: %s", hub.ErrWakeRefused, wire.WakeRefusedSite)
	got := send(t, w, r, "DEV-OFFICE")
	want := Result{Via: ViaServer, Reason: ReasonNodeFailed, Detail: wire.WakeRefusedSite, Site: &Ref{"site-office", "Office"}, Node: &Ref{"node-office", "office-1"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%+v, want %+v", got, want)
	}
	if w.local != 1 {
		t.Errorf("%d local packets", w.local)
	}
}

// Revoked nodes and nodes a store lists for another site are left out.
func TestOnlyTheSitesOwnNodesAreAsked(t *testing.T) {
	w, r := newWorld()
	w.nodes["site-office"] = []db.RelayNode{
		{ID: "node-branch", SiteID: "site-branch", Name: "branch-1"},
	}
	got := send(t, w, r, "DEV-OFFICE")
	if got.Via != ViaServer || got.Reason != ReasonNoNode || len(w.asked) != 0 {
		t.Errorf("%+v, asked %q", got, w.asked)
	}
}

func TestTheAuditFieldsNameTheNode(t *testing.T) {
	via := Result{Via: ViaNode, Site: &Ref{"s1", "Office"}, Node: &Ref{"n1", "office-1"}}
	got := via.Fields(map[string]string{"mac": "AA"})
	want := map[string]string{"mac": "AA", "via": "node", "site_id": "s1", "site": "Office", "node_id": "n1", "node": "office-1"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	server := Result{Via: ViaServer, Reason: ReasonNodeOffline, Site: &Ref{"s1", "Office"}, Node: &Ref{"n1", "office-1"}}
	got = server.Fields(nil)
	want = map[string]string{"via": "server", "site_id": "s1", "site": "Office", "reason": "node_offline"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}
