// Package relay implements the NeoDesk relay server (hbbr equivalent).
// It pairs two clients by UUID and creates a bidirectional byte stream between them.
// The relay does NOT parse message.proto content — it's an opaque byte pipe.
package relay

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/neodeskapp/neodesk/neodesk-server/codec"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/metrics"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"github.com/neodeskapp/neodesk/neodesk-server/ratelimit"
	"github.com/neodeskapp/neodesk/neodesk-server/serverkey"
)

// Server is the relay server instance.
type Server struct {
	// refusals hears of the legs the relay refuses (SetRefusalReporter)
	refusals       atomic.Pointer[func(addr, reason string)]
	cfg            *config.Config
	metrics        *metrics.RelayMetrics // nil: METRICS_RELAY off
	bwLimiter      *ratelimit.BandwidthLimiter
	connLimiter    *ratelimit.ConnLimiter // connections per IP that haven't shown an approved session
	claimedLimiter *ratelimit.ConnLimiter // connections per IP that have
	sessionLimiter *ratelimit.ConnLimiter // active paired sessions per IP (post-pair)
	authorizations TicketClaims
	authWait       *relayAuthWaitLimiter
	tcpLn          net.Listener
	wsHTTP         *http.Server // WebSocket relay listener
	ctx            context.Context
	cancel         context.CancelFunc
	wg             sync.WaitGroup

	// Pending connections waiting for a pair (key: UUID string)
	pending sync.Map // map[string]*pendingConn

	// Stats
	ActiveSessions atomic.Int64
	// ForwardedLegs counts legs this pod hands to the pod where their
	// session meets (cluster mode); Drain waits for them too.
	ForwardedLegs atomic.Int64
	TotalRelayed  atomic.Int64

	// reporter hears of paired and parted sessions (billing, live
	// sessions); nil for none
	reporter SessionReporter

	// meet pairs legs across the pods of a cluster (meet.go); nil alone
	meet *meetLink

	// keyCheck compares the licence_key of each RequestRelay with the
	// server's key, as hbbr does (SetServerKeyCheck); nil checks nothing
	keyCheck *serverkey.Check
}

const (
	maxRelayAuthWaitGlobal = 256
	maxRelayAuthWaitPerIP  = 8
)

// relayAuthWaitLimiter bounds connections held briefly while signal finishes
// authorizing a UUID. The normal relay connection limiter may be disabled, so
// this independent cap is required to prevent random UUID floods from
// consuming unbounded sockets and goroutines.
type relayAuthWaitLimiter struct {
	mu        sync.Mutex
	maxGlobal int
	maxPerIP  int
	total     int
	byIP      map[string]int
}

func newRelayAuthWaitLimiter(maxGlobal, maxPerIP int) *relayAuthWaitLimiter {
	return &relayAuthWaitLimiter{
		maxGlobal: maxGlobal,
		maxPerIP:  maxPerIP,
		byIP:      make(map[string]int),
	}
}

