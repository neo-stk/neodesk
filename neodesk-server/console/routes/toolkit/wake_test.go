package toolkit

import (
	"context"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/auditlog"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/relaynode/wire"
	"github.com/neo-stk/neodesk/neodesk-server/wake"
)

// wakeNodes is the relay nodes of the wake tests: DEV-BRANCH is at the
// branch, whose node is node-branch; DEV-HOME is at no site.
type wakeNodes struct {
	online, old bool
	asked       []string
}

func (n *wakeNodes) DeviceSite(id string, _ net.IP) *db.Site {
	if id == "DEV-BRANCH" {
		return &db.Site{ID: "site-branch", Name: "Branch"}
	}
	return nil
}

func (n *wakeNodes) ListRelayNodes(site string) ([]db.RelayNode, error) {
	if site != "site-branch" {
		return nil, nil
	}
	return []db.RelayNode{{ID: "node-branch", SiteID: "site-branch", Name: "branch-1"}}, nil
}

func (n *wakeNodes) Online(string) bool { return n.online }

func (n *wakeNodes) Features(_, feature string) bool {
	return n.online && !n.old && feature == wire.FeatureWake
}

func (n *wakeNodes) Wake(_ context.Context, node, site, mac, device string) error {
	n.asked = append(n.asked, node+" "+site+" "+mac+" "+device)
	return nil
}

// wakeSite is the toolkit with two devices in the inventory, a relay node
// at the branch and an audit log. visible says which devices the account
// may see. It returns the nodes and the addresses the server sent to.
func wakeSite(t *testing.T, visible func(id string) bool) (*site, *wakeNodes, *[]string) {
	t.Helper()
	nodes := &wakeNodes{online: true}
	var local []string
	s := newSite(t, Options{
		Network: Network{
			Lookup: resolving(nil),
			SendUDP: func(_ context.Context, _ []byte, to *net.UDPAddr) error {
				local = append(local, to.String())
				return nil
			},
		},
		Wake: Wake{
			Router: func() *wake.Router { return &wake.Router{Sites: nodes, Nodes: nodes, Hub: nodes} },
			Device: func(_ *http.Request, id string) (wake.Device, bool) {
				return wake.Device{ID: id, IP: "192.168.7.20"}, visible == nil || visible(id)
			},
		},
	})
	wakeTables(t, s)
	s.d.Audit = auditlog.New(s.d.Store)
	for id, hardware := range map[string]string{
		"DEV-BRANCH": `{"network_interfaces":[{"name":"lo","mac":""},{"name":"eth0","mac":"AA-BB-CC-DD-EE-0F","ip_addresses":["192.168.7.20"]}]}`,
		"DEV-HOME":   `{"network_interfaces":[{"name":"eth0","mac":"11:22:33:44:55:66"}]}`,
		"DEV-OTHER":  `{"cpu":{"name":"aa:bb:cc:dd:ee:0f"}}`,
	} {
		if _, err := s.d.Store.Exec(context.Background(), `INSERT INTO device_inventory (device_id, hardware, software) VALUES (?, ?, '{}')`, id, hardware); err != nil {
			t.Fatal(err)
		}
	}
	return s, nodes, &local
}

// wakeTables makes the two tables of the console the wake reads and
// writes, with the columns it uses.
func wakeTables(t *testing.T, s *site) {
	t.Helper()
	for _, table := range []string{
		"CREATE TABLE device_inventory (device_id TEXT PRIMARY KEY, hardware TEXT, software TEXT)",
		"CREATE TABLE audit_log (id INTEGER PRIMARY KEY AUTOINCREMENT, user_id INTEGER, action TEXT NOT NULL, details TEXT, ip_address TEXT, target_user_id INTEGER, created_at TEXT DEFAULT (datetime('now')))",
	} {
		if _, err := s.d.Store.Exec(context.Background(), table); err != nil {
			t.Fatal(err)
		}
	}
}

