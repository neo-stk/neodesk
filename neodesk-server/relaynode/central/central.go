// Package central joins the relay node hub, the sites service, signal and
// billing in the central server: it is the hub's store, the signal
// server's site router and the receiver of what nodes report.
package central

import (
	"errors"
	"log"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/relay"
	"github.com/neodeskapp/neodesk/neodesk-server/relaynode/hub"
	"github.com/neodeskapp/neodesk/neodesk-server/relaynode/wire"
	"github.com/neodeskapp/neodesk/neodesk-server/signal"
	"github.com/neodeskapp/neodesk/neodesk-server/sites"
)

// Billing is the part of the billing service node sessions report to.
type Billing interface {
	ActivateRelay(uuid string)
	EndRelay(uuid string)
}

// Glue is the central side of relay nodes.
type Glue struct {
	DB      db.Database
	Sites   *sites.Service
	Hub     *hub.Hub // set after hub.New; nil until then
	Billing Billing  // optional
	// Signal serves the streams nodes forward (phase 3); nil when the
	// glue runs without a signal server.
	Signal *signal.Server
	// Pin is the SPKI sha256 of the control certificate and ControlPort
	// the control listener's port, for the enrollment string.
	Pin         string
	ControlPort int
	// OwnRelay reports whether addr is a relay address of this server. A
	// node that reports one of those as its own address loses it, so no
	// session meant for the central relay can be routed to it.
	OwnRelay func(addr string) bool
	// AuditLog is the server's event log, which the console's Server
	// events read; nil writes node events to the process log only.
	AuditLog AuditLog

	probes probes
	// sessionEnded hears of a node session's end (OnSessionEnded)
	sessionEnded atomic.Pointer[func(uuid string)]
	// legsRefused hears of the legs nodes refused (OnLegsRefused);
	// lastRefused is each node's last count by reason
	legsRefused atomic.Pointer[func(nodeID, reason string, n int64)]
	refusedMu   sync.Mutex
	lastRefused map[string]map[string]int64
	// connRefused hears of the client connections nodes refused
	// (OnConnectionRefused)
	connRefused atomic.Pointer[func(nodeID, addr, reason string, n int64)]
}

// OnSessionEnded names who hears that a node ended a session, as the
// central relay's session reporter tells it: the console, which writes the
// end of an unattended session it vouched for. nil for nobody.
func (g *Glue) OnSessionEnded(fn func(uuid string)) {
	if fn == nil {
		g.sessionEnded.Store(nil)
		return
	}
	g.sessionEnded.Store(&fn)
}

// Live is the session uuid while it runs on a relay node that signal
// sent it through, with the account and console session the ticket names.
func (g *Glue) Live(uuid string) (relay.LivePair, bool) {
	if g == nil || g.Hub == nil || uuid == "" {
		return relay.LivePair{}, false
	}
	for _, id := range viaNodes(signal.RelayVia(uuid)) {
		if pair, ok := g.Hub.Tickets(id).Live(uuid); ok {
			return pair, true
		}
	}
	return relay.LivePair{}, false
}

// AuditLog records server events (audit.Logger).
type AuditLog interface {
	Log(action audit.Action, actor, target string, details map[string]string)
}

// nodeAddr is addr unless it is one of the server's own relay addresses.
func (g *Glue) nodeAddr(nodeID, addr string) string {
	if addr == "" || g.OwnRelay == nil || !g.OwnRelay(addr) {
		return addr
	}
	g.Audit("relay_node.address_refused", map[string]string{"node_id": nodeID, "addr": addr})
	return ""
}

var defaultGlue atomic.Pointer[Glue]

// SetDefault makes g the glue the console reaches through Default.
func SetDefault(g *Glue) { defaultGlue.Store(g) }

// Default is the running central glue, nil when relay nodes are off.
func Default() *Glue { return defaultGlue.Load() }

// ---- hub.Store ----

// ConsumeEnrollmentToken uses the token for nodeID and returns its site.
func (g *Glue) ConsumeEnrollmentToken(token, nodeID string, now time.Time) (string, error) {
	t, err := g.DB.ConsumeSiteEnrollmentToken(sites.HashToken(token), nodeID, now)
	if err != nil {
		return "", err
	}
	return t.SiteID, nil
}

