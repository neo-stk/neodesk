package meshcentral

import (
	"context"
	"crypto/rsa"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// recordedQueue is an enrollment queue that keeps the requests.
type recordedQueue struct {
	mu   sync.Mutex
	reqs []MeshEnrollment
}

func (q *recordedQueue) QueueMeshAgent(req MeshEnrollment) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.reqs = append(q.reqs, req)
	return nil
}

func (q *recordedQueue) taken() []MeshEnrollment {
	q.mu.Lock()
	defer q.mu.Unlock()
	return append([]MeshEnrollment(nil), q.reqs...)
}

// agentHandshakeHold sends the agent side of the handshake and returns the
// open socket and a function that waits up to d for the server's
// AuthConfirm (true) or reports the socket closed or silent (false). Unlike
// agentHandshakeAs it does not wait for the confirm itself, so a held
// (pending) agent can be tested.
func agentHandshakeHold(t *testing.T, ctx context.Context, url string, agentKey *rsa.PrivateKey, agentCert, meshRaw []byte, hostname string) (*websocket.Conn, func(d time.Duration) bool) {
	t.Helper()
	conn, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	conn.SetReadLimit(-1)
	t.Cleanup(func() { conn.CloseNow() })
	read := func(want uint16) ([]byte, bool) {
		for {
			typ, data, err := conn.Read(ctx)
			if err != nil {
				return nil, false
			}
			if typ == websocket.MessageBinary && len(data) >= 2 && readU16(data, 0) == want {
				return data, true
			}
		}
	}
	webHash := make([]byte, sha384Size)
	agentNonce := random48()
	authReq := make([]byte, 98)
	binary.BigEndian.PutUint16(authReq[0:2], cmdAuthRequest)
	copy(authReq[50:98], agentNonce)
	if err := conn.Write(ctx, websocket.MessageBinary, authReq); err != nil {
		t.Fatal(err)
	}
	resp, ok := read(cmdAuthRequest)
	if !ok {
		t.Fatal("no auth request answer")
	}
	serverNonce := append([]byte(nil), resp[50:98]...)
	if _, ok := read(cmdAuthVerify); !ok {
		t.Fatal("no auth verify")
	}
	sig := signAgent(agentKey, webHash, serverNonce, agentNonce)
	verify := make([]byte, 4+len(agentCert)+len(sig))
	binary.BigEndian.PutUint16(verify[0:2], cmdAuthVerify)
	binary.BigEndian.PutUint16(verify[2:4], uint16(len(agentCert)))
	copy(verify[4:], agentCert)
	copy(verify[4+len(agentCert):], sig)
	if err := conn.Write(ctx, websocket.MessageBinary, verify); err != nil {
		t.Fatal(err)
	}
	if err := conn.Write(ctx, websocket.MessageBinary, buildAuthInfoPacket(meshRaw, hostname)); err != nil {
		t.Fatal(err)
	}
	// Read in the background and never cancel a Read with a per-call
	// timeout: cancelling a coder/websocket Read tears the connection down,
	// which would hide whether the server held it. confirmCh fires on the
	// server's AuthConfirm, doneCh closes when the socket does.
	confirmCh := make(chan struct{}, 1)
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		for {
			typ, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary && len(data) >= 2 && readU16(data, 0) == cmdAuthConfirm {
				select {
				case confirmCh <- struct{}{}:
				default:
				}
			}
		}
	}()
	confirmed := func(d time.Duration) bool {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-confirmCh:
			return true
		case <-doneCh:
			return false
		case <-timer.C:
			return false
		}
	}
	return conn, confirmed
}

