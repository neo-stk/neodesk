package meshcentral

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
)

// coreRetryFirst and coreRetryMost are the pauses before an agent that
// refused the core gets it again: twice as long after every try.
const (
	coreRetryFirst = 30 * time.Second
	coreRetryMost  = time.Hour
)

// Holding a new agent's connection open while it waits for approval keeps
// it from reconnecting fast and using up its address's connection limit.
const (
	// pendingHold is how long a waiting agent's connection stays open
	// before it is closed to reconnect later.
	pendingHold = 45 * time.Second
	// pendingPoll is how often a held connection checks whether its agent
	// was approved.
	pendingPoll = 2 * time.Second
	// maxPendingAgents caps the connections held for approval at once, so a
	// flood of unknown agents can't tie up memory; past it a waiting agent
	// is closed at once and the per-address limit guards the reconnects.
	maxPendingAgents = 512
)

// errAgentNotReady is returned when a tunnel or command is asked of an
// agent whose core is not running yet.
var errAgentNotReady = errors.New("the computer is not ready yet")

// AgentConn represents an authenticated MeshAgent control WebSocket.
type AgentConn struct {
	gw          *Gateway
	conn        *websocket.Conn
	peerID      string
	meshNodeID  string
	meshGroupID string
	// meshRaw is the mesh id the agent sent, 48 bytes
	meshRaw  []byte
	clientIP string
	hostname string

	serverNonce []byte
	agentNonce  []byte
	webHash     []byte
	receivedCmd uint8
	// authenticated is set once the agent is admitted and registered. It
	// is read from the HTTP goroutines that send tunnels and commands, so
	// it is atomic.
	authenticated atomic.Bool
	// coreReady is set once the agent reported its core running. Until
	// then no tunnel or command goes out and the device is not online. It
	// is read from the HTTP goroutines, so it is atomic.
	coreReady atomic.Bool
	// canAsk is set while the agent runs a core that asks the person at the
	// computer and opens nothing without a yes (ask.go).
	canAsk atomic.Bool
	// holding is set while the connection is held open for approval, so the
	// hold starts only once.
	holding bool
	// coreSends counts how often the core went out on this connection.
	// coreTimer sends it again to an agent that refused it, coreWaits says
	// that it is set.
	coreSends int
	coreTimer *time.Timer
	// closed is set once the connection is being torn down (close or a
	// replacing connection), so no core is scheduled or sent afterwards.
	closed bool

	mu sync.Mutex
}

func (g *Gateway) handleAgentWS(w http.ResponseWriter, r *http.Request) {
	if !g.allowIP(w, r) {
		return
	}
	conn, err := websocket.Accept(w, r, g.webSocketAcceptOptions())
	if err != nil {
		log.Printf("[mesh] agent WS upgrade failed: %v", err)
		return
	}
	conn.SetReadLimit(16 * 1024 * 1024)

	g.activeAgents.Add(1)
	ac := &AgentConn{
		gw:       g,
		conn:     conn,
		clientIP: clientIP(r, g.cfg),
	}
	defer func() {
		g.activeAgents.Add(-1)
		ac.close()
	}()

	ctx := r.Context()
	if g.ctx != nil {
		ctx = g.ctx
	}

	for {
		typ, data, err := conn.Read(ctx)
		if err != nil {
			return
		}
		if typ != websocket.MessageBinary && typ != websocket.MessageText {
			continue
		}
		if len(data) == 0 {
			continue
		}
		if data[0] == '{' {
			ac.handleJSON(ctx, data)
			continue
		}
		if err := ac.handleBinary(ctx, data); err != nil {
			log.Printf("[mesh] agent binary error from %s: %v", ac.clientIP, err)
			return
		}
	}
}