func (l *relayAuthWaitLimiter) acquire(ip string) bool {
	if l == nil {
		return false
	}
	if ip == "" {
		ip = "unknown"
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.maxGlobal > 0 && l.total >= l.maxGlobal {
		return false
	}
	if l.maxPerIP > 0 && l.byIP[ip] >= l.maxPerIP {
		return false
	}
	l.total++
	l.byIP[ip]++
	return true
}

func (l *relayAuthWaitLimiter) release(ip string) {
	if l == nil {
		return
	}
	if ip == "" {
		ip = "unknown"
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	count := l.byIP[ip]
	if count == 0 {
		return
	}
	l.total--
	if count > 1 {
		l.byIP[ip] = count - 1
	} else {
		delete(l.byIP, ip)
	}
}

func (l *relayAuthWaitLimiter) snapshot() (total int, ips int) {
	if l == nil {
		return 0, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.total, len(l.byIP)
}

// Indirection for testing.
var (
	timeNow   = func() time.Time { return time.Now() }
	timeAfter = func(d time.Duration) <-chan time.Time { return time.After(d) }
)

// relayTransport identifies how a peer reached the relay (framing differs).
// TCP uses RustDesk BytesCodec; WebSocket uses one raw protobuf per binary frame.
// Mixed pairs are bridged with message-aware translation; naive io.Copy
// between them corrupts the E2E handshake.
type relayTransport string

const (
	relayTransportTCP relayTransport = "tcp"
	relayTransportWS  relayTransport = "ws"
)

// pendingConn holds a connection waiting for its pair.
// Exactly one of conn (TCP) or ws (WebSocket) is set.
type pendingConn struct {
	conn      net.Conn
	ws        *websocket.Conn // WebSocket peers — keep raw conn for message-preserving copy
	remote    string          // RemoteAddr string (WS upgrade remote)
	transport relayTransport
	created   time.Time
	done      chan struct{} // closed when paired or timed out (markDone)
	doneOnce  sync.Once
	// keyless: its RequestRelay carried no or another server key, which
	// was accepted (the check is off); namesTarget: it named the device
	// it connects to, which only the initiator's side does
	keyless     bool
	namesTarget bool
}

// markDone closes done once, whoever gets there first.
func (pc *pendingConn) markDone() { pc.doneOnce.Do(func() { close(pc.done) }) }

func (pc *pendingConn) close() {
	if pc.ws != nil {
		_ = pc.ws.Close(websocket.StatusNormalClosure, "")
		return
	}
	if pc.conn != nil {
		pc.conn.Close()
	}
}

func (pc *pendingConn) remoteAddr() string {
	if pc.remote != "" {
		return pc.remote
	}
	if pc.conn != nil {
		return pc.conn.RemoteAddr().String()
	}
	return "unknown"
}

// New creates a new relay server instance.
func New(cfg *config.Config) *Server {
	return &Server{
		cfg:            cfg,
		authorizations: defaultAuthorizationRegistry,
		authWait:       newRelayAuthWaitLimiter(maxRelayAuthWaitGlobal, maxRelayAuthWaitPerIP),
	}
}

// SetBandwidthLimiter sets the bandwidth limiter for relay sessions.
func (s *Server) SetBandwidthLimiter(bl *ratelimit.BandwidthLimiter) {
	s.bwLimiter = bl
}

// SessionsPerLimit is how many sessions an address may have for each
// connection of its limit (SetAddressLimit): an office or a site shares
// one address, and each connection through a tunnel is a session.
const SessionsPerLimit = 25

// SetAddressLimit limits what one address may hold open: n connections
// that haven't shown a session the signal server approved, and
// SessionsPerLimit times n that have, and as many running sessions. 0 or
// less means no limit.
func (s *Server) SetAddressLimit(n int) {
	s.connLimiter, s.claimedLimiter, s.sessionLimiter = nil, nil, nil
	if n <= 0 {
		return
	}
	s.connLimiter = ratelimit.NewConnLimiterFromInt(n)
	sessions := math.MaxInt32
	if n < sessions/SessionsPerLimit {
		sessions = n * SessionsPerLimit
	}
	s.claimedLimiter = ratelimit.NewConnLimiterFromInt(sessions)
	s.sessionLimiter = ratelimit.NewConnLimiterFromInt(sessions)
}

// AddressAtLimit reports whether ip already holds as many relay sessions as
// its per-address limit allows (SetAddressLimit), so the next one would be
// turned away. It asks only claimedLimiter and sessionLimiter, which stay
// full until a session closes; connLimiter counts connections that have not
// shown their approved session yet, and those free their place within
// moments (approveSlot moves them to claimedLimiter), so an address can sit
// at that limit for an instant while the relay would still take the next
// connection. It looks only at ip's own count and changes nothing; the
// limit the relay applies when a connection actually arrives still decides.
// The signal server calls it to tell an initiator why its tunnel's next
// connection was refused, before the connection reaches the relay.
func (s *Server) AddressAtLimit(ip string) bool {
	return limiterAtLimit(s.claimedLimiter, ip) ||
		limiterAtLimit(s.sessionLimiter, ip)
}

func limiterAtLimit(l *ratelimit.ConnLimiter, ip string) bool {
	return l != nil && l.AtLimit(ip)
}

// addressSlot is the place one connection takes in the limits of its
// address. The zero value takes none.
type addressSlot struct {
	limiter *ratelimit.ConnLimiter
	ip      string
}

func (a *addressSlot) release() {
	if a.limiter != nil {
		a.limiter.Release(a.ip)
		a.limiter = nil
	}
}

// takeSlot counts a new connection from ip. It reports false when the
// address has too many without an approved session.
func (s *Server) takeSlot(ip string) (*addressSlot, bool) {
	if s.connLimiter == nil {
		return &addressSlot{}, true
	}
	if !s.connLimiter.Acquire(ip) {
		log.Printf("[relay] Connection rejected from %s (per-IP limit exceeded, RELAY_MAX_CONNS_PER_IP)", ip)
		s.reportRefusal(ip, "connection_limit")
		return nil, false
	}
	return &addressSlot{limiter: s.connLimiter, ip: ip}, true
}

// approveSlot moves a connection that showed an approved session to the
// higher limit. It reports false when the address has that many already.
func (s *Server) approveSlot(slot *addressSlot) bool {
	if slot.limiter == nil {
		return true
	}
	if !s.claimedLimiter.Acquire(slot.ip) {
		log.Printf("[relay] Connection rejected from %s (per-IP session limit exceeded, RELAY_MAX_CONNS_PER_IP)", slot.ip)
		s.reportRefusal(slot.ip, "connection_limit")
		return false
	}
	slot.release()
	slot.limiter = s.claimedLimiter
	return true
}

// dropClaimed gives back the claim of a connection the relay refuses after
// all, and closes the other side if it waits already.
func (s *Server) dropClaimed(uuid string) {
	s.authorizations.End(uuid)
	if !s.DropPending(uuid) {
		s.authorizations.Release(uuid)
	}
}

// SetServerKeyCheck sets the check of the licence_key in RequestRelay.
// While it is on, a connection with no or another key is closed before
// it claims anything, as hbbr closes it. The relay nodes' legs between
// sites (ServeClaimed) are not checked: the nodes prove themselves with
// their own keys.
func (s *Server) SetServerKeyCheck(c *serverkey.Check) {
	s.keyCheck = c
}

// relayKeyRefused reports whether a RequestRelay is refused for its key.
func (s *Server) relayKeyRefused(rr *pb.RequestRelay, remote string) bool {
	if !s.keyCheck.Refuse(rr.GetLicenceKey()) {
		return false
	}
	log.Printf("[relay] RequestRelay from %s refused: it does not carry the server's key (the Key in the client's network settings)", remote)
	s.reportRefusal(remote, "no_server_key")
	return true
}

// SetRefusalReporter names who hears of the legs the relay refuses, with
// the leg's address and a reason: no_server_key, connection_limit or
// unknown_session. Nil for nobody. It is called on the connection's own
// goroutine and must not block.
func (s *Server) SetRefusalReporter(fn func(addr, reason string)) {
	if fn == nil {
		s.refusals.Store(nil)
		return
	}
	s.refusals.Store(&fn)
}

// reportRefusal tells the refusal reporter about a refused leg from
// remote ("host:port" or a host).
func (s *Server) reportRefusal(remote, reason string) {
	fn := s.refusals.Load()
	if fn == nil {
		return
	}
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	(*fn)(host, reason)
}

// noteKeyless counts the devices behind the two sides of the session
// uuid that came without the server's key, once the session is live.
// When both did, both devices count. When one did, the side that named
// the device it connects to is the initiator (the RustDesk client's
// create_relay sends the id, the device's side does not); a side that
// named none is taken for the device.
func (s *Server) noteKeyless(uuid string, a, b *pendingConn) {
	if s.keyCheck == nil || (!a.keyless && !b.keyless) {
		return
	}
	pair, ok := s.authorizations.Live(uuid)
	if !ok {
		return
	}
	if a.keyless && b.keyless {
		s.keyCheck.Note(pair.Initiator)
		s.keyCheck.Note(pair.Target)
		return
	}
	side := a
	if b.keyless {
		side = b
	}
	if side.namesTarget {
		s.keyCheck.Note(pair.Initiator)
	} else {
		s.keyCheck.Note(pair.Target)
	}
}

// SetTicketClaims sets the ticket store the relay claims from instead of
// the in-process one (DefaultTickets). Signal must issue its tickets on
// the same store.
func (s *Server) SetTicketClaims(claims TicketClaims) {
	if claims != nil {
		s.authorizations = claims
	}
}

// claimRelayUUID claims an authorized UUID immediately or waits briefly for
// signal to authorize it. The final Claim remains mandatory after the wait.
func (s *Server) claimRelayUUID(uuid, remoteAddr string) bool {
	if s == nil || s.authorizations == nil || uuid == "" {
		return false
	}
	if s.authorizations.Claim(uuid) {
		return true
	}

	if s.authWait == nil {
		log.Printf("[relay] Unauthorized relay UUID from %s (no auth wait capacity)", remoteAddr)
		return false
	}
	ip, _, err := net.SplitHostPort(remoteAddr)
	if err != nil || ip == "" {
		ip = remoteAddr
	}
	if !s.authWait.acquire(ip) {
		log.Printf("[relay] Relay auth wait rejected from %s (capacity exceeded)", remoteAddr)
		return false
	}
	defer s.authWait.release(ip)

	baseCtx := s.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	waitCtx, cancel := context.WithTimeout(baseCtx, config.RelayAuthWait)
	defer cancel()

	log.Printf("[relay] Waiting for signal authorization of UUID %s from %s", relayUUIDLogID(uuid), remoteAddr)
	if !s.authorizations.WaitForAuthorization(waitCtx, uuid) {
		log.Printf("[relay] Unauthorized relay UUID from %s (authorization wait expired)", remoteAddr)
		return false
	}
	if !s.authorizations.Claim(uuid) {
		log.Printf("[relay] Unauthorized relay UUID from %s (claim rejected after authorization)", remoteAddr)
		return false
	}
	return true
}

func relayUUIDLogID(uuid string) string {
	if len(uuid) <= 8 {
		return uuid
	}
	return uuid[:8]
}

// Live returns the relay session of uuid while it runs (AuthorizationRegistry.Live).
func (s *Server) Live(uuid string) (LivePair, bool) {
	if s == nil || s.authorizations == nil {
		return LivePair{}, false
	}
	return s.authorizations.Live(uuid)
}

// SetSessionReporter sets who hears of paired and parted sessions (billing
// and live sessions in the server, the control channel in other builds).
func (s *Server) SetSessionReporter(r SessionReporter) {
	s.reporter = r
}

// SetMetrics sets the recorder of relayed bytes and session lengths
// (nil: none). Call it before Start.
func (s *Server) SetMetrics(m *metrics.RelayMetrics) {
	s.metrics = m
}

// meters are the byte meters of a paired session's two directions, with
// the pacers next1 and next2 (nil: none).
func (s *Server) meters(next1, next2 io.Writer) (*byteMeter, *byteMeter) {
	now := time.Now()
	return &byteMeter{next: next1, rec: s.metrics, start: now}, &byteMeter{next: next2, rec: s.metrics, start: now}
}

func (s *Server) reportStarted(uuid string) {
	if s.reporter != nil {
		s.reporter.RelayStarted(uuid)
	}
}

func (s *Server) reportEnded(uuid string, first, second *byteMeter) {
	if !first.start.IsZero() {
		s.metrics.SessionEnded(time.Since(first.start))
	}
	if s.reporter != nil {
		s.reporter.RelayEnded(uuid, SessionStats{BytesFromFirst: first.n.Load(), BytesFromSecond: second.n.Load()})
	}
}

// Start launches the relay TCP listener.
func (s *Server) Start(ctx context.Context) error {
	s.ctx, s.cancel = context.WithCancel(ctx)

	var err error
	s.tcpLn, err = net.Listen("tcp", config.ListenAddr(s.cfg.RelayPort))
	if err != nil {
		return fmt.Errorf("relay: listen TCP :%d: %w", s.cfg.RelayPort, err)
	}

	// Phase 3: Wrap relay TCP listener with dual-mode TLS if enabled.
	// Dual-mode auto-detects TLS ClientHello (0x16) vs plain protobuf,
	// allowing both legacy and TLS clients on the same port.
	var tlsCfg *tls.Config
	if s.cfg.RelayTLSEnabled() {
		tlsCfg, err = config.LoadTLSConfig(s.cfg.TLSCertFile, s.cfg.TLSKeyFile)
		if err != nil {
			return fmt.Errorf("relay: %w", err)
		}
		s.tcpLn = config.NewDualModeListener(s.tcpLn, tlsCfg)
		log.Printf("[relay] TCP+TLS (dual-mode) listening on :%d", s.cfg.RelayPort)
	} else {
		log.Printf("[relay] TCP listening on :%d", s.cfg.RelayPort)
	}
	// The WebSocket listener uses the same TLS config (WSS)
	s.wsHTTP = s.newWSServer(tlsCfg)

	s.wg.Add(3)
	go s.serveTCP()
	go s.serveWS()
	go s.cleanupPending()

	return nil
}

// Stop gracefully shuts down the relay server.
func (s *Server) Stop() {
	log.Printf("[relay] Shutting down...")
	s.cancel()
	if s.tcpLn != nil {
		s.tcpLn.Close()
	}
	if s.wsHTTP != nil {
		s.wsHTTP.Shutdown(context.Background())
	}
	s.wg.Wait()
	log.Printf("[relay] Stopped (total relayed: %d sessions)", s.TotalRelayed.Load())
}

// serveTCP accepts incoming relay connections.
func (s *Server) serveTCP() {
	defer s.wg.Done()

	for {
		conn, err := s.tcpLn.Accept()
		if err != nil {
			select {
			case <-s.ctx.Done():
				return
			default:
				// Filter noisy but harmless accept errors (scanners, TLS probes, resets)
				if errors.Is(err, io.EOF) ||
					strings.Contains(err.Error(), "connection reset") ||
					strings.Contains(err.Error(), "use of closed") {
					continue
				}
				log.Printf("[relay] TCP accept error: %v", err)
				continue
			}
		}
		go s.handleConn(conn)
	}
}

// ServeConn handles a relay connection that arrived on a foreign listener
// (the API-port compatibility fallback). It runs the same gating and framing as
// a connection accepted on the relay port, so per-IP limits and authorization
// still apply. Callers should invoke it in a goroutine.
func (s *Server) ServeConn(conn net.Conn) {
	s.handleConn(conn)
}

// handleConn handles a single relay connection.
// Relay is a "dumb pipe" — no NaCl secure TCP on relay port.
// E2E encryption is between RustDesk clients at the application layer.
func (s *Server) handleConn(conn net.Conn) {
	// Per-IP connection limit
	ip, _, _ := net.SplitHostPort(conn.RemoteAddr().String())
	slot, ok := s.takeSlot(ip)
	if !ok {
		conn.Close()
		return
	}
	defer slot.release()

	// Read the relay request directly — no KeyExchange for relay
	msg, err := codec.ReadRawProto(conn, config.RelayPairTimeout)
	if err != nil {
		// Closed before the first byte: a port check (health check, nc -z,
		// load balancer), not a failed client
		if !errors.Is(err, codec.ErrClosedBeforeFrame) {
			log.Printf("[relay] ReadRawProto failed from %s: %v", conn.RemoteAddr(), err)
		}
		conn.Close()
		return
	}

	rr := msg.GetRequestRelay()
	if rr == nil {
		// Not a relay request — could be a health check
		if hc := msg.GetHc(); hc != nil {
			resp := &pb.RendezvousMessage{
				Union: &pb.RendezvousMessage_Hc{
					Hc: &pb.HealthCheck{Token: hc.Token},
				},
			}
			if err := codec.WriteRawProto(conn, resp); err != nil {
				log.Printf("[relay] Health check response failed to %s: %v", conn.RemoteAddr(), err)
			}
		}
		conn.Close()
		return
	}

	uuid := rr.Uuid
	if uuid == "" {
		log.Printf("[relay] Empty UUID in RequestRelay from %s (rejecting)", conn.RemoteAddr())
		conn.Close()
		return
	}
	if s.relayKeyRefused(rr, conn.RemoteAddr().String()) {
		conn.Close()
		return
	}
	if s.meet != nil {
		// In a cluster the legs meet on the pod the first one reached
		remote := conn.RemoteAddr().String()
		if !s.awaitTicket(uuid, remote) {
			log.Printf("[relay] Unauthorized relay UUID from %s (rejecting)", remote)
			s.reportRefusal(remote, "unknown_session")
			conn.Close()
			return
		}
		if pod := s.meetingPod(uuid); pod != "" {
			if !s.approveSlot(slot) || !s.forwardTCPLeg(conn, uuid, remote, pod) {
				conn.Close()
			}
			return
		}
	}
	if !s.claimRelayUUID(uuid, conn.RemoteAddr().String()) {
		log.Printf("[relay] Unauthorized relay UUID from %s (rejecting)", conn.RemoteAddr())
		s.reportRefusal(conn.RemoteAddr().String(), "unknown_session")
		conn.Close()
		return
	}

	if !s.approveSlot(slot) {
		s.dropClaimed(uuid)
		conn.Close()
		return
	}

	log.Printf("[relay] Connection from %s for UUID %s", conn.RemoteAddr(), relayUUIDLogID(uuid))
	s.pairIncomingConn(&pendingConn{
		conn:        conn,
		remote:      conn.RemoteAddr().String(),
		transport:   relayTransportTCP,
		created:     timeNow(),
		done:        make(chan struct{}),
		keyless:     !s.keyCheck.Matches(rr.GetLicenceKey()),
		namesTarget: rr.GetId() != "",
	}, uuid)
}

// pairIncomingConn pairs two relay connections sharing the same session UUID.
// LoadOrStore avoids a race where simultaneous connections both miss LoadAndDelete
// and overwrite each other in pending without ever pairing.
// Homogeneous transports use byte/message copy; mixed TCP↔WS uses BytesCodec
// translation so Web Remote (TCP proxy) can reach WebSocket Mode peers.
func (s *Server) pairIncomingConn(pc *pendingConn, uuid string) {
	if val, loaded := s.pending.LoadOrStore(uuid, pc); loaded {
		// The session is live from the second claim until its sides part
		defer s.authorizations.End(uuid)
		existing := val.(*pendingConn)
		s.pending.Delete(uuid)
		existing.markDone()
		s.noteKeyless(uuid, existing, pc)
		if existing.transport != pc.transport {
			tcpPC, wsPC := existing, pc
			if existing.transport == relayTransportWS {
				tcpPC, wsPC = pc, existing
			}
			if tcpPC.conn == nil || wsPC.ws == nil {
				log.Printf("[relay] Protocol mismatch for UUID %s: %s <-> %s (incomplete mixed pair)",
					relayUUIDLogID(uuid), existing.transport, pc.transport)
				existing.close()
				pc.close()
				return
			}
			s.startMixedRelay(tcpPC.conn, wsPC.ws, tcpPC.remoteAddr(), wsPC.remoteAddr(), uuid)
			return
		}
		if pc.transport == relayTransportWS {
			s.startWSRelay(existing.ws, pc.ws, existing.remoteAddr(), pc.remoteAddr(), uuid)
			return
		}
		s.startRelay(existing.conn, pc.conn, uuid)
		return
	}

	select {
	case <-pc.done:
		return
	case <-timeAfter(config.RelayPairTimeout):
		if val, ok := s.pending.Load(uuid); ok && val.(*pendingConn) == pc {
			s.pending.Delete(uuid)
			s.authorizations.Release(uuid)
			pc.close()
			log.Printf("[relay] Pair timeout for UUID %s", relayUUIDLogID(uuid))
		}
	case <-s.ctx.Done():
		if val, ok := s.pending.Load(uuid); ok && val.(*pendingConn) == pc {
			s.pending.Delete(uuid)
			s.authorizations.Release(uuid)
			pc.close()
		}
	}
}

// takeSessionPlaces counts a session against the session limit of the
// addresses of its sides; release gives the places back. False when one of
// them is at its limit: then none is taken.
func (s *Server) takeSessionPlaces(uuid string, addrs ...string) (release func(), ok bool) {
	if s.sessionLimiter == nil {
		return func() {}, true
	}
	var taken []string
	release = func() {
		for _, ip := range taken {
			s.sessionLimiter.Release(ip)
		}
	}
	for _, addr := range addrs {
		ip, _, err := net.SplitHostPort(addr)
		if err != nil {
			ip = addr
		}
		if !s.sessionLimiter.Acquire(ip) {
			log.Printf("[relay] Active session limit exceeded for %s (UUID %s)", ip, relayUUIDLogID(uuid))
			release()
			return nil, false
		}
		taken = append(taken, ip)
	}
	return release, true
}

// startRelay runs the bidirectional byte copy between two paired connections.
func (s *Server) startRelay(conn1, conn2 net.Conn, uuid string) {
	release, ok := s.takeSessionPlaces(uuid, conn1.RemoteAddr().String(), conn2.RemoteAddr().String())
	if !ok {
		conn1.Close()
		conn2.Close()
		return
	}
	defer release()

	s.ActiveSessions.Add(1)
	s.TotalRelayed.Add(1)

	log.Printf("[relay] Pair established: %s <-> %s (UUID: %s)",
		conn1.RemoteAddr(), conn2.RemoteAddr(), relayUUIDLogID(uuid))

	s.reportStarted(uuid)

	// NOTE: Do NOT send RelayResponse confirmation to clients here.
	// The RustDesk client's create_relay() does not read any response from
	// the relay server after sending RequestRelay. The client's
	// secure_connection() immediately reads the first message expecting
	// Message::SignedId (message.proto) from the target peer. Injecting a
	// RendezvousMessage::RelayResponse (rendezvous.proto) here would be
	// parsed as the wrong proto type, breaking the E2E encryption handshake
	// and causing the connection to fall back to unencrypted mode.

	// M7: Set initial idle timeout deadlines. These are extended by the
	// idleTimeoutConn wrapper on every successful Read, so active sessions
	// stay alive while truly idle sessions get cleaned up.
	idleTimeout := config.RelayIdleTimeout
	conn1.SetDeadline(time.Now().Add(idleTimeout))
	conn2.SetDeadline(time.Now().Add(idleTimeout))

	// Wrap connections with idle-timeout extension
	ic1 := &idleTimeoutConn{Conn: conn1, timeout: idleTimeout}
	ic2 := &idleTimeoutConn{Conn: conn2, timeout: idleTimeout}

	// Set up readers/writers with optional bandwidth limiting
	var r1 io.Reader = ic1
	var r2 io.Reader = ic2
	var w1 io.Writer = ic1
	var w2 io.Writer = ic2

	if s.bwLimiter != nil {
		r1 = s.bwLimiter.WrapReader(ic1)
		r2 = s.bwLimiter.WrapReader(ic2)
		w1 = s.bwLimiter.WrapWriter(ic1)
		w2 = s.bwLimiter.WrapWriter(ic2)
	}

	done := make(chan struct{})
	var once sync.Once
	from1, from2 := s.meters(nil, nil)
	r1 = io.TeeReader(r1, from1)
	r2 = io.TeeReader(r2, from2)

	// Bidirectional copy — raw bytes, no protobuf parsing
	go func() {
		io.Copy(w1, r2)
		once.Do(func() { close(done) })
	}()

	go func() {
		io.Copy(w2, r1)
		once.Do(func() { close(done) })
	}()

	// The server's end (Stop after the shutdown grace) ends the session
	stop := context.AfterFunc(s.baseCtx(), func() {
		conn1.Close()
		conn2.Close()
	})
	defer stop()

	// Wait for one direction to finish, then clean up both
	<-done

	s.reportEnded(uuid, from1, from2)

	conn1.Close()
	conn2.Close()

	if s.bwLimiter != nil {
		// Two WrapReader calls = two sessions tracked
		s.bwLimiter.SessionDone()
		s.bwLimiter.SessionDone()
	}

	s.ActiveSessions.Add(-1)
	log.Printf("[relay] Session ended: UUID %s (active: %d)", relayUUIDLogID(uuid), s.ActiveSessions.Load())
}

// idleTimeoutConn wraps a net.Conn and extends the deadline on every successful
// Read or Write. This ensures that active relay sessions stay alive while truly
// idle sessions (where both sides have gone silent) are closed after the timeout.
// M7: Prevents stale io.Copy goroutines from hanging forever.
type idleTimeoutConn struct {
	net.Conn
	timeout time.Duration
}

func (c *idleTimeoutConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 {
		c.Conn.SetDeadline(time.Now().Add(c.timeout))
	}
	return n, err
}

func (c *idleTimeoutConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if n > 0 {
		c.Conn.SetDeadline(time.Now().Add(c.timeout))
	}
	return n, err
}

// cleanupPending periodically removes stale pending connections.
func (s *Server) cleanupPending() {
	defer s.wg.Done()

	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			s.pending.Range(func(key, value any) bool {
				pc := value.(*pendingConn)
				if time.Since(pc.created) > config.RelayPairTimeout {
					if _, loaded := s.pending.LoadAndDelete(key); loaded {
						s.authorizations.Release(key.(string))
						pc.close()
						pc.markDone()
					}
				}
				return true
			})
		}
	}
}
