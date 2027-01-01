// Package wake decides where a wake-on-LAN packet leaves from: the relay
// node of the device's site, which is in the device's LAN, or this server.
package wake

import (
	"context"
	"errors"
	"log"
	"net"
	"sort"
	"strings"
	"sync/atomic"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/clientaddr"
	"github.com/neodeskapp/neodesk/neodesk-server/relaynode/hub"
	"github.com/neodeskapp/neodesk/neodesk-server/relaynode/wire"
	"github.com/neodeskapp/neodesk/neodesk-server/wol"
)

// Where a packet left from (Result.Via).
const (
	ViaNode   = "node"
	ViaServer = "server"
)

// Why the server sent the packet itself (Result.Reason). "" with ViaNode.
const (
	// ReasonNoDevice: the request names no device, so there is no site.
	ReasonNoDevice = "no_device"
	// ReasonNoSite: the device is at no site.
	ReasonNoSite = "no_site"
	// ReasonNoNode: the device's site has no relay node.
	ReasonNoNode = "no_node"
	// ReasonNodeOffline: the site's relay nodes are offline.
	ReasonNodeOffline = "node_offline"
	// ReasonNodeOutdated: the site's relay node is online, but its release
	// can't send wake-on-LAN packets: it needs an update.
	ReasonNodeOutdated = "node_outdated"
	// ReasonNodeFailed: the node was asked and did not send the packet.
	ReasonNodeFailed = "node_failed"
)

// Ref names a site or a relay node.
type Ref struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// Result is where the packet of one wake left from.
type Result struct {
	// Via is ViaNode or ViaServer.
	Via string `json:"via"`
	// Site is the device's site, nil for none.
	Site *Ref `json:"site,omitempty"`
	// Node is the relay node that sent the packet (ViaNode), or the one
	// that could not (ReasonNodeOffline, ReasonNodeOutdated,
	// ReasonNodeFailed).
	Node *Ref `json:"node,omitempty"`
	// Reason is why the server sent the packet, "" with ViaNode.
	Reason string `json:"reason,omitempty"`
	// Detail is the node's own word with ReasonNodeFailed.
	Detail string `json:"detail,omitempty"`
}

// Fields adds the route to the fields of an audit entry.
func (r Result) Fields(fields map[string]string) map[string]string {
	if fields == nil {
		fields = map[string]string{}
	}
	fields["via"] = r.Via
	if r.Site != nil {
		fields["site_id"], fields["site"] = r.Site.ID, r.Site.Name
	}
	if r.Node != nil && r.Via == ViaNode {
		fields["node_id"], fields["node"] = r.Node.ID, r.Node.Name
	}
	if r.Reason != "" {
		fields["reason"] = r.Reason
	}
	return fields
}

// Members adds the route to a JSON answer.
func (r Result) Members(answer map[string]any) map[string]any {
	answer["via"] = r.Via
	if r.Site != nil {
		answer["site"] = r.Site
	}
	if r.Node != nil {
		answer["node"] = r.Node
	}
	if r.Reason != "" {
		answer["reason"] = r.Reason
	}
	if r.Detail != "" {
		answer["detail"] = r.Detail
	}
	return answer
}

// Sites finds the site of a device (sites.Service).
type Sites interface {
	DeviceSite(deviceID string, addr net.IP) *db.Site
}

// Nodes lists the relay nodes of a site (db.Database).
type Nodes interface {
	ListRelayNodes(siteID string) ([]db.RelayNode, error)
}

// Hub reaches the relay nodes (hub.Hub).
type Hub interface {
	Online(nodeID string) bool
	Features(nodeID, feature string) bool
	Wake(ctx context.Context, nodeID, siteID, mac, device string) error
}

// Router sends wake-on-LAN packets through relay nodes. The zero Router
// (and a nil one) knows no sites: every packet leaves from the server.
type Router struct {
	Sites Sites
	Nodes Nodes
	Hub   Hub
}

var defaultRouter atomic.Pointer[Router]

// SetDefault makes r the router of the running server: main sets it once
// the relay node hub listens.
func SetDefault(r *Router) { defaultRouter.Store(r) }