func (ac *AgentConn) handleJSON(ctx context.Context, data []byte) {
	if !ac.authenticated.Load() {
		return
	}
	var msg map[string]interface{}
	if err := json.Unmarshal(data, &msg); err != nil {
		return
	}
	action, _ := msg["action"].(string)
	switch action {
	case "ping":
		ac.sendText(ctx, `{"action":"pong"}`)
	case "pong":
		// ok
	case "coreinfo":
		ac.handleCoreInfo(msg)
	case "netinfo":
		// The addresses have their own entry: the next message must not
		// replace them, they wake the device when it is off
		if macs := wakeMACs(data); len(macs) > 0 {
			ac.store("mesh_netinfo_", map[string]any{"macs": macs})
			return
		}
		ac.store("mesh_last_msg_", msg)
	default:
		// telemetry / state — update peer metadata
		ac.store("mesh_last_msg_", msg)
	}
}

func (ac *AgentConn) handleCoreInfo(msg map[string]interface{}) {
	ac.store("mesh_coreinfo_", msg)
	// Only our own core that says so asks as it should (neocore.js, asks): an
	// older one of ours opens the session when it can't show the question. It
	// reports again once the agent runs the server's core.
	asks, _ := msg["asks"].(float64)
	ac.canAsk.Store(msg["value"] == "NeoCore" && asks >= 1)
	// The core runs: now the device is online and tunnels and commands go
	// out. Mark it ready once.
	if ac.coreReady.CompareAndSwap(false, true) {
		ac.gw.markAgentReady(ac)
	}
}

// maxStoredMessage is the largest agent message kept in server_config.
const maxStoredMessage = 64 << 10

// maxHostname is how many bytes of the host name an agent sends are kept.
const maxHostname = 128

// store keeps the agent's last message of a kind in server_config, when
// it is not over maxStoredMessage.
func (ac *AgentConn) store(prefix string, msg map[string]interface{}) {
	if ac.peerID == "" {
		return
	}
	b, err := json.Marshal(msg)
	if err != nil || len(b) > maxStoredMessage {
		return
	}
	ac.gw.db.SetConfig(prefix+ac.peerID, string(b))
}