// GetRelayNodeByKey returns the node enrolled with the public key.
func (g *Glue) GetRelayNodeByKey(publicKey string) (*hub.Node, error) {
	n, err := g.DB.GetRelayNodeByKey(publicKey)
	if err != nil {
		if errors.Is(err, db.ErrSiteNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if n == nil {
		return nil, nil
	}
	return toHubNode(n), nil
}

// CreateRelayNode stores a node the hub just enrolled.
func (g *Glue) CreateRelayNode(n *hub.Node) error {
	err := g.DB.CreateRelayNode(&db.RelayNode{
		ID: n.ID, SiteID: n.SiteID, Name: n.Name, PublicKey: n.PublicKey,
		LANAddr: g.nodeAddr(n.ID, n.LanAddr), PublicAddr: g.nodeAddr(n.ID, n.PublicAddr), Version: n.Version,
		CreatedAt: httpx.TimeOf(n.CreatedAt), LastSeen: httpx.TimePtr(&n.CreatedAt),
	})
	if err == nil {
		g.Sites.Invalidate()
	}
	return err
}

// UpdateRelayNodeState records what a node said in its hello.
func (g *Glue) UpdateRelayNodeState(id, version, lanAddr, publicAddr string, _ time.Time) error {
	return g.Sites.UpdateNodeState(id, version, g.nodeAddr(id, lanAddr), g.nodeAddr(id, publicAddr))
}

// GetSite returns the node's site, nil when the site or its organization
// is gone, so the hub refuses the node.
func (g *Glue) GetSite(id string) (*hub.Site, error) {
	s, err := g.DB.GetSite(id)
	if err != nil {
		if errors.Is(err, db.ErrSiteNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if s == nil {
		return nil, nil
	}
	if s.OrgID != "" {
		if org, err := g.DB.GetOrganization(s.OrgID); err != nil || org == nil {
			return nil, nil
		}
	}
	return &hub.Site{ID: s.ID, OrgID: s.OrgID, Name: s.Name}, nil
}

func toHubNode(n *db.RelayNode) *hub.Node {
	return &hub.Node{
		ID: n.ID, SiteID: n.SiteID, Name: n.Name, PublicKey: n.PublicKey,
		LanAddr: n.LANAddr, PublicAddr: n.PublicAddr, Version: n.Version,
		CreatedAt: n.CreatedAt.Time, Revoked: n.Revoked(),
	}
}

// ---- hub.Events ----

// NodeSessionStarted meters a node session like a central one. For a
// session over two nodes only the accepting node's reports come here
// (the hub keeps the dialing node's to itself), so a session is billed
// and ended once.
func (g *Glue) NodeSessionStarted(_ string, uuid string) {
	if g.Billing != nil {
		g.Billing.ActivateRelay(uuid)
	}
}

// NodeSessionEnded ends billing and the session record.
func (g *Glue) NodeSessionEnded(nodeID, uuid string, up, down int64) {
	if g.Billing != nil {
		g.Billing.EndRelay(uuid)
	}
	if err := g.DB.EndPeerConnectionSessionByRelay(uuid); err != nil {
		log.Printf("[relay-node] end connection session for relay %s on node %s: %v", uuid, nodeID, err)
	}
	signal.ForgetRelayVia(uuid)
	if fn := g.sessionEnded.Load(); fn != nil {
		(*fn)(uuid)
	}
}

// NodeRelayedSession reports whether signal sent the session uuid through
// the node, from memory or, after a restart, from the session record.
func (g *Glue) NodeRelayedSession(nodeID, uuid string) bool {
	via := signal.RelayVia(uuid)
	if via == "" {
		if r, ok := g.DB.(interface {
			ConnectionSessionRelayVia(relayUUID string) (string, error)
		}); ok {
			via, _ = r.ConnectionSessionRelayVia(uuid)
		}
	}
	return viaHasNode(via, nodeID)
}

// viaNodes are the nodes a relay_via value ("node:<id>", "nodes:<a>,<b>")
// names, none for any other value.
func viaNodes(via string) []string {
	if id, ok := strings.CutPrefix(via, "node:"); ok && id != "" {
		return []string{id}
	}
	if ids, ok := strings.CutPrefix(via, "nodes:"); ok {
		var out []string
		for _, id := range strings.Split(ids, ",") {
			if id != "" {
				out = append(out, id)
			}
		}
		return out
	}
	return nil
}

// viaHasNode reports whether a relay_via value ("node:<id>",
// "nodes:<a>,<b>") names the node.
func viaHasNode(via, nodeID string) bool {
	if nodeID == "" {
		return false
	}
	if id, ok := strings.CutPrefix(via, "node:"); ok {
		return id == nodeID
	}
	if ids, ok := strings.CutPrefix(via, "nodes:"); ok {
		for _, id := range strings.Split(ids, ",") {
			if id == nodeID {
				return true
			}
		}
	}
	return false
}

// nodeLegReasons are the reasons a node may count refused legs by
// (wire.LegRefused*); counts of any other reason are not taken.
var nodeLegReasons = map[string]bool{
	wire.LegRefusedNoTicket: true, wire.LegRefusedWrongKey: true, wire.LegRefusedRate: true,
	wire.LegRefusedHandshake: true, wire.LegRefusedBadFrame: true,
}

// maxLegRefusalsPerReport is the most refused legs one stats report may
// add for a reason; more is no plausible count and is not told.
const maxLegRefusalsPerReport = 100_000

// NodeStats hands the legs a node refused since its last stats to
// OnLegsRefused; the hub keeps the other counts for the console.
//
// The counts are the node's own word: its identity is proven (its key),
// what it counts is not. So only the reasons of wire.LegRefused* are
// taken, and only growth from 1 to maxLegRefusalsPerReport per report. A
// node counts since it started and says nothing about when that was: the
// first stats this process gets from a node, and a count lower than the
// last one (a node that started again, or one that says so), are where
// counting starts again, and tell nothing.
func (g *Glue) NodeStats(nodeID string, st wire.Stats) {
	fn := g.legsRefused.Load()
	if fn == nil {
		return
	}
	g.refusedMu.Lock()
	if g.lastRefused == nil {
		g.lastRefused = map[string]map[string]int64{}
	}
	last, seen := g.lastRefused[nodeID]
	now := map[string]int64{}
	news := map[string]int64{}
	for reason, n := range st.LegsRefused {
		if !nodeLegReasons[reason] || n < 0 {
			continue
		}
		now[reason] = n
		delta := n - last[reason]
		if seen && delta > 0 && delta <= maxLegRefusalsPerReport {
			news[reason] = delta
		}
	}
	g.lastRefused[nodeID] = now
	g.refusedMu.Unlock()
	for reason, n := range news {
		(*fn)(nodeID, reason, n)
	}
}

// OnLegsRefused names who hears of the legs a relay node refused, by node,
// reason (wire.LegRefused*) and how many since the node's last stats; nil
// for nobody. Nodes count them without the addresses they came from.
func (g *Glue) OnLegsRefused(fn func(nodeID, reason string, n int64)) {
	if fn == nil {
		g.legsRefused.Store(nil)
		return
	}
	g.legsRefused.Store(&fn)
}

// connReasons are the reasons a node's relay refuses a client connection
// for (relay.Server.SetRefusalReporter); a report with another is not
// taken.
var connReasons = map[string]bool{"no_server_key": true, "connection_limit": true, "unknown_session": true}

// NodeRefused hands the client connections a node's relay refused to
// OnConnectionRefused. The address and the count are the node's own word,
// like its leg counts (NodeStats): only a known reason, an address that is
// one and a plausible count are taken.
func (g *Glue) NodeRefused(nodeID, addr, reason string, n int64) {
	fn := g.connRefused.Load()
	if fn == nil || !connReasons[reason] || n < 1 || n > maxLegRefusalsPerReport {
		return
	}
	if addr != "" {
		ip := net.ParseIP(addr)
		if ip == nil {
			return
		}
		addr = ip.String()
	}
	(*fn)(nodeID, addr, reason, n)
}

// OnConnectionRefused names who hears of the client connections a relay
// node refused: the node, the address ("" when the node kept none), the
// central relay's word for the reason and how many; nil for nobody.
func (g *Glue) OnConnectionRefused(fn func(nodeID, addr, reason string, n int64)) {
	if fn == nil {
		g.connRefused.Store(nil)
		return
	}
	g.connRefused.Store(&fn)
}

// ---- signal.SiteRouter ----

// NodeRoute is the relay node route of a session, if the peers' site has
// a connected node.
func (g *Glue) NodeRoute(initiatorID string, initiatorIP net.IP, targetID string, targetIP net.IP) (signal.NodeRelay, bool) {
	if g.Hub == nil {
		return signal.NodeRelay{}, false
	}
	r := g.Sites.Route(initiatorID, initiatorIP, targetID, targetIP)
	switch r.Kind {
	case sites.Same:
		if r.A == nil || !g.Hub.Online(r.A.ID) {
			return signal.NodeRelay{}, false
		}
		return signal.NodeRelay{
			Addr: r.InitiatorAddr, TargetAddr: r.TargetAddr,
			Tickets: g.Hub.Tickets(r.A.ID), Via: "node:" + r.A.ID,
		}, true
	case sites.Pair:
		return g.pairRoute(r)
	}
	return signal.NodeRelay{}, false
}

// NodeForAddr maps the relay address a target already dials to its
// node, only when the sites service says that node may relay this pair
// (same organization, a site of one of the peers).
func (g *Glue) NodeForAddr(addr, initiatorID string, initiatorIP net.IP, targetID string, targetIP net.IP) (signal.NodeRelay, bool) {
	if g.Hub == nil {
		return signal.NodeRelay{}, false
	}
	n, ia, ta, ok := g.Sites.NodeForAddr(initiatorID, initiatorIP, targetID, targetIP, addr)
	if !ok || !g.Hub.Online(n.ID) {
		return signal.NodeRelay{}, false
	}
	return signal.NodeRelay{Addr: ia, TargetAddr: ta, Tickets: g.Hub.Tickets(n.ID), Via: "node:" + n.ID}, true
}

// ForwardedNodeRoute is the relay node route of a session in which a peer
// reaches this server only through a relay node (D18).
func (g *Glue) ForwardedNodeRoute(initiatorID string, initiatorIP net.IP, initiatorNode, targetID string, targetIP net.IP, targetNode string) (signal.NodeRelay, bool) {
	if g.Hub == nil {
		return signal.NodeRelay{}, false
	}
	r := g.Sites.RouteForwarded(initiatorID, initiatorIP, initiatorNode, targetID, targetIP, targetNode)
	switch r.Kind {
	case sites.Same:
		return g.singleRoute(&r)
	case sites.Pair:
		return g.pairRoute(r)
	}
	return signal.NodeRelay{}, false
}

// NodeServes is signal.NodeOwner: the node belongs to an organization of the
// device.
func (g *Glue) NodeServes(nodeID, deviceID string) bool {
	return g.Sites.NodeServes(nodeID, deviceID)
}

// ForwardClientAllowed is hub.ForwardClientChecker: a node speaks only
// for computers at private addresses or in its site's networks.
func (g *Glue) ForwardClientAllowed(nodeID string, ip net.IP) bool {
	return g.Sites.ForwardClientAllowed(nodeID, ip)
}

// ---- hub.Forwarder ----

// ForwardTCP hands a forwarded stream to the signal server.
func (g *Glue) ForwardTCP(nodeID, service string, c net.Conn) {
	if g.Signal == nil {
		c.Close()
		return
	}
	g.Signal.ServeForwardedTCP(nodeID, service, c)
}

// ForwardUDP hands a node's UDP forwarding to the signal server.
func (g *Glue) ForwardUDP(nodeID string, ch *hub.UDPChannel) {
	if g.Signal == nil {
		return
	}
	g.Signal.ServeForwardedUDP(nodeID, ch)
}

// ForwardedDevices is how many peers reach this server through the node
// now (the console's forwarded_devices).
func (g *Glue) ForwardedDevices(nodeID string) int {
	if g.Signal == nil {
		return 0
	}
	return g.Signal.ForwardedPeers(nodeID)
}

// RevokeForPeer drops a banned peer's unclaimed tickets on every node.
func (g *Glue) RevokeForPeer(peer string) {
	if g.Hub != nil {
		g.Hub.RevokeForPeer(peer)
	}
}

// ---- hub.Auditor ----

// Audit records node security events in the server's event log: the
// node is the target, the address the node connected from the actor.
func (g *Glue) Audit(event string, fields map[string]string) {
	if g.AuditLog != nil {
		actor := fields["remote"]
		if actor == "" {
			actor = "relay_node"
		}
		g.AuditLog.Log(audit.Action(event), actor, fields["node_id"], fields)
		return
	}
	var b strings.Builder
	for k, v := range fields {
		b.WriteString(" ")
		b.WriteString(k)
		b.WriteString("=")
		b.WriteString(v)
	}
	log.Printf("[audit] %s%s", event, b.String())
}

var (
	_ hub.Store                = (*Glue)(nil)
	_ hub.SessionOwner         = (*Glue)(nil)
	_ hub.Events               = (*Glue)(nil)
	_ hub.ConnectEvents        = (*Glue)(nil)
	_ hub.ProbeEvents          = (*Glue)(nil)
	_ hub.LegEvents            = (*Glue)(nil)
	_ hub.Auditor              = (*Glue)(nil)
	_ signal.SiteRouter        = (*Glue)(nil)
	_ signal.ForwardRouter     = (*Glue)(nil)
	_ hub.Forwarder            = (*Glue)(nil)
	_ hub.ForwardClientChecker = (*Glue)(nil)
)