// Default is the running server's router, nil while relay nodes are off.
func Default() *Router { return defaultRouter.Load() }

// Device is the computer to wake.
type Device struct {
	// ID is the device's id, "" for a bare MAC address.
	ID string
	// IP is the address the device registered from last ("1.2.3.4",
	// "1.2.3.4:5678", "::ffff:1.2.3.4"): it places a device without a pin
	// at the site whose network holds it.
	IP string
}

// HasSite reports whether the device is at a site.
func (r *Router) HasSite(dev Device) bool {
	return r != nil && r.Sites != nil && dev.ID != "" && r.Sites.DeviceSite(dev.ID, clientaddr.ParseIP(dev.IP)) != nil
}

// Send sends the wake-on-LAN packet of mac for the device: through an
// online relay node of the device's site that can send it, else by local,
// the server's own send as it was before sites. The result says which and
// why; err is local's error (the node path never fails the wake, it falls
// back to local).
func (r *Router) Send(ctx context.Context, dev Device, mac net.HardwareAddr, local func() error) (Result, error) {
	res := r.viaNode(ctx, dev, mac)
	if res.Via == ViaNode {
		return res, nil
	}
	return res, local()
}

// viaNode tries the node path. Via is ViaNode when a node sent the packet,
// else ViaServer with the reason the server has to.
func (r *Router) viaNode(ctx context.Context, dev Device, mac net.HardwareAddr) Result {
	res := Result{Via: ViaServer}
	if dev.ID == "" {
		res.Reason = ReasonNoDevice
		return res
	}
	if r == nil || r.Sites == nil || r.Nodes == nil || r.Hub == nil {
		res.Reason = ReasonNoSite
		return res
	}
	site := r.Sites.DeviceSite(dev.ID, clientaddr.ParseIP(dev.IP))
	if site == nil {
		res.Reason = ReasonNoSite
		return res
	}
	res.Site = &Ref{ID: site.ID, Name: site.Name}
	all, err := r.Nodes.ListRelayNodes(site.ID)
	if err != nil {
		log.Printf("[wake] relay nodes of site %s: %v", site.ID, err)
	}
	var nodes []db.RelayNode
	for _, n := range all {
		// The list is the site's; the check keeps a node of another site
		// out even if a store answered with more
		if n.SiteID == site.ID && !n.Revoked() {
			nodes = append(nodes, n)
		}
	}
	if len(nodes) == 0 {
		res.Reason = ReasonNoNode
		return res
	}
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID < nodes[j].ID })
	res.Reason = ReasonNodeOffline
	res.Node = ref(nodes[0])
	for _, n := range nodes {
		if !r.Hub.Online(n.ID) {
			continue
		}
		if !r.Hub.Features(n.ID, wire.FeatureWake) {
			if res.Reason == ReasonNodeOffline {
				res.Reason, res.Node = ReasonNodeOutdated, ref(n)
			}
			continue
		}
		err := r.Hub.Wake(ctx, n.ID, site.ID, wol.Format(mac), dev.ID)
		if err == nil {
			return Result{Via: ViaNode, Site: res.Site, Node: ref(n)}
		}
		log.Printf("[wake] relay node %s did not send the packet for device %s: %v", n.ID, dev.ID, err)
		switch {
		case errors.Is(err, hub.ErrNoWake):
			if res.Reason == ReasonNodeOffline {
				res.Reason, res.Node = ReasonNodeOutdated, ref(n)
			}
		case errors.Is(err, hub.ErrOffline):
		default:
			res.Reason, res.Node, res.Detail = ReasonNodeFailed, ref(n), detail(err)
		}
	}
	return res
}

func ref(n db.RelayNode) *Ref {
	name := n.Name
	if name == "" {
		name = n.ID
	}
	return &Ref{ID: n.ID, Name: name}
}

// detail is the node's reason of a refusal ("wrong_site"), else the error.
func detail(err error) string {
	text := err.Error()
	if errors.Is(err, hub.ErrWakeRefused) {
		if i := strings.LastIndex(text, ": "); i >= 0 {
			return text[i+2:]
		}
	}
	return text
}
