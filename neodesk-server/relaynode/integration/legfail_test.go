package integration

import (
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/neodeskapp/neodesk/neodesk-server/codec"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"github.com/neodeskapp/neodesk/neodesk-server/sites"
)

// legGate stands in for the path to a node's leg listener: it forwards
// while open and cuts every connection once closed, like a firewall that
// starts resetting the port after the nodes probed each other. It keeps
// its port when closed: a port it gave up could go to another test's
// listener, where node A's dial would hang in the TLS handshake until its
// 5 s timeout instead of failing at once (#411).
type legGate struct {
	ln     net.Listener
	mu     sync.Mutex
	target string
	shut   bool
}

func startLegGate(t *testing.T) *legGate {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g := &legGate{ln: ln}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go g.serve(c)
		}
	}()
	return g
}

func (g *legGate) addr() string { return g.ln.Addr().String() }

func (g *legGate) setTarget(addr string) {
	g.mu.Lock()
	g.target = addr
	g.mu.Unlock()
}

// close makes every later connection end at once, before a TLS handshake.
func (g *legGate) close() {
	g.mu.Lock()
	g.shut = true
	g.mu.Unlock()
}

func (g *legGate) serve(c net.Conn) {
	defer c.Close()
	g.mu.Lock()
	target, shut := g.target, g.shut
	g.mu.Unlock()
	if target == "" || shut {
		return
	}
	up, err := net.DialTimeout("tcp", target, 3*time.Second)
	if err != nil {
		return
	}
	defer up.Close()
	go func() { io.Copy(up, c); up.Close() }()
	io.Copy(c, up)
}

// TestALegThatFailsMovesTheNextSessionToTheOtherDirection: the probes
// found node B's leg listener reachable, then the path to it breaks. The
// session that hits the broken path fails at node A's dial; the next one
// must not take the same direction again until the next probe round
// (minutes later) but run over both nodes with node B dialing node A.
func TestALegThatFailsMovesTheNextSessionToTheOtherDirection(t *testing.T) {
	s := newServer(t)
	siteA := s.site("Site A", "10.1.0.0/16")
	siteB := s.site("Site B", "10.2.0.0/16")
	gate := startLegGate(t)
	a := s.startNode(siteA, nil)
	b := s.startNode(siteB, &nodeOpts{legPublic: gate.addr()})
	// The round after the nodes connected finds the gate shut; then it
	// opens and a round finds node B reachable through it
	waitFor(t, "first probe round", 5*time.Second, func() bool { return s.reachOK(a.id, b.id) != "" })
	gate.setTarget(b.legAddr)
	s.glue.ProbeRound()
	// Each direction is probed, and its result comes, at its own time
	waitFor(t, "probes reachable in both directions", 15*time.Second, func() bool {
		return s.reachOK(a.id, b.id) == "ok" && s.reachOK(b.id, a.id) == "ok"
	})
	ini, tgt := newDevice("INI"), newDevice("TGT")
	s.pin(siteA, ini)
	s.pin(siteB, tgt)
	waitFor(t, "sessions go from node A to node B", 15*time.Second, func() bool {
		r := s.route(ini, tgt)
		return r.Kind == sites.Pair && !r.Reverse
	})
	gate.close()
	if ln, err := net.Listen("tcp", gate.addr()); err == nil {
		ln.Close()
		t.Fatal("the closed gate gave its port up, another listener could take it")
	}

	// The first session: node A dials node B through the closed gate and
	// drops the initiator
	tgtUDP := s.registerTargetAt(tgt, s.signalAddr)
	sig := s.dialInitiatorAt(ini, s.signalAddr)
	id := uuid.NewString()
	licence := s.kp.PublicKeyBase64()
	if err := codec.WriteRawProto(sig, &pb.RendezvousMessage{Union: &pb.RendezvousMessage_RequestRelay{RequestRelay: &pb.RequestRelay{
		Id: tgt.id, Uuid: id, LicenceKey: licence,
	}}}); err != nil {
		t.Fatal(err)
	}
	m, err := codec.ReadRawProto(sig, 5*time.Second)
	if err != nil || m.GetRelayResponse().GetRelayServer() != a.relayAddr {
		t.Fatalf("RelayResponse %v (%v), want node A %s", m, err, a.relayAddr)
	}
	readUDP(t, tgtUDP, func(m *pb.RendezvousMessage) bool { return m.GetRequestRelay() != nil })
	iniRelay := dialRelay(t, a.relayAddr, id, licence)
	defer iniRelay.Close()
	// The gate cuts the connection at once; the wait is longer than node
	// A's own dial timeout (5 s), so a slow machine still sees the failure
	waitFor(t, "node A's leg to node B fails", 15*time.Second, func() bool {
		return strings.Contains(a.logs.String(), "Leg of UUID "+id[:8]+" to "+gate.addr()+" failed")
	})

	// Central learns of it at once: A -> B is now known unreachable
	waitFor(t, "probe A -> B stored as unreachable after the failed leg", 5*time.Second, func() bool {
		return s.reachOK(a.id, b.id) == "failed"
	})

	ini2, tgt2 := newDevice("INI"), newDevice("TGT")
	s.pin(siteA, ini2)
	s.pin(siteB, tgt2)
	waitFor(t, "sessions go from node B to node A", 15*time.Second, func() bool {
		r := s.route(ini2, tgt2)
		return r.Kind == sites.Pair && r.Reverse
	})
	ses := s.connect(ini2, tgt2)
	defer ses.close()
	if ses.initiatorRelay != a.relayAddr || ses.targetRelay != b.relayAddr {
		t.Fatalf("initiator told %q, target told %q; want node A %q and node B %q",
			ses.initiatorRelay, ses.targetRelay, a.relayAddr, b.relayAddr)
	}
	if !strings.Contains(b.logs.String(), "Leg of UUID "+ses.uuid[:8]+" to "+a.legAddr+" open") {
		t.Fatalf("node B did not dial node A for the second session:\nnode A:\n%s\nnode B:\n%s", a.logs.String(), b.logs.String())
	}
	if s.relayPaired.has(ses.uuid) {
		t.Fatal("the central relay paired the second session")
	}
}

// reachOK is the stored probe result of from reaching to: "ok",
// "failed" or "" when there is none.
func (s *server) reachOK(from, to string) string {
	rows, err := s.db.ListSiteReachability()
	if err != nil {
		s.t.Fatal(err)
	}
	for _, r := range rows {
		if r.FromNode == from && r.ToNode == to {
			if r.OK {
				return "ok"
			}
			return "failed"
		}
	}
	return ""
}