// TestNewAgentWaitsForApproval: a new agent with the mesh id of a group is
// queued and its connection held open while it waits for approval; it is
// not confirmed and becomes no device. Once approved it comes in on the
// same socket, without reconnecting, and goes online only after it reports
// its core. A rejected, banned, disabled or deleted agent, one whose
// device was enrolled with another node id, and every new agent while no
// queue is attached are refused and their connection closed; a disabled
// agent's device stays disabled (RV156, A95, RV229).
func TestNewAgentWaitsForApproval(t *testing.T) {
	gw, srv := newTestGateway(t)
	queue := &recordedQueue{}
	gw.SetEnrollmentQueue(queue)
	groupID, err := NewMeshIDHex()
	if err != nil {
		t.Fatal(err)
	}
	if err := gw.SaveGroups([]MeshGroup{{ID: "default", Name: "Default", MeshID: groupID}}); err != nil {
		t.Fatal(err)
	}
	raw, _ := hex.DecodeString(groupID)
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/agent.ashx"
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	key, cert, nodeID := generateAgentKeyAndCert(t)
	peerID := meshPeerID(nodeID)
	conn, confirmed := agentHandshakeHold(t, ctx, url, key, cert, raw, "new-host")
	if confirmed(500 * time.Millisecond) {
		t.Fatal("a new agent was confirmed before approval")
	}
	if got := queue.taken(); len(got) != 1 || got[0] != (MeshEnrollment{DeviceID: peerID, NodeID: nodeID, Hostname: "new-host", IP: "127.0.0.1"}) {
		t.Fatalf("queued %+v, want the agent's request", got)
	}
	if rows := meshAgents(t, gw); len(rows) != 0 || gw.IsConnected(peerID) {
		t.Fatalf("a waiting agent became a device: %+v connected %v", rows, gw.IsConnected(peerID))
	}

	// Approving it lets the held connection in on the same socket.
	approveAgent(t, gw, nodeID)
	if !confirmed(10 * time.Second) {
		t.Fatal("the approved agent was not let in on its held connection")
	}
	for deadline := time.Now().Add(15 * time.Second); !gw.IsConnected(peerID); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the approved agent is not connected")
		}
	}
	// Connected but not online until its core runs.
	if p, _ := gw.db.GetPeer(peerID); p == nil || p.Status == "ONLINE" {
		t.Errorf("the connected agent is %+v, want it not yet online", p)
	}
	// It reports its core: now it goes online.
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"action":"coreinfo","value":"ok"}`)); err != nil {
		t.Fatal(err)
	}
	waitOnline := func() *db.Peer {
		for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			p, _ := gw.db.GetPeer(peerID)
			if p != nil && p.Status == "ONLINE" {
				return p
			}
			if time.Now().After(deadline) {
				return p
			}
		}
	}
	if p := waitOnline(); p == nil || p.Status != "ONLINE" || p.Hostname != "new-host" {
		t.Errorf("the approved agent's device is %+v, want it online as new-host", p)
	}

	refused := func(what string, prepare func(nodeID string)) {
		t.Helper()
		key, cert, nodeID := generateAgentKeyAndCert(t)
		prepare(nodeID)
		before := len(queue.taken())
		c, confirmed := agentHandshakeHold(t, ctx, url, key, cert, raw, "other-host")
		if confirmed(3 * time.Second) {
			t.Errorf("%s: the agent was confirmed", what)
		}
		c.CloseNow()
		if gw.IsConnected(meshPeerID(nodeID)) {
			t.Errorf("%s: the agent is connected", what)
		}
		if after := len(queue.taken()); after != before {
			t.Errorf("%s: the agent was queued", what)
		}
	}
	refused("a rejected agent", func(nodeID string) {
		if err := gw.db.SetConfig("rejected_device_"+meshPeerID(nodeID), `{"rejected":true}`); err != nil {
			t.Fatal(err)
		}
	})
	refused("a banned agent", func(nodeID string) {
		approveAgent(t, gw, nodeID)
		if err := gw.db.BanPeer(meshPeerID(nodeID), "enrollment rejected"); err != nil {
			t.Fatal(err)
		}
	})
	var disabled string
	refused("a disabled agent", func(nodeID string) {
		disabled = meshPeerID(nodeID)
		if err := gw.db.UpsertPeer(&db.Peer{ID: disabled, UUID: nodeID, DeviceType: "mesh_agent", OS: "mesh", Status: "OFFLINE", Disabled: true}); err != nil {
			t.Fatal(err)
		}
	})
	if p, _ := gw.db.GetPeer(disabled); p == nil || !p.Disabled {
		t.Errorf("the disabled agent's device after its reconnect is %+v, want it disabled", p)
	}
	refused("a deleted agent", func(nodeID string) {
		approveAgent(t, gw, nodeID)
		if err := gw.db.DeletePeer(meshPeerID(nodeID)); err != nil {
			t.Fatal(err)
		}
	})
	refused("an agent whose device has another node id", func(nodeID string) {
		if err := gw.db.UpsertPeer(&db.Peer{ID: meshPeerID(nodeID), UUID: "another-node", DeviceType: "mesh_agent", Status: "OFFLINE"}); err != nil {
			t.Fatal(err)
		}
	})
	gw.SetEnrollmentQueue(nil)
	refused("a new agent without a queue", func(string) {})
}

// TestActionsWaitForCore: a connected agent that has not reported its core
// is not online and takes no command or tunnel; once it reports its core it
// goes online and both go through.
func TestActionsWaitForCore(t *testing.T) {
	gw, _ := newTestGateway(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// A websocket that drains, so the agent's conn can be written to.
	drain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		for {
			if _, _, err := c.Read(r.Context()); err != nil {
				return
			}
		}
	}))
	defer drain.Close()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(drain.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()

	peerID := "AGENTCORE"
	if err := gw.db.UpsertPeer(&db.Peer{ID: peerID, DeviceType: "mesh_agent", OS: "mesh", Status: "CONNECTING"}); err != nil {
		t.Fatal(err)
	}
	ac := &AgentConn{gw: gw, conn: conn, peerID: peerID, meshNodeID: "node-core", clientIP: "127.0.0.1"}
	ac.authenticated.Store(true)
	gw.agents.Store(peerID, ac)

	if err := gw.SendRunCommand(peerID, "operator", "whoami", true); !errors.Is(err, errAgentNotReady) {
		t.Errorf("run command before core: %v, want %v", err, errAgentNotReady)
	}
	if err := gw.SendTunnel(peerID, "tunnel", 0, false, nil); !errors.Is(err, errAgentNotReady) {
		t.Errorf("tunnel before core: %v, want %v", err, errAgentNotReady)
	}
	if p, _ := gw.db.GetPeer(peerID); p == nil || p.Status == "ONLINE" {
		t.Errorf("device before core is %+v, want not online", p)
	}

	// The core reports: the device goes online and the gate opens.
	ac.handleCoreInfo(map[string]interface{}{"action": "coreinfo"})
	if !ac.coreReady.Load() {
		t.Fatal("coreReady not set after coreinfo")
	}
	if p, _ := gw.db.GetPeer(peerID); p == nil || p.Status != "ONLINE" {
		t.Errorf("device after core is %+v, want ONLINE", p)
	}
	if err := gw.SendRunCommand(peerID, "operator", "whoami", true); err != nil {
		t.Errorf("run command after core: %v, want it to go through", err)
	}
	if err := gw.SendTunnel(peerID, "tunnel", 0, false, nil); err != nil {
		t.Errorf("tunnel after core: %v, want it to go through", err)
	}
}