func auditDetails(t *testing.T, s *site) []string {
	t.Helper()
	rows, err := store.Select(context.Background(), s.d.Store, `SELECT action, COALESCE(details, ''), COALESCE(user_id, 0) FROM audit_log ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var action, details string
		var user int64
		if err := rows.Scan(&action, &details, &user); err != nil {
			t.Fatal(err)
		}
		if user != roleIDs["admin"] {
			t.Errorf("entry %q is account %d's, want the admin's", details, user)
		}
		out = append(out, action+": "+details)
	}
	return out
}

// An address that is a device's at a site leaves from the site's relay
// node: the server sends nothing, and the answer and the audit entry name
// the device and the node.
func TestWakeOnLANOfADeviceAtASiteGoesThroughItsNode(t *testing.T) {
	s, nodes, local := wakeSite(t, nil)
	status, answer := s.post(s.signIn("admin"), "/api/toolkit/wol", `{"mac":"aa:bb:cc:dd:ee:0f","broadcast":"255.255.255.255"}`)
	want := `{"success":true,"data":{"mac":"AA:BB:CC:DD:EE:0F","broadcast":"","via":"node","device":"DEV-BRANCH","site":{"id":"site-branch","name":"Branch"},"node":{"id":"node-branch","name":"branch-1"}}}`
	if status != 200 || answer != want {
		t.Errorf("%d %s\nwant 200 %s", status, answer, want)
	}
	if ask := "node-branch site-branch AA:BB:CC:DD:EE:0F DEV-BRANCH"; len(nodes.asked) != 1 || nodes.asked[0] != ask {
		t.Errorf("asked %q, want %q", nodes.asked, ask)
	}
	if len(*local) != 0 {
		t.Errorf("the server sent to %v too", *local)
	}
	entries := auditDetails(t, s)
	if want := "wake_on_lan: Wake-on-LAN packet for AA:BB:CC:DD:EE:0F (device DEV-BRANCH) sent by relay node branch-1 (node-branch) at site Branch"; len(entries) != 1 || entries[0] != want {
		t.Errorf("audit %q, want %q", entries, want)
	}
}

// Every other address leaves from the server as before, and the answer
// says why: no device has it, the device is at no site, the site's node is
// offline or needs an update.
func TestWakeOnLANFallsBackToTheServer(t *testing.T) {
	s, nodes, local := wakeSite(t, nil)
	admin := s.signIn("admin")
	cases := []struct {
		name, mac string
		setup     func()
		want      string
	}{
		{"unknown address", "de:ad:be:ef:00:01", nil, `"via":"server","reason":"no_device"}}`},
		{"device at no site", "11:22:33:44:55:66", nil, `"via":"server","device":"DEV-HOME","reason":"no_site"}}`},
		{"node offline", "aa:bb:cc:dd:ee:0f", func() { nodes.online = false },
			`"via":"server","device":"DEV-BRANCH","site":{"id":"site-branch","name":"Branch"},"node":{"id":"node-branch","name":"branch-1"},"reason":"node_offline"}}`},
		{"node too old", "aa:bb:cc:dd:ee:0f", func() { nodes.online, nodes.old = true, true },
			`"via":"server","device":"DEV-BRANCH","site":{"id":"site-branch","name":"Branch"},"node":{"id":"node-branch","name":"branch-1"},"reason":"node_outdated"}}`},
	}
	for _, c := range cases {
		if c.setup != nil {
			c.setup()
		}
		*local, nodes.asked = nil, nil
		status, answer := s.post(admin, "/api/toolkit/wol", `{"mac":"`+c.mac+`","broadcast":"192.168.1.255"}`)
		if status != 200 || !strings.HasSuffix(answer, `"broadcast":"192.168.1.255",`+c.want) {
			t.Errorf("%s: %d %s, want it to end in %s", c.name, status, answer, c.want)
		}
		if len(*local) != 1 || (*local)[0] != "192.168.1.255:9" {
			t.Errorf("%s: the server sent to %v, want 192.168.1.255:9", c.name, *local)
		}
		if len(nodes.asked) != 0 {
			t.Errorf("%s: a node was asked: %v", c.name, nodes.asked)
		}
	}
	entries := auditDetails(t, s)
	if len(entries) != len(cases) || !strings.HasSuffix(entries[3], "(device DEV-BRANCH) sent from the server (node_outdated)") {
		t.Errorf("audit %q", entries)
	}
}

// An account reaches a node's LAN only through a device it may see: for
// any other account the address is like one no device has.
func TestWakeOnLANDoesNotReachANodeThroughADeviceOutOfScope(t *testing.T) {
	s, nodes, local := wakeSite(t, func(id string) bool { return id != "DEV-BRANCH" })
	status, answer := s.post(s.signIn("admin"), "/api/toolkit/wol", `{"mac":"aa:bb:cc:dd:ee:0f"}`)
	if want := `{"success":true,"data":{"mac":"AA:BB:CC:DD:EE:0F","broadcast":"255.255.255.255","via":"server","reason":"no_device"}}`; status != 200 || answer != want {
		t.Errorf("%d %s, want %s", status, answer, want)
	}
	if len(nodes.asked) != 0 || len(*local) != 1 {
		t.Errorf("asked %v, server sent to %v", nodes.asked, *local)
	}
}

// Without the device layer nobody's scope can be checked, so no device is
// taken from the inventory.
func TestWakeOnLANWithoutADeviceLayerKnowsNoDevice(t *testing.T) {
	nodes := &wakeNodes{online: true}
	s := newSite(t, Options{
		Network: Network{Lookup: resolving(nil), SendUDP: func(context.Context, []byte, *net.UDPAddr) error { return nil }},
		Wake:    Wake{Router: func() *wake.Router { return &wake.Router{Sites: nodes, Nodes: nodes, Hub: nodes} }},
	})
	wakeTables(t, s)
	if _, err := s.d.Store.Exec(context.Background(), `INSERT INTO device_inventory (device_id, hardware, software) VALUES ('DEV-BRANCH', '{"network_interfaces":[{"mac":"aa:bb:cc:dd:ee:0f"}]}', '{}')`); err != nil {
		t.Fatal(err)
	}
	_, answer := s.post(s.signIn("admin"), "/api/toolkit/wol", `{"mac":"aa:bb:cc:dd:ee:0f"}`)
	if !strings.Contains(answer, `"via":"server","reason":"no_device"`) || len(nodes.asked) != 0 {
		t.Errorf("%s, asked %v", answer, nodes.asked)
	}
}