// boundHostname is the host name an agent sent as UTF-8 text of at most
// maxHostname bytes.
func boundHostname(raw []byte) string {
	s := strings.TrimSpace(strings.ToValidUTF8(string(raw), ""))
	if len(s) <= maxHostname {
		return s
	}
	cut := maxHostname
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func (ac *AgentConn) handleBinary(ctx context.Context, data []byte) error {
	if len(data) < 2 {
		return nil
	}
	cmd := readU16(data, 0)

	if !ac.authenticated.Load() {
		return ac.handleAuthBinary(ctx, cmd, data)
	}

	switch cmd {
	case cmdCoreModuleHash:
		// Agent reports hash — respond with core or CoreOk
		if len(data) >= 4+sha384Size {
			agentHash := data[4 : 4+sha384Size]
			if bytesEqual(agentHash, ac.gw.assets.CoreModuleHash) {
				return ac.sendBinary(ctx, BuildCoreOkPacket())
			}
		}
		return ac.sendCore(ctx)
	default:
		if cmd >= 10 {
			// post-auth binary — forward to logging only
			return nil
		}
	}
	return nil
}

// sendCore sends the core to an agent that reported another one or none. An
// agent that refuses it reports so at once, so the next tries wait
// coreRetry.
func (ac *AgentConn) sendCore(ctx context.Context) error {
	pkt := BuildCoreModulePacket(ac.gw.assets.CoreModule)
	if ac.coreSends == 0 {
		ac.coreSends++
		return ac.sendBinary(ctx, pkt)
	}
	ac.mu.Lock()
	if ac.closed || ac.coreTimer != nil {
		ac.mu.Unlock()
		return nil
	}
	if ac.coreSends == 1 {
		log.Printf("[mesh] agent %s doesn't take the core, so its terminal, files, desktop and commands don't work; it gets the core again after a pause", ac.peerID)
	}
	ac.coreTimer = time.AfterFunc(coreRetry(ac.coreSends), func() {
		ac.mu.Lock()
		closed := ac.closed
		ac.coreTimer = nil
		ac.mu.Unlock()
		if !closed {
			_ = ac.sendBinary(ctx, pkt)
		}
	})
	ac.coreSends++
	ac.mu.Unlock()
	return nil
}

// coreRetry is the pause after the core was sent n times.
func coreRetry(n int) time.Duration {
	pause := coreRetryFirst
	for ; n > 1 && pause < coreRetryMost; n-- {
		pause *= 2
	}
	if pause > coreRetryMost {
		return coreRetryMost
	}
	return pause
}

func (ac *AgentConn) handleAuthBinary(ctx context.Context, cmd uint16, data []byte) error {
	switch cmd {
	case cmdAuthRequest:
		if len(data) != 98 || ac.receivedCmd&1 != 0 {
			return nil
		}
		ac.receivedCmd |= 1
		ac.webHash = append([]byte(nil), data[2:50]...)
		ac.agentNonce = append([]byte(nil), data[50:98]...)

		webHash := ac.webHash
		// validate agent saw our web cert when we have one
		if !ac.gw.knowsWebCert(webHash) {
			log.Printf("[mesh] agent web cert hash mismatch from %s", ac.clientIP)
			return fmt.Errorf("bad web cert hash")
		}

		ac.serverNonce = make([]byte, sha384Size)
		if _, err := rand.Read(ac.serverNonce); err != nil {
			return err
		}

		// AuthRequest response: cmd1 + webHash + serverNonce
		resp := make([]byte, 98)
		binaryPutU16(resp, 0, cmdAuthRequest)
		copy(resp[2:50], webHash)
		copy(resp[50:98], ac.serverNonce)
		if err := ac.sendBinary(ctx, resp); err != nil {
			return err
		}

		// AuthVerify: cmd2 + certLen + cert + signature(serverHash+agentNonce+serverNonce)
		sig, err := ac.gw.creds.SignServerAuth(webHash, ac.agentNonce, ac.serverNonce)
		if err != nil {
			return err
		}
		cert := ac.gw.creds.CertDER
		pkt := make([]byte, 4+len(cert)+len(sig))
		binaryPutU16(pkt, 0, cmdAuthVerify)
		binaryPutU16(pkt, 2, uint16(len(cert)))
		copy(pkt[4:], cert)
		copy(pkt[4+len(cert):], sig)
		return ac.sendBinary(ctx, pkt)

	case cmdAuthVerify:
		if len(data) < 4 || ac.receivedCmd&2 != 0 {
			return nil
		}
		ac.receivedCmd |= 2
		certLen := int(readU16(data, 2))
		if len(data) < 4+certLen {
			return fmt.Errorf("short cert")
		}
		certDER := data[4 : 4+certLen]
		signature := data[4+certLen:]
		if ac.agentNonce == nil {
			return nil
		}
		nodeID, err := VerifyAgentSignature(certDER, signature, ac.webHash, ac.serverNonce, ac.agentNonce)
		if err != nil {
			return err
		}
		ac.meshNodeID = nodeID
		return ac.tryCompleteAuth(ctx)

	case cmdAuthInfo:
		if len(data) < 72 || ac.receivedCmd&4 != 0 {
			return nil
		}
		ac.receivedCmd |= 4
		// mesh id at offset 18, 48 bytes (base64 mesh id)
		meshRaw := append([]byte(nil), data[18:66]...)
		ac.meshRaw = meshRaw
		ac.meshGroupID = storedMeshID(meshRaw)
		capabilities := readU32(data, 66)
		if len(data) > 72 {
			hnLen := int(readU16(data, 70))
			if len(data) >= 72+hnLen {
				ac.hostname = boundHostname(data[72 : 72+hnLen])
			}
		}
		_ = capabilities
		return ac.tryCompleteAuth(ctx)

	case cmdAuthConfirm:
		ac.receivedCmd |= 8
		return ac.tryCompleteAuth(ctx)

	case cmdServerID:
		// optional — select cert identity
		return nil
	}
	return nil
}

func (ac *AgentConn) tryCompleteAuth(ctx context.Context) error {
	if ac.meshNodeID == "" || ac.meshGroupID == "" {
		return nil
	}
	if ac.authenticated.Load() || ac.holding {
		return nil
	}
	// Need auth verify + auth info
	if ac.receivedCmd&2 == 0 || ac.receivedCmd&4 == 0 {
		return nil
	}
	// The mesh id of the .msh file is what enrols an agent: it must be a
	// stored group's.
	known, err := ac.gw.knownMesh(ac.meshRaw)
	if err != nil {
		// The agent connects again by itself
		log.Printf("[mesh] agent from %s can't be checked now: %v", ac.clientIP, err)
		return err
	}
	if !known {
		log.Printf("[mesh] agent from %s refused: unknown mesh id", ac.clientIP)
		return fmt.Errorf("unknown mesh id")
	}
	state, err := ac.gw.checkAgentAdmission(ac)
	if err != nil {
		return err
	}
	if state == admitPending {
		// Hold the connection open instead of closing it, so the agent
		// doesn't reconnect fast and use up its address's limit. When it is
		// closed is returned: an error closes it now, nil keeps it open.
		return ac.gw.holdPending(ctx, ac)
	}
	return ac.finishConnect(ctx)
}

// finishConnect registers an admitted agent on its connection and asks it
// for its core. It runs either straight from the handshake or from the hold
// once the agent is approved.
func (ac *AgentConn) finishConnect(ctx context.Context) error {
	peerID, err := ac.gw.registerAgent(ac)
	if err != nil {
		return err
	}
	ac.peerID = peerID
	// Open the gate once peerID is set, but before asking for the core, so
	// the agent's answer is read as an authenticated message. The atomic
	// store publishes peerID to the read loop. In the direct path this all
	// runs in the read loop; in the hold path finishConnect runs in the
	// poll goroutine while the read loop drains, so the order matters.
	ac.authenticated.Store(true)

	// AuthConfirm cmd 4
	if err := ac.sendBinary(ctx, buildAuthConfirm()); err != nil {
		return err
	}
	// Request core hash
	if err := ac.sendBinary(ctx, BuildCoreModuleHashRequest()); err != nil {
		return err
	}
	ac.sendText(ctx, `{"action":"serverInfo"}`)
	return nil
}

// holdPending keeps a new agent's connection open while it waits for
// approval. It records the request once, then polls for approval: when the
// agent is approved it comes in on the same socket, so it never reconnects.
// It returns nil to keep the connection open, or an error to close it (too
// many agents are already held, or the request could not be recorded).
func (g *Gateway) holdPending(ctx context.Context, ac *AgentConn) error {
	if err := g.queuePending(ac); err != nil {
		return err
	}
	if g.pendingAgents.Add(1) > maxPendingAgents {
		g.pendingAgents.Add(-1)
		return fmt.Errorf("mesh agent %s waits for approval", meshPeerID(ac.meshNodeID))
	}
	ac.holding = true
	go g.pendingWait(ctx, ac)
	return nil
}

// pendingWait polls a held connection for its agent's approval and lets it
// in on the same socket once approved. It gives up when the hold runs out
// (the agent reconnects later, at a slow rate), when the agent is refused,
// when the connection closes, or when the server stops.
func (g *Gateway) pendingWait(ctx context.Context, ac *AgentConn) {
	defer g.pendingAgents.Add(-1)
	deadline := time.NewTimer(pendingHold)
	defer deadline.Stop()
	tick := time.NewTicker(pendingPoll)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			ac.disconnect("still waiting for approval")
			return
		case <-tick.C:
			ac.mu.Lock()
			closed := ac.closed
			ac.mu.Unlock()
			if closed {
				return
			}
			state, err := g.checkAgentAdmission(ac)
			if err != nil {
				ac.disconnect("enrollment refused")
				return
			}
			if state == admitAdmitted {
				if err := ac.finishConnect(ctx); err != nil {
					ac.disconnect("connect after approval failed")
				}
				return
			}
		}
	}
}

