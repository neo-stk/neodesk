package hub

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/relaynode/wire"
)

// DefaultWakeBudget is how long Wake waits for the node's answer when its
// context has no deadline.
const DefaultWakeBudget = 5 * time.Second

// Errors of Wake.
var (
	// ErrNoWake is a node whose release can't send wake-on-LAN packets.
	ErrNoWake = errors.New("relay node is too old to send wake-on-LAN packets")
	// ErrOtherSite is a wake for a device at another site than the node.
	ErrOtherSite = errors.New("relay node is at another site than the device")
	// ErrWakeRefused is the node's refusal; the text after it is its reason
	// (wire.WakeRefused*, wire.WakeFailedSend).
	ErrWakeRefused = errors.New("relay node refused the wake-on-LAN packet")
)

// Features reports whether the node is online and its hello named the
// feature (wire.Feature*).
func (h *Hub) Features(nodeID, feature string) bool {
	nc := h.conn(nodeID)
	return nc != nil && nc.hello.Has(feature)
}

// Wake asks the node to send the wake-on-LAN packet of mac into its LAN,
// for the device at site siteID, and waits for its answer. The hub asks
// only a node of that site (ErrOtherSite) that is online (ErrOffline) and
// named wire.FeatureWake in its hello (ErrNoWake): an older node gets no
// frame it would not understand. ErrWakeRefused is the node's own no,
// ErrUnavailable an answer that did not come.
func (h *Hub) Wake(ctx context.Context, nodeID, siteID, mac, device string) error {
	h.mu.Lock()
	var nc *nodeConn
	nodeSite := ""
	if n := h.nodes[nodeID]; n != nil {
		nc, nodeSite = n.conn, n.siteID
	}
	h.mu.Unlock()
	if nc == nil {
		return ErrOffline
	}
	if siteID == "" || nodeSite != siteID {
		return ErrOtherSite
	}
	if !nc.hello.Has(wire.FeatureWake) {
		return ErrNoWake
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultWakeBudget)
		defer cancel()
	}
	id := h.nextID.Add(1)
	ch := nc.addAck(id)
	if ch == nil {
		return ErrOffline
	}
	defer nc.removeAck(id)
	if err := nc.send(wire.Wake{ID: id, SiteID: siteID, MAC: mac, Device: device}); err != nil {
		return fmt.Errorf("%w: send failed", ErrUnavailable)
	}
	select {
	case a := <-ch:
		if !a.OK {
			return fmt.Errorf("%w: %s", ErrWakeRefused, a.Err)
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%w: no answer in time", ErrUnavailable)
	case <-nc.done:
		return fmt.Errorf("%w: connection lost", ErrUnavailable)
	}
}
