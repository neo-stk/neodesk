package agent

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/relaynode/hub"
	"github.com/neodeskapp/neodesk/neodesk-server/relaynode/wire"
)

// sentPackets records the MACs a node sent magic packets for.
type sentPackets struct {
	mu   sync.Mutex
	macs []string
	err  error
}

func (s *sentPackets) send(mac net.HardwareAddr) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	s.macs = append(s.macs, mac.String())
	return nil
}

func (s *sentPackets) list() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.macs...)
}

// wakeNode runs a node at the site that records its packets.
func (e *env) wakeNode(site, token string, mod func(*Config)) (*Agent, *sentPackets) {
	e.t.Helper()
	e.store.AddSite(site, "org-1")
	e.store.AddToken(token, site)
	sent := &sentPackets{}
	mods := []func(*Config){func(cfg *Config) { cfg.SendWake = sent.send }}
	if mod != nil {
		mods = append(mods, mod)
	}
	a := e.agent(e.t.TempDir(), wire.Join{Server: e.hub.Addr().String(), Pin: e.pin, Token: token}.Encode(), mods...)
	e.run(a)
	waitFor(e.t, "node online", func() bool { return a.NodeID() != "" && e.hub.Online(a.NodeID()) })
	return a, sent
}

// Two sites, a node each: the packet for a device of the branch leaves
// from the branch's node and from no other.
func TestTheNodeSendsThePacketCentralAsksFor(t *testing.T) {
	e := newEnv(t)
	_, officeSent := e.wakeNode("site-1", "tok-office", nil)
	branch, branchSent := e.wakeNode("site-2", "tok-branch", nil)

	if err := e.hub.Wake(context.Background(), branch.NodeID(), "site-2", "aa-bb-cc-dd-ee-0f", "DEV2"); err != nil {
		t.Fatalf("wake through the branch node: %v", err)
	}
	if got := branchSent.list(); len(got) != 1 || got[0] != "aa:bb:cc:dd:ee:0f" {
		t.Errorf("the branch node sent %v, want the one packet", got)
	}
	if got := officeSent.list(); len(got) != 0 {
		t.Errorf("the office node sent %v for a device of the branch", got)
	}
}

// The node sends only for devices at its own site: a request that names
// another site is refused whatever MAC it carries, also when it comes over
// the node's own control connection.
func TestTheNodeRefusesAMACFromAnotherSite(t *testing.T) {
	e := newEnv(t)
	office, sent := e.wakeNode("site-1", "tok-office", nil)

	// Central's own check comes first
	if err := e.hub.Wake(context.Background(), office.NodeID(), "site-2", "AA:BB:CC:DD:EE:0F", "DEV2"); !errors.Is(err, hub.ErrOtherSite) {
		t.Errorf("hub: got %v, want ErrOtherSite", err)
	}
	// The node's: the frame as a central without that check would send it
	for _, site := range []string{"site-2", ""} {
		ack := office.wake(wire.Wake{ID: 7, SiteID: site, MAC: "AA:BB:CC:DD:EE:0F", Device: "DEV2"})
		if ack.OK || ack.Err != wire.WakeRefusedSite || ack.ID != 7 {
			t.Errorf("site %q: ack %+v, want the refusal wrong_site", site, ack)
		}
	}
	if got := sent.list(); len(got) != 0 {
		t.Errorf("the node sent %v", got)
	}
	// Its own site goes through
	if ack := office.wake(wire.Wake{ID: 8, SiteID: "site-1", MAC: "AA:BB:CC:DD:EE:0F"}); !ack.OK {
		t.Errorf("own site: ack %+v", ack)
	}
	if got := sent.list(); len(got) != 1 {
		t.Errorf("own site: the node sent %v", got)
	}
}

func TestTheNodeRefusesWhatIsNoMACAndReportsAFailedSend(t *testing.T) {
	e := newEnv(t)
	node, sent := e.wakeNode("site-1", "tok-office", nil)
	err := e.hub.Wake(context.Background(), node.NodeID(), "site-1", "not-a-mac", "DEV1")
	if !errors.Is(err, hub.ErrWakeRefused) || err.Error() != hub.ErrWakeRefused.Error()+": "+wire.WakeRefusedMAC {
		t.Errorf("no MAC: %v", err)
	}
	sent.mu.Lock()
	sent.err = errors.New("network is unreachable")
	sent.mu.Unlock()
	err = e.hub.Wake(context.Background(), node.NodeID(), "site-1", "AA:BB:CC:DD:EE:0F", "DEV1")
	if !errors.Is(err, hub.ErrWakeRefused) || err.Error() != hub.ErrWakeRefused.Error()+": "+wire.WakeFailedSend {
		t.Errorf("failed send: %v", err)
	}
}

// NODE_WAKE=N: the node refuses every wake and says that it is turned
// off, which central can tell from a node too old to send one.
func TestANodeWithWakeTurnedOffRefuses(t *testing.T) {
	e := newEnv(t)
	node, sent := e.wakeNode("site-1", "tok-office", func(c *Config) { c.NoWake = true })
	err := e.hub.Wake(context.Background(), node.NodeID(), "site-1", "AA:BB:CC:DD:EE:0F", "DEV1")
	if !errors.Is(err, hub.ErrWakeRefused) || err.Error() != hub.ErrWakeRefused.Error()+": "+wire.WakeRefusedOff {
		t.Errorf("got %v, want the refusal disabled", err)
	}
	if got := sent.list(); len(got) != 0 {
		t.Errorf("the node sent %v", got)
	}
}