func buildAuthConfirm() []byte {
	p := make([]byte, 2)
	binaryPutU16(p, 0, cmdAuthConfirm)
	return p
}

func (ac *AgentConn) sendBinary(ctx context.Context, data []byte) error {
	return ac.conn.Write(ctx, websocket.MessageBinary, data)
}

func (ac *AgentConn) sendText(ctx context.Context, s string) error {
	return ac.conn.Write(ctx, websocket.MessageText, []byte(s))
}

func (ac *AgentConn) disconnect(reason string) {
	ac.mu.Lock()
	pid := ac.peerID
	ac.peerID = ""
	ac.closed = true
	timer := ac.coreTimer
	ac.coreTimer = nil
	ac.mu.Unlock()
	if timer != nil {
		timer.Stop()
	}
	if pid != "" {
		ac.gw.agents.CompareAndDelete(pid, ac)
		// An agent that has reconnected to another instance stays online
		if p := ac.gw.presence; p == nil || p.Release("mesh", pid) {
			ac.gw.db.UpdatePeerStatus(pid, "OFFLINE", ac.clientIP, "mesh")
		}
		if ac.gw.eventBus != nil {
			ac.gw.eventBus.Publish(events.Event{
				Type: events.EventType("mesh_agent_disconnect"),
				Data: map[string]string{"peer_id": pid, "reason": reason},
			})
		}
	}
	if ac.conn != nil {
		ac.conn.Close(websocket.StatusGoingAway, reason)
	}
}

func (ac *AgentConn) close() {
	ac.disconnect("closed")
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func isZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

func base64MeshID(raw []byte) string {
	s := encodeBase64(raw)
	return strings.ReplaceAll(strings.ReplaceAll(s, "+", "@"), "/", "$")
}

// readyAgent is the connection of an agent that takes tunnels.
func (g *Gateway) readyAgent(peerID string) (*AgentConn, error) {
	v, ok := g.agents.Load(peerID)
	if !ok {
		return nil, fmt.Errorf("mesh agent not connected")
	}
	ac, _ := v.(*AgentConn)
	if ac == nil || !ac.coreReady.Load() {
		return nil, errAgentNotReady
	}
	return ac, nil
}

// SendTunnel instructs agent to open meshrelay tunnel.
func (g *Gateway) SendTunnel(peerID, tunnelURL string, rights uint32, viewOnly bool, opts *TunnelOpts) error {
	ac, err := g.readyAgent(peerID)
	if err != nil {
		return err
	}
	if rights == 0 {
		rights = 0xFFFFFFFF
	}
	msg := map[string]interface{}{
		"action":   "msg",
		"type":     "tunnel",
		"value":    tunnelURL,
		"rights":   rights,
		"consent":  0,
		"username": "NeoDesk",
		"realname": "NeoDesk Operator",
	}
	if digest := g.webCertDigest(); digest != "" {
		msg["servertlshash"] = digest
	}
	if viewOnly {
		msg["desktopviewonly"] = true
	}
	if opts != nil {
		if opts.ask.who != "" {
			msg["username"], msg["realname"] = opts.ask.who, opts.ask.who
		}
		if opts.ask.bits != 0 {
			msg["consent"] = opts.ask.bits
			msg["soptions"] = map[string]any{"consentTitle": "NeoDesk", "consentTimeout": askSeconds, "consentMsg": opts.ask.text}
		}
		if opts.TCPPort > 0 {
			msg["tcpaddr"] = opts.TCPAddr
			msg["tcpport"] = opts.TCPPort
		}
		if opts.UDPPort > 0 {
			msg["udpaddr"] = opts.UDPAddr
			msg["udpport"] = opts.UDPPort
		}
	}
	b, _ := json.Marshal(msg)
	return ac.conn.Write(g.ctx, websocket.MessageText, b)
}

// SendRunCommand sends runcommands JSON to agent.
func (g *Gateway) SendRunCommand(peerID, userID, cmd string, shell bool) error {
	v, ok := g.agents.Load(peerID)
	if !ok {
		return fmt.Errorf("mesh agent not connected")
	}
	ac, _ := v.(*AgentConn)
	if ac == nil || !ac.coreReady.Load() {
		return errAgentNotReady
	}
	msg := map[string]interface{}{
		"action":    "runcommands",
		"cmds":      cmd,
		"runAsUser": 0,
	}
	if shell {
		msg["type"] = 1
	}
	b, _ := json.Marshal(msg)
	if err := ac.conn.Write(g.ctx, websocket.MessageText, b); err != nil {
		return err
	}
	if g.auditLog != nil && userID != "" {
		g.auditLog.Log(audit.ActionPeerUpdated, userID, peerID, map[string]string{
			"event": "mesh_runcommand",
		})
	}
	return nil
}
