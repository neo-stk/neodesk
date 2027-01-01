// Package signal implements the NeoDesk signal server (hbbs equivalent).
// It handles device registration, hole punching, NAT tests, and online queries
// over UDP, TCP, and WebSocket transports.
package signal

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/billing"
	"github.com/neodeskapp/neodesk/neodesk-server/codec"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/events"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/clientaddr"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/envvar"
	"github.com/neodeskapp/neodesk/neodesk-server/kxseen"
	"github.com/neodeskapp/neodesk/neodesk-server/metrics"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	"github.com/neodeskapp/neodesk/neodesk-server/policy"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
	"github.com/neodeskapp/neodesk/neodesk-server/ratelimit"
	"github.com/neodeskapp/neodesk/neodesk-server/relay"
	"github.com/neodeskapp/neodesk/neodesk-server/security"
	"github.com/neodeskapp/neodesk/neodesk-server/serverkey"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

// tcpPunchConn tracks a TCP signal connection that is waiting for forwarded
// messages (e.g., RelayResponse from target). The write mutex serialises all
// writes to the connection so that both the main read-loop and the forwarder
// can safely write.
type tcpPunchConn struct {
	conn      net.Conn              // underlying connection (plain mode)
	secure    *crypto.SecureTCPConn // set when connection uses NaCl encryption
	ws        *codec.WSConn         // a WebSocket that ran the key exchange, in place of the two
	writeMu   sync.Mutex
	createdAt time.Time // M2: track creation time for TTL eviction
	peerID    string    // set after RegisterPk on this TCP session
	alive     tcpAlive  // tcp_alive.go
	// panel marks the console's bridge of the browser viewer (a plain
	// connection from a trusted proxy address with the panel proof);
	// panelTLS that the proof says the browser's upgrade came over HTTPS.
	// A caller secret travels on such a bridge only with both
	panel    bool
	panelTLS bool
}

// pendingUUID tracks a relay session correlation for RelayResponse forwarding.
// Some RustDesk clients omit the UUID in RelayResponse; others omit
// initiator identity. We store both so the reverse path does not fall back to
// unsafe FindByIP on shared NAT.
type pendingUUID struct {
	uuid            string
	targetID        string
	initiatorID     string
	correlationAddr string
	advertisedAddr  string
	createdAt       time.Time
	// account is the console account behind the punch request
	// (controllerAccount: the web client's proof or NeoDesk Desktop's
	// client token; 0 for none) and consoleSession the console session
	// the web client's proof named, so a relay ticket the target's
	// RelayResponse makes later names them like one made at RequestRelay.
	// They come from that request only: a later entry for the same
	// endpoint (a guest's bridge on a reused port) never inherits them
	account        int64
	consoleSession string
	// secretConn is the connection the punch request came on when a
	// caller secret may travel on it (carriesSecret), nil otherwise. The
	// secret of a ticket the target's RelayResponse makes goes to this
	// connection alone, never to whatever holds the address later. Like
	// the account it is never inherited, and it stays on this pod
	secretConn *tcpPunchConn
	// attempt is the connection session the punch request recorded
	// (notePendingAttempt), 0 for none: a relay the target answers with is
	// recorded on it. A later entry for the same endpoint keeps it only
	// for the same initiator
	attempt atomic.Int64
}

// pendingPunch tracks a scheduled P2P-first fallback for an initiator that is
// waiting for its target to complete hole punching. When the
// target responds with PunchHoleSent in time, handlePunchHoleSent cancels the
// fallback and the genuine PunchHoleResponse (carrying the target's punched
// address) is delivered. Otherwise the fallback fires, delivering a
// relay-capable response so the client can fall back to relay instead of
// hanging.
type pendingPunch struct {
	timer     *time.Timer
	fired     atomic.Bool
	createdAt time.Time
}

// writeProto sends a protobuf message, using encryption if the connection is secure.
func (pc *tcpPunchConn) writeProto(msg *pb.RendezvousMessage) error {
	if pc.ws != nil {
		return pc.ws.WriteMessage(msg)
	}
	pc.writeMu.Lock()
	defer pc.writeMu.Unlock()
	if pc.secure != nil {
		return pc.secure.WriteMessage(msg)
	}
	if !pc.carriesSecret() {
		// A caller secret never goes over a plain client connection, nor
		// over the bridge of a browser that came without HTTPS
		stripCallerSecret(msg)
	}
	return codec.WriteRawProto(pc.conn, msg)
}

// tcpPunchConnForPeer returns a keep-alive TCP signal connection bound to peerID
// (RegisterPk / punch session). Used to deliver PunchHole/RequestRelay to
// TCP-only targets that have no UDP heartbeat.
func (s *Server) tcpPunchConnForPeer(peerID string) *tcpPunchConn {
	if s == nil || peerID == "" {
		return nil
	}
	var found *tcpPunchConn
	s.tcpPunchConns.Range(func(_, value any) bool {
		pc, ok := value.(*tcpPunchConn)
		if ok && pc != nil && pc.peerID == peerID {
			found = pc
			return false
		}
		return true
	})
	return found
}

// Server is the main signal server instance.
type Server struct {
	// nudge rate-limits NudgeDevice (nudge.go)
	nudge nudges
	// blocks holds each device's block of new sessions (session_block.go)
	blocks     blockCache
	rendezvous *metrics.RendezvousMetrics // nil: METRICS_RENDEZVOUS off (metrics.go)
	cfg        *config.Config
	kp         *crypto.KeyPair
	db         db.Database
	peers      *peer.Map
	blocklist  *security.Blocklist
	limiter    *ratelimit.IPLimiter
	// relayAddressAtLimit reports whether an initiator's own address already
	// holds as many relay connections as the local relay allows, so the next
	// one of its tunnel would be refused (SetRelayAddressAtLimit). nil, or a
	// clustered server whose relay may be another pod, means the app is told
	// nothing extra and shows the general message.
	relayAddressAtLimit func(ip string) bool
	// proofs answers for the devices' security-chip proofs
	// (device_proofs.go); nil asks for none
	proofs DeviceProofs
	// onlineLimiter counts the OnlineRequests of each address (see
	// SetRateLimiter); nil allows all.
	onlineLimiter *ratelimit.WindowCounter
	// portAsks limits the answers to apps that ask for their UDP port
	// (udp_port.go)
	portAsks *portAsks
	eventBus *events.Bus
	auditLog *audit.Logger
	udpConn  *net.UDPConn
	tcpLn    net.Listener
	natLn    net.Listener
	wsHTTP   *http.Server // WebSocket signal listener
	// draining is set by Drain: the listeners are closed on purpose, and
	// the loops that read them end
	draining atomic.Bool

	ctx context.Context
	// runCtx is ctx for baseContext, which other goroutines ask while Start
	// sets it
	runCtx atomic.Pointer[context.Context]
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// tcpPunchConns maps remote-addr string → *tcpPunchConn for initiator TCP
	// connections that are waiting in a keep-alive loop (PunchHoleRequest).
	// When a target sends a RelayResponse, we decode socket_addr to find the
	// initiator's addr key and forward the message over their TCP connection.
	tcpPunchConns sync.Map // map[string]*tcpPunchConn

	// wsPunchConns maps normalizeAddrKey(ip:port) → *codec.WSConn for WebSocket
	// initiators waiting for async PunchHole/RelayResponse. Exact port
	// matching avoids delivering signed PKs to the wrong peer behind shared NAT.
	wsPunchConns sync.Map // map[string]*codec.WSConn

	// pendingRelayUUIDs tracks relay session correlation by target + initiator
	// endpoint. Key=targetID + initiator endpoint, Value=*pendingUUID.
	// Including the endpoint prevents parallel sessions to one target from
	// borrowing each other's UUID / initiator identity.
	pendingRelayUUIDs sync.Map // map[string]*pendingUUID

	// pendingRelayByUUID indexes the same pendingUUID entries by relay UUID so
	// RelayResponse can recover target/initiator when socket_addr correlation
	// is incomplete.
	pendingRelayByUUID sync.Map // map[string]*pendingUUID

	// pendingRelayByAdvertised indexes the address sent in RequestRelay.socket_addr
	// back to the pending session. This keeps legacy clients without a UUID
	// correlated after WebSocket mode stops advertising the proxy port.
	pendingRelayByAdvertised sync.Map // map[targetID + "\x00" + advertisedAddr]*pendingUUID

	// pendingPunches tracks P2P-first fallback timers per initiator address.
	// Key=normalizeAddrKey(initiatorAddr), Value=*pendingPunch.
	pendingPunches sync.Map // map[string]*pendingPunch

	// pendingLANs tracks native LAN address exchanges independently from relay
	// correlation and WAN P2P-first fallbacks. Key=target ID + initiator endpoint.
	pendingLANs sync.Map // map[string]*pendingLAN

	// lastSharedNATWarnUnixNano rate-limits SAME_NAT_RELAY=false warnings.
	lastSharedNATWarnUnixNano atomic.Int64

	// localIP is the server's public IP address: the one found last, from the
	// database, until findPublicIP has asked for it anew. Used to build the
	// relay server address when -relay-servers is not set.
	localIP atomic.Value // stores string

	// askPublicIP asks for the public address (detectPublicIP).
	askPublicIP func(context.Context) (ip, refused string)

	// inContainer says the server runs in a container: its LAN address is the
	// container's own, which no device elsewhere reaches.
	inContainer bool

	// publicIPAsked is closed once the first search for the public address is
	// over, and publicIPWait after the start at the latest. nil before the
	// start.
	publicIPAsked chan struct{}
	publicIPWait  time.Duration

	// lanIP is the server's local/private IP address (from OS routing table).
	// Used for LAN relay advertisements when both peers are on the same network.
	lanIP atomic.Value // stores string

	// lanGateway is the gateway of the server's default route (Linux
	// routing table, defaultGateway); "" where there is none. A peer at
	// this address reaches the server through the gateway's NAT.
	lanGateway atomic.Value // stores string

	// lanNet is the optional LAN CIDR from MASK / -mask. When nil,
	// peer subnet checks fall back to the historic IPv4 /24 comparison.
	lanNet *net.IPNet

	// networkPolicy resolves org-level block_direct_p2p / allowed relay servers.
	networkPolicy *policy.NetworkResolver

	billing *billing.Service

	// tickets is the relay ticket store sessions are admitted on (see
	// SetTickets); nil means relay.DefaultTickets.
	tickets relay.Tickets
	// siteRouter finds relay node routes (SetSiteRouter); nil for none
	siteRouter SiteRouter
	siteMu     sync.RWMutex

	// wsConns and natConns count the open connections of the WebSocket
	// signal port and the NAT test port.
	wsConns  *connLimiter
	natConns *connLimiter

	// maxPendingEnrollments caps the managed-mode approval queue.
	maxPendingEnrollments int

	// refusals decides which refusals of unauthenticated requests are
	// audited.
	refusals *refusalCounter
	// enrollmentLines decides which log lines about devices that wait for
	// approval or are refused by the enrollment mode are written.
	enrollmentLines *refusalCounter
	// known, knownLimiter and connRefusals belong to the limit of new TCP
	// connections (known_addresses.go): the addresses with the higher limit,
	// their counter (nil without a limit) and the log lines about refusals.
	known        *knownAddresses
	knownLimiter *ratelimit.WindowCounter
	connRefusals *refusalCounter

	// panelProof is the encoded secret field the console's bridge sends
	// first (see panel_proof.go); panelConns holds the open TCP
	// connections that sent it, by normalizeAddrKey of their address.
	panelProof []byte
	panelConns sync.Map // map[string]*panelConn

	// controllerFeatures looks up the client features of a console
	// account (see client_features.go); nil until the console sets it.
	controllerFeatures atomic.Pointer[ControllerFeatures]
	// apiProxy answers HttpProxyRequest (see http_proxy.go); nil until
	// the API is set.
	apiProxy atomic.Pointer[http.Handler]

	// cl reaches peers and connections held by other pods (cluster.go);
	// nil when the server runs alone.
	cl *clusterLink

	// fwd is which addresses came through which relay node (forward.go).
	fwd forwards

	// keyCheck compares the licence_key of punch-hole requests with the
	// server's key (server_key.go); nil checks nothing.
	keyCheck *serverkey.Check
	// kxBook notes the key exchange version each identified device ran
	// on its secure channel (kx_minimum.go); nil notes nothing
	kxBook *kxseen.Book
}

// New creates a new signal server instance.
func New(cfg *config.Config, kp *crypto.KeyPair, database db.Database) *Server {
	s := &Server{
		cfg:           cfg,
		kp:            kp,
		db:            database,
		peers:         peer.NewMap(),
		eventBus:      events.NewBus(),
		networkPolicy: policy.NewNetworkResolver(database),
		wsConns:       newConnLimiter(maxWSSignalConnsPerHost, maxWSSignalConns),
		natConns:      newConnLimiter(maxNATConnsPerHost, maxNATConns),
		portAsks:      newPortAsks(),

		maxPendingEnrollments: defaultMaxPendingEnrollments,
		refusals:              newRefusalCounter(refusalAuditWindow, refusalAuditBudget),
		enrollmentLines:       newRefusalCounter(enrollmentLogWindow, enrollmentLogBudget),
		known:                 newKnownAddresses(knownAddressTTL, maxKnownAddresses),
		connRefusals:          newRefusalCounter(refusalAuditWindow, refusalAuditBudget),
		panelProof:            newPanelProof(),
		askPublicIP:           detectPublicIP,
		inContainer:           envvar.InContainer(),
		publicIPWait:          2 * time.Second,
	}
	if cfg != nil {
		s.lanNet = parseLANMask(cfg.Mask)
	}
	return s
}

// parseLANMask parses MASK / -mask (e.g. "192.168.0.0/16"). Empty or invalid
// values yield nil so callers keep the default /24 LAN detection behaviour.
func parseLANMask(mask string) *net.IPNet {
	mask = strings.TrimSpace(mask)
	if mask == "" {
		return nil
	}
	_, network, err := net.ParseCIDR(mask)
	if err != nil {
		log.Printf("[signal] WARN: invalid MASK %q (%v); falling back to /24 LAN detection", mask, err)
		return nil
	}
	log.Printf("[signal] LAN MASK configured: %s", network.String())
	return network
}

// SetBlocklist sets the blocklist used by the signal server.
func (s *Server) SetBlocklist(bl *security.Blocklist) {
	s.blocklist = bl
}

// SetRelayAddressAtLimit gives the signal server a way to ask the local
// relay whether an initiator's address is already at its connection limit.
// It is used only to name the reason a tunnel's next connection is refused;
// the relay still decides when a connection arrives. A clustered server
// skips it, since the relay the initiator will use may be another pod.
func (s *Server) SetRelayAddressAtLimit(f func(ip string) bool) {
	s.relayAddressAtLimit = f
}

// SetRateLimiter sets the IP rate limiter used by the signal server. The
// OnlineRequests of an address are limited along with it, to
// onlineRequestsPerLimit times its limit a minute, and the connections of a
// known address to knownConnsPerLimit times it; a limiter that allows
// everything (SIGNAL_RATE_LIMIT_PER_IP=0) leaves both unlimited too.
func (s *Server) SetRateLimiter(l *ratelimit.IPLimiter) {
	s.limiter = l
	s.onlineLimiter, s.knownLimiter = nil, nil
	if n := l.Limit(); n > 0 {
		s.knownLimiter = ratelimit.NewWindowCounter(n*knownConnsPerLimit, time.Minute)
		s.onlineLimiter = ratelimit.NewWindowCounter(n*onlineRequestsPerLimit, time.Minute)
	}
}

// SetAuditLogger sets the audit logger used by the signal server. Rejected
// registration attempts (soft-deleted, banned, enrollment policy, renamed ID)
// are recorded so administrators have forensic visibility (GHSA-3v82-3gf8-fxx8).
func (s *Server) SetAuditLogger(l *audit.Logger) {
	s.auditLog = l
}

// SetBillingService attaches commercialization billing gates to signal handling.
func (s *Server) SetBillingService(b *billing.Service) {
	s.billing = b
}

// PeerMap returns the server's in-memory peer map for external access (e.g., API).
func (s *Server) PeerMap() *peer.Map {
	return s.peers
}

// EventBus returns the server's event bus for external access (e.g., API WebSocket).
func (s *Server) EventBus() *events.Bus {
	return s.eventBus
}

// detectLANIP finds the server's LAN address and gateway in the routing
// table, without asking the network.
func (s *Server) detectLANIP() {
	conn, err := net.Dial("udp4", "8.8.8.8:53")
	if err == nil {
		localAddr := conn.LocalAddr().(*net.UDPAddr)
		lanIP := localAddr.IP.String()
		s.lanIP.Store(lanIP)
		conn.Close()
		log.Printf("[signal] Detected LAN IP: %s (used for local relay advertisements)", lanIP)
	}
	if gw := defaultGateway(); gw != nil {
		s.lanGateway.Store(gw.String())
		log.Printf("[signal] Detected gateway: %s (its peers get the configured relay, not the LAN IP)", gw)
	}
}

// publicIPKey keeps the public address found last in server_config.
const publicIPKey = "signal_public_ip"

// takeKeptPublicIP has getRelayServer name the public address found last.
func (s *Server) takeKeptPublicIP() {
	if s.db == nil {
		return
	}
	kept, err := s.db.GetConfig(publicIPKey)
	if err != nil {
		log.Printf("[signal] The public IP found last can't be read: %v", err)
	} else if isPublicIPv4(kept) {
		s.localIP.Store(kept)
	}
}

// PublicIP is the server's public address, the one found last until a lookup
// has answered; "" when none ever was.
func (s *Server) PublicIP() string {
	ip, _ := s.localIP.Load().(string)
	return ip
}

// keepPublicIP has getRelayServer name ip, and keeps it for the next start.
func (s *Server) keepPublicIP(ip string) {
	s.localIP.Store(ip)
	if s.db == nil {
		return
	}
	kept, err := s.db.GetConfig(publicIPKey)
	if err == nil && kept != ip {
		err = s.db.SetConfig(publicIPKey, ip)
	}
	if err != nil {
		log.Printf("[signal] The public IP can't be kept for the next start: %v", err)
	}
}

// publicIPPending reports whether a request for a relay should wait
// (awaitPublicIP) because the server asks for its public address for the
// first time ever: with the LAN address, a session from outside would fail. A
// relay server that is set needs no public address.
func (s *Server) publicIPPending() bool {
	select {
	case <-s.publicIPAsked:
		return false
	default:
		return s.publicIPAsked != nil && s.localIP.Load() == nil && len(s.cfg.GetRelayServers()) == 0
	}
}

// awaitPublicIP holds a request for a relay back while publicIPPending, for
// publicIPWait at most.
func (s *Server) awaitPublicIP() {
	if s.publicIPPending() {
		<-s.publicIPAsked
	}
}

// findPublicIP asks external services for the server's public address, which
// getRelayServer names from then on. It asks again every minute until one
// answers, or once when the relay servers are set. Meanwhile devices get the
// address found last, or the LAN address when none ever was; a server that
// started before its network finds that one here too.
func (s *Server) findPublicIP(ctx context.Context) {
	asked := sync.OnceFunc(func() { close(s.publicIPAsked) })
	defer asked()
	defer time.AfterFunc(s.publicIPWait, asked).Stop()
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()
	for warned := false; ; warned = true {
		if s.lanIP.Load() == nil {
			s.detectLANIP()
		}
		ip, refused := s.askPublicIP(ctx)
		if ip != "" {
			s.keepPublicIP(ip)
			log.Printf("[signal] Detected public IP: %s (used for relay advertisements)", ip)
			return
		}
		asked()
		if ctx.Err() != nil || len(s.cfg.GetRelayServers()) > 0 {
			return
		}
		if !warned {
			s.warnNoPublicIP(refused)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// warnNoPublicIP says in the log which address devices get while no public one
// is found, and how to set it. refused is what a lookup answered instead.
func (s *Server) warnNoPublicIP(refused string) {
	if refused != "" {
		log.Printf("[signal] WARN: The lookup of the public IP answered %q, which is no public IPv4 address", refused)
	}
	lan, _ := s.lanIP.Load().(string)
	switch kept := s.PublicIP(); {
	case kept != "":
		log.Printf("[signal] WARN: No public IP detected yet, devices get the one found last as the relay: %s", kept)
	case s.inContainer:
		log.Printf("[signal] WARN: No public IP detected yet, devices get the container's own address as the relay, which they can't reach: %s", cmp.Or(lan, "none found"))
		log.Printf("[signal] WARN: Set RELAY_SERVERS=YOUR.PUBLIC.IP in the .env next to the compose file, then run docker compose up -d")
	default:
		log.Printf("[signal] WARN: No public IP detected yet, devices get the LAN IP as the relay: %s", cmp.Or(lan, "none found"))
		log.Printf("[signal] WARN: Remote relay connections will fail! Set -relay-servers YOUR.PUBLIC.IP or RELAY_SERVERS env var.")
	}
}

// publicIPServices tell a caller its public address. Plain HTTP is for
// networks that block outbound HTTPS.
var publicIPServices = []string{
	"https://checkip.amazonaws.com",
	"https://api.ipify.org",
	"https://ifconfig.me/ip",
	"http://checkip.amazonaws.com",
	"http://api.ipify.org",
	"http://ifconfig.me/ip",
}

// detectPublicIP asks publicIPServices one after the other for the server's
// public IPv4 address, over IPv4 only. "" when none has one, and when ctx
// ends; refused is then the last answer that was something else.
func detectPublicIP(ctx context.Context) (ip, refused string) {
	dialer := &net.Dialer{}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		Proxy:             http.ProxyFromEnvironment,
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return dialer.DialContext(ctx, "tcp4", addr)
		},
	}}
	for _, service := range publicIPServices {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, service, nil)
		if err != nil {
			continue
		}
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 64))
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK {
			continue
		}
		if ip = strings.TrimSpace(string(body)); isPublicIPv4(ip) {
			return ip, ""
		}
		refused = ip
	}
	return "", refused
}

// isPublicIPv4 reports whether ip is an IPv4 address that devices elsewhere
// can reach: no private one and no loopback. getRelayServer puts the port
// right behind it, which an IPv6 address doesn't take.
func isPublicIPv4(ip string) bool {
	addr, err := netip.ParseAddr(ip)
	return err == nil && addr.Is4() && addr.IsGlobalUnicast() && !addr.IsPrivate()
}

// Start launches all signal server listeners and the heartbeat cleaner.
func (s *Server) Start(ctx context.Context) error {
	s.ctx, s.cancel = context.WithCancel(ctx)
	s.runCtx.Store(&s.ctx)
	s.takeKeptPublicIP()
	s.publicIPAsked = make(chan struct{})
	if s.clustered() {
		go s.cl.writeUDPIndex(s)
	}

	// Start UDP listener on signal port (main signal traffic)
	udpAddr, err := net.ResolveUDPAddr("udp", config.ListenAddr(s.cfg.SignalPort))
	if err != nil {
		return fmt.Errorf("signal: resolve UDP addr: %w", err)
	}
	s.udpConn, err = net.ListenUDP("udp", udpAddr)
	if err != nil {
		return fmt.Errorf("signal: listen UDP :%d: %w", s.cfg.SignalPort, err)
	}
	log.Printf("[signal] UDP listening on :%d", s.cfg.SignalPort)

	// The server's addresses for relay advertisements, used when
	// -relay-servers is not set. Only the public one needs the network: it is
	// looked up below, beside the listeners.
	s.detectLANIP()

	// Start TCP listener on signal port (TCP fallback for signal)
	s.tcpLn, err = net.Listen("tcp", config.ListenAddr(s.cfg.SignalPort))
	if err != nil {
		return fmt.Errorf("signal: listen TCP :%d: %w", s.cfg.SignalPort, err)
	}

	// Phase 3: Wrap TCP signal listener with dual-mode TLS if enabled.
	// Dual-mode auto-detects TLS ClientHello (0x16) vs plain protobuf,
	// allowing both legacy and TLS clients on the same port.
	var tlsCfg *tls.Config
	if s.cfg.SignalTLSEnabled() {
		tlsCfg, err = config.LoadTLSConfig(s.cfg.TLSCertFile, s.cfg.TLSKeyFile)
		if err != nil {
			return fmt.Errorf("signal: %w", err)
		}
		s.tcpLn = config.NewDualModeListener(s.tcpLn, tlsCfg)
		log.Printf("[signal] TCP+TLS (dual-mode) listening on :%d", s.cfg.SignalPort)
	} else {
		log.Printf("[signal] TCP listening on :%d", s.cfg.SignalPort)
	}

	// Start NAT test listener on signal port - 1 (TCP 21115)
	s.natLn, err = net.Listen("tcp", config.ListenAddr(s.cfg.NATTestPort()))
	if err != nil {
		return fmt.Errorf("signal: listen NAT TCP :%d: %w", s.cfg.NATTestPort(), err)
	}

	// Phase 3: Wrap NAT test listener with dual-mode TLS if enabled.
	if s.cfg.SignalTLSEnabled() {
		tlsCfg, err := config.LoadTLSConfig(s.cfg.TLSCertFile, s.cfg.TLSKeyFile)
		if err != nil {
			return fmt.Errorf("signal: NAT TLS: %w", err)
		}
		s.natLn = config.NewDualModeListener(s.natLn, tlsCfg)
		log.Printf("[signal] NAT test TCP+TLS (dual-mode) listening on :%d", s.cfg.NATTestPort())
	} else {
		log.Printf("[signal] NAT test/online TCP listening on :%d", s.cfg.NATTestPort())
	}

	// The WebSocket listener uses the same TLS config (WSS). It is made here,
	// so a Stop right after the start finds it
	s.wsHTTP = s.newWSServer(tlsCfg)

	// Launch goroutines
	s.wg.Add(6)
	go s.serveUDP()
	go s.serveTCP()
	go s.serveNAT()
	go s.serveWS()
	go s.heartbeatCleaner()
	go s.cleanupTCPPunchConns()
	s.wg.Go(func() { s.findPublicIP(s.ctx) })
	s.startPeerIDChangeListener()
	s.startApprovalListener()
	s.startBlockListener()
	s.maybeWarnSharedNATRelayDisabled()

	return nil
}

// Drain stops taking signal traffic while the process keeps running
// (a pod that shuts down): it closes the UDP, TCP, NAT test and WebSocket
// listeners and the connections of the peers registered here, so their
// next registration reaches another pod at once. Relay sessions are not
// touched. Stop still runs afterwards.
func (s *Server) Drain() {
	if !s.draining.CompareAndSwap(false, true) {
		return
	}
	log.Printf("[signal] Draining: no more registrations here, peers move to other pods")
	if s.udpConn != nil {
		s.udpConn.Close()
	}
	if s.tcpLn != nil {
		s.tcpLn.Close()
	}
	if s.natLn != nil {
		s.natLn.Close()
	}
	if s.wsHTTP != nil {
		_ = s.wsHTTP.Close()
	}
	s.peers.CloseLocalConnections()
}

// Stop gracefully shuts down all signal server listeners.
func (s *Server) Stop() {
	log.Printf("[signal] Shutting down...")
	s.cancel()

	if s.udpConn != nil {
		s.udpConn.Close()
	}
	if s.tcpLn != nil {
		s.tcpLn.Close()
	}
	if s.natLn != nil {
		s.natLn.Close()
	}
	if s.wsHTTP != nil {
		s.wsHTTP.Shutdown(context.Background())
	}
	s.stopForwards()

	s.wg.Wait()
	log.Printf("[signal] Stopped")
}

// serveUDP reads datagrams from the UDP socket and dispatches them.
func (s *Server) serveUDP() {
	defer s.wg.Done()

	buf := make([]byte, 65536)
	for {
		n, raddr, err := s.udpConn.ReadFromUDP(buf)
		if err != nil {
			if s.draining.Load() {
				return
			}
			select {
			case <-s.ctx.Done():
				return
			default:
				log.Printf("[signal] UDP read error: %v", err)
				continue
			}
		}

		if s.answerPortAsk(buf[:n], raddr, func(answer []byte) { s.udpConn.WriteToUDP(answer, raddr) }) {
			continue
		}

		msg := &pb.RendezvousMessage{}
		if err := proto.Unmarshal(buf[:n], msg); err != nil {
			log.Printf("[signal] UDP unmarshal from %s: %v", raddr, err)
			continue
		}

		s.heardDirectly(raddr)
		s.noteUDPSource(raddr)
		s.recoverMessagePanic("UDP", raddr.String(), func() { s.handleUDPMessage(msg, raddr) })
	}
}

// recoverMessagePanic runs fn and turns a panic into a log line, so one
// malformed message from a client cannot stop the process that also serves
// the API and the console.
func (s *Server) recoverMessagePanic(transport, remote string, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[signal] %s message from %q: recovered panic: %v", transport, remote, r)
		}
	}()
	fn()
}

// serveTCP accepts TCP connections and handles framed signal messages.
// M4: TCP connections are rate-limited per address.
func (s *Server) serveTCP() {
	defer s.wg.Done()

	config.ServeConns(s.ctx, s.tcpLn, "[signal] TCP", func(conn net.Conn) {
		// M4: Rate-limit TCP signal connections per address to prevent
		// resource exhaustion (known_addresses.go).
		if s.limiter != nil {
			host, _, _ := net.SplitHostPort(conn.RemoteAddr().String())
			if !s.allowSignalConnection(host) {
				conn.Close()
				return
			}
		}

		go s.recoverMessagePanic("TCP", conn.RemoteAddr().String(), func() { s.handleTCPConn(conn) })
	})
}

// normalizeAddrKey produces a canonical "ip:port" string suitable for use as
// a map key.  IPv4-mapped IPv6 addresses like [::ffff:1.2.3.4] are reduced to
// their IPv4 form so that TCP and UDP representations of the same endpoint
// always match.
func normalizeAddrKey(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return addr
	}
	if ip4 := ip.To4(); ip4 != nil {
		return net.JoinHostPort(ip4.String(), port)
	}
	return addr
}

// handleTCPConn handles a single TCP signal connection.
// Matches Rust hbbs behavior: reads framed protobuf in a loop.
// PunchHoleRequest, RequestRelay, and RegisterPk keep the connection alive
// (RegisterPk so viewer-only PunchHole can use tcpSessionPeerID on the
// same session); other message types close after handling.
//
// When in keep-alive mode the connection is registered in tcpPunchConns so that
// RelayResponse messages from the target peer can be forwarded here.  Go's
// net.Conn supports concurrent Read+Write, and we use tcpPunchConn.writeMu to
// serialise writes from both the main loop and the forwarder.
func (s *Server) handleTCPConn(conn net.Conn) {
	defer conn.Close()

	rawAddr := conn.RemoteAddr().String()
	addrKey := normalizeAddrKey(rawAddr)

	// Attempt secure TCP handshake (KeyExchange).
	// New clients (≥1.2.x) expect the server to send a KeyExchange first.
	// Old clients will simply send a protobuf message which we detect and
	// process directly without encryption.
	result, err := crypto.NegotiateSecureTCP(conn, s.kp.PrivateKey)
	if err != nil {
		if !isNormalClose(err) {
			log.Printf("[signal] TCP handshake with %s failed: %v", addrKey, err)
		}
		return
	}

	if result.Secure {
		log.Printf("[signal] Secure TCP session with %s", addrKey)
		s.handleSecureTCPConn(result.SecureConn, addrKey)
	} else {
		log.Printf("[signal] Plain TCP session with %s", addrKey)
		s.handlePlainTCPConn(conn, addrKey, result.FirstMsg)
	}
}

// handleSecureTCPConn handles a TCP connection with NaCl encryption active.
func (s *Server) handleSecureTCPConn(sc *crypto.SecureTCPConn, addrKey string) {
	pc := &tcpPunchConn{conn: sc, secure: sc, createdAt: time.Now()}
	defer pc.stopKeepAlive()
	registered := false
	defer func() {
		if registered {
			s.tcpPunchConns.Delete(addrKey)
			log.Printf("[signal] TCP punch conn unregistered: %s (secure)", addrKey)
		}
	}()

	for {
		msg, err := sc.ReadMessage(30 * time.Second)
		if errors.Is(err, codec.ErrEmptyFrame) {
			if s.answeredKeepAlive(pc) {
				continue
			}
			return
		}
		if err != nil {
			if !isNormalClose(err) {
				log.Printf("[signal] Secure TCP read from %s: %v", addrKey, err)
			}
			return
		}

		if skip, closeConn := s.handleEmptyOrUnknownUnion(msg, addrKey, true); skip {
			if closeConn {
				return
			}
			continue
		}

		// A channel below the server's minimum key exchange version gets
		// the refusal for its request and closes (kx_minimum.go)
		if s.kxBelowMinimum(sc) {
			if resp := s.kxRefusal(msg, sc, sc.RemoteAddr()); resp != nil {
				_ = pc.writeProto(resp)
			}
			return
		}

		keepAlive := s.logAndCheckKeepAlive(msg, addrKey, true)

		if keepAlive && !registered {
			s.tcpPunchConns.Store(addrKey, pc)
			s.noteConn(addrKey)
			registered = true
			log.Printf("[signal] TCP punch conn registered: %s (secure)", addrKey)
		}

		resp := s.dispatchFrom(msg, sc.RemoteAddr(), pc)
		// The device its RegisterPk bound to the channel
		s.noteKx(pc, pc.peerID)
		if resp != nil {
			if err := pc.writeProto(resp); err != nil {
				log.Printf("[signal] Secure TCP write to %s: %v", addrKey, err)
				return
			}
		}
		s.keepAliveAfter(pc, msg, resp)

		if !keepAlive {
			return
		}
	}
}

// handlePlainTCPConn handles a plain (unencrypted) TCP connection — used by
// old clients that don't perform KeyExchange, and by the console's bridge
// for the browser's web client, whose first message is the panel proof.
func (s *Server) handlePlainTCPConn(conn net.Conn, addrKey string, firstMsg *pb.RendezvousMessage) {
	pc := &tcpPunchConn{conn: conn, createdAt: time.Now()}
	defer pc.stopKeepAlive()
	registered := false
	defer func() {
		if registered {
			s.tcpPunchConns.Delete(addrKey)
			log.Printf("[signal] TCP punch conn unregistered: %s", addrKey)
		}
	}()

	if claims, ok := s.readPanel(firstMsg); ok {
		firstMsg = nil
		userID, session := claims.userID, claims.session
		if s.panelSourceAllowed(conn.RemoteAddr()) {
			pc.panel = true
			pc.panelTLS = claims.tls
			pc := &panelConn{conn: conn, userID: userID, session: session, clientIP: claims.clientIP}
			s.panelConns.Store(addrKey, pc)
			defer s.panelConns.CompareAndDelete(addrKey, pc)
			log.Printf("[signal] TCP session %s is the console's web client", addrKey)
		} else {
			log.Printf("[signal] console proof from %s, which is outside PANEL_SIGNAL_PROXY_CIDRS: treated as any client", addrKey)
		}
	}

	// Process the first message that was already read during handshake.
	if firstMsg != nil {
		if skip, closeConn := s.handleEmptyOrUnknownUnion(firstMsg, addrKey, false); skip {
			if closeConn {
				return
			}
		} else {
			keepAlive := s.logAndCheckKeepAlive(firstMsg, addrKey, false)

			if keepAlive && !registered {
				s.tcpPunchConns.Store(addrKey, pc)
				s.noteConn(addrKey)
				registered = true
				log.Printf("[signal] TCP punch conn registered: %s", addrKey)
			}

			resp := s.dispatchFrom(firstMsg, conn.RemoteAddr(), pc)
			if resp != nil {
				if err := pc.writeProto(resp); err != nil {
					log.Printf("[signal] TCP write to %s: %v", addrKey, err)
					return
				}
			}
			s.keepAliveAfter(pc, firstMsg, resp)

			if !keepAlive {
				return
			}
		}
	}

	// Continue reading subsequent messages.
	for {
		msg, err := codec.ReadRawProto(conn, 30*time.Second)
		if errors.Is(err, codec.ErrEmptyFrame) {
			if s.answeredKeepAlive(pc) {
				continue
			}
			return
		}
		if err != nil {
			if !isNormalClose(err) {
				log.Printf("[signal] TCP read from %s: %v", addrKey, err)
			}
			return
		}

		if skip, closeConn := s.handleEmptyOrUnknownUnion(msg, addrKey, false); skip {
			if closeConn {
				return
			}
			continue
		}

		keepAlive := s.logAndCheckKeepAlive(msg, addrKey, false)

		if keepAlive && !registered {
			s.tcpPunchConns.Store(addrKey, pc)
			s.noteConn(addrKey)
			registered = true
			log.Printf("[signal] TCP punch conn registered: %s", addrKey)
		}

		resp := s.dispatchFrom(msg, conn.RemoteAddr(), pc)
		if resp != nil {
			if err := pc.writeProto(resp); err != nil {
				log.Printf("[signal] TCP write to %s: %v", addrKey, err)
				return
			}
		}
		s.keepAliveAfter(pc, msg, resp)

		if !keepAlive {
			return
		}
	}
}

// handleEmptyOrUnknownUnion handles RendezvousMessage with Union==nil.
// Returns (skip, closeConn):
//   - empty message (no unknown fields): soft-ignore keepalive → skip=true, closeConn=false
//   - unknown protobuf fields (schema drift): log field numbers → skip=true, closeConn=true
//   - Union set: skip=false (caller should dispatch normally)
func (s *Server) handleEmptyOrUnknownUnion(msg *pb.RendezvousMessage, addrKey string, secure bool) (skip, closeConn bool) {
	if msg == nil || msg.Union != nil {
		return false, false
	}
	tag := ""
	if secure {
		tag = " (secure)"
	}
	unknown := msg.ProtoReflect().GetUnknown()
	if len(unknown) == 0 {
		// Encrypted empty ping (or empty protobuf) — keep the connection (WS-style).
		return true, false
	}
	nums := unknownProtobufFieldNumbers(unknown)
	log.Printf("[signal] TCP msg from %s%s: empty Union with unknown protobuf fields %v (%d unknown bytes)",
		addrKey, tag, nums, len(unknown))
	return true, true
}

// logAndCheckKeepAlive logs the message type and returns true if the message
// type should keep the TCP connection alive for forwarding.
func (s *Server) logAndCheckKeepAlive(msg *pb.RendezvousMessage, addrKey string, secure bool) bool {
	tag := ""
	if secure {
		tag = " (secure)"
	}

	switch {
	case msg.GetPunchHoleRequest() != nil:
		log.Printf("[signal] TCP msg from %s%s: PunchHoleRequest (target=%q)", addrKey, tag, msg.GetPunchHoleRequest().Id)
		return true
	case msg.GetRequestRelay() != nil:
		log.Printf("[signal] TCP msg from %s%s: RequestRelay (target=%q, uuid=%q)", addrKey, tag, msg.GetRequestRelay().Id, relayUUIDShort(msg.GetRequestRelay().Uuid))
		return true
	case msg.GetRegisterPk() != nil:
		log.Printf("[signal] TCP msg from %s%s: RegisterPk (id=%q)", addrKey, tag, msg.GetRegisterPk().Id)
		// Keep alive so bindTCPSessionPeer + a following PunchHole/RequestRelay
		// on this connection can authorize without IP-only FindByIP.
		return true
	case msg.GetFetchLocalAddr() != nil:
		log.Printf("[signal] TCP msg from %s%s: FetchLocalAddr", addrKey, tag)
	case msg.GetLocalAddr() != nil:
		log.Printf("[signal] TCP msg from %s%s: LocalAddr (id=%q)", addrKey, tag, msg.GetLocalAddr().Id)
	case msg.GetRelayResponse() != nil:
		log.Printf("[signal] TCP msg from %s%s: RelayResponse (uuid=%q, id=%q)", addrKey, tag, relayUUIDShort(msg.GetRelayResponse().Uuid), msg.GetRelayResponse().GetId())
		return true
	case msg.GetPunchHoleSent() != nil:
		log.Printf("[signal] TCP msg from %s%s: PunchHoleSent (id=%q)", addrKey, tag, msg.GetPunchHoleSent().Id)
		return true
	case msg.GetPunchHoleResponse() != nil:
		log.Printf("[signal] TCP msg from %s%s: PunchHoleResponse", addrKey, tag)
	case msg.GetTestNatRequest() != nil:
		log.Printf("[signal] TCP msg from %s%s: TestNatRequest", addrKey, tag)
	case msg.GetHc() != nil:
		// don't log health checks
	case msg.GetHttpProxyRequest() != nil:
		req := msg.GetHttpProxyRequest()
		log.Printf("[signal] TCP msg from %s%s: HttpProxyRequest (method=%q path=%q)", addrKey, tag, req.GetMethod(), proxyPathForLog(req.GetPath()))
	case msg.GetIceCandidate() != nil:
		log.Printf("[signal] TCP msg from %s%s: IceCandidate (target=%q)", addrKey, tag, msg.GetIceCandidate().GetId())
	default:
		log.Printf("[signal] TCP msg from %s%s: unhandled type %T", addrKey, tag, msg.Union)
	}
	return false
}

// unknownProtobufFieldNumbers extracts distinct field numbers from raw unknown protobuf bytes.
func unknownProtobufFieldNumbers(b []byte) []int32 {
	var nums []int32
	seen := map[protowire.Number]struct{}{}
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			break
		}
		b = b[n:]
		n = protowire.ConsumeFieldValue(num, typ, b)
		if n < 0 {
			break
		}
		b = b[n:]
		if _, ok := seen[num]; ok {
			continue
		}
		seen[num] = struct{}{}
		nums = append(nums, int32(num))
	}
	return nums
}

// forwardToTCPInitiator looks up the initiator's TCP connection by address
// (decoded from RelayResponse.SocketAddr) and forwards the message.
//
// In Rust hbbs, send_to_tcp_sync removes the sink and drops it (closing the
// write-half).  However, RustDesk clients may not handle a half-closed TCP
// connection gracefully — they can interpret the FIN as an error instead of
// cleanly reading the response and proceeding to relay.  So we keep the
// connection open and let it time out naturally via the handleTCPConn read loop
// (30s timeout) or when the client closes its side.
func (s *Server) forwardToTCPInitiator(initiatorAddr string, msg *pb.RendezvousMessage) bool {
	normAddr := normalizeAddrKey(initiatorAddr)
	val, ok := s.tcpPunchConns.Load(normAddr)
	if !ok {
		return false
	}
	pc := val.(*tcpPunchConn)
	if err := pc.writeProto(msg); err != nil {
		log.Printf("[signal] TCP forward write to %s: %v", initiatorAddr, err)
		return false
	}
	return true
}

// forwardToInitiator delivers an async punch/relay message to the initiator
// over TCP (tcpPunchConns) or WebSocket (wsPunchConns / unique-IP fallback).
// Required for WSS clients behind reverse proxies which are never registered
// in tcpPunchConns. In a cluster, a connection another pod holds gets the
// message through that pod.
func (s *Server) forwardToInitiator(initiatorAddr string, msg *pb.RendezvousMessage) bool {
	if s.forwardToLocalInitiator(initiatorAddr, msg) {
		return true
	}
	key := normalizeAddrKey(initiatorAddr)
	if pod := s.ownerOf("sig:conn:" + key); pod != "" {
		return s.call(pod, "signal.forward-initiator", remoteMsg{Key: key, Msg: marshalMsg(msg)})
	}
	log.Printf("[signal] initiator forwarding: no TCP/WS conn for key %q (raw=%q)",
		normalizeAddrKey(initiatorAddr), initiatorAddr)
	return false
}

// forwardToLocalInitiator is forwardToInitiator on this pod's connections.
func (s *Server) forwardToLocalInitiator(initiatorAddr string, msg *pb.RendezvousMessage) bool {
	return s.forwardToTCPInitiator(initiatorAddr, msg) || s.forwardToWSInitiator(initiatorAddr, msg)
}

// registerWSPunchConn stores a WebSocket connection under its full ip:port key
// so async PunchHole/RelayResponse can be delivered without IP-only ambiguity.
func (s *Server) registerWSPunchConn(addr string, wsc *codec.WSConn) {
	if wsc == nil || addr == "" {
		return
	}
	key := normalizeAddrKey(addr)
	s.wsPunchConns.Store(key, wsc)
	s.noteConn(key)
}

// unregisterWSPunchConn removes the punch-map entry only if it still points at wsc.
func (s *Server) unregisterWSPunchConn(addr string, wsc *codec.WSConn) {
	if wsc == nil || addr == "" {
		return
	}
	key := normalizeAddrKey(addr)
	s.wsPunchConns.CompareAndDelete(key, wsc)
}

// forwardToWSInitiator delivers msg to a WebSocket initiator using the exact
// ip:port key first. Falls back to OnlyWSPeerAt only when exactly one WS peer
// shares that IP (legacy register-only sessions).
func (s *Server) forwardToWSInitiator(initiatorAddr string, msg *pb.RendezvousMessage) bool {
	// A caller secret goes only to the connection its request came on
	// (carriesSecret), never to one found by its address
	stripCallerSecret(msg)
	normAddr := normalizeAddrKey(initiatorAddr)
	if val, ok := s.wsPunchConns.Load(normAddr); ok {
		wsc, ok := val.(*codec.WSConn)
		if !ok || wsc == nil {
			s.wsPunchConns.Delete(normAddr)
			return false
		}
		if err := wsc.WriteMessage(msg); err != nil {
			if isNormalClose(err) || strings.Contains(err.Error(), "use of closed network connection") {
				s.wsPunchConns.Delete(normAddr)
				return false
			}
			log.Printf("[signal] WS punch forward write to %s: %v", initiatorAddr, err)
			return false
		}
		return true
	}

	ip := net.ParseIP(clientaddr.Host(normAddr))
	if ip == nil {
		return false
	}
	peerID, conn, found := s.peers.OnlyWSPeerAt(ip)
	if !found {
		return false
	}
	wsc, ok := conn.(*codec.WSConn)
	if !ok {
		return false
	}
	if err := wsc.WriteMessage(msg); err != nil {
		if isNormalClose(err) || strings.Contains(err.Error(), "use of closed network connection") {
			s.peers.UnbindWS(peerID, conn)
			return false
		}
		log.Printf("[signal] WS forward write to peer %s (addr=%s): %v", peerID, initiatorAddr, err)
		return false
	}
	return true
}

// serveNAT accepts TCP connections on the NAT test port (21115).
// Handles TestNatRequest and OnlineRequest.
func (s *Server) serveNAT() {
	defer s.wg.Done()

	config.ServeConns(s.ctx, s.natLn, "[signal] NAT", func(conn net.Conn) {
		host := clientaddr.Host(conn.RemoteAddr().String())
		if !s.natConns.acquire(host) {
			conn.Close()
			return
		}
		go func() {
			defer s.natConns.release(host)
			s.recoverMessagePanic("NAT", conn.RemoteAddr().String(), func() { s.handleNATConn(conn) })
		}()
	})
}

// handleNATConn handles a single NAT test / online query connection.
// Uses raw protobuf (no framing header) matching RustDesk's FramedStream/BytesCodec.
func (s *Server) handleNATConn(conn net.Conn) {
	defer conn.Close()

	msg, err := codec.ReadRawProto(conn, natReadTimeout())
	if err != nil {
		return
	}

	var resp *pb.RendezvousMessage

	switch {
	case msg.GetTestNatRequest() != nil:
		resp = s.handleTestNat(msg.GetTestNatRequest(), conn.RemoteAddr())
	case msg.GetOnlineRequest() != nil:
		resp = s.handleOnlineRequest(msg.GetOnlineRequest(), conn.RemoteAddr().String())
	default:
		log.Printf("[signal] NAT port: unexpected message type from %s", conn.RemoteAddr())
		return
	}

	if resp != nil {
		if err := codec.WriteRawProto(conn, resp); err != nil {
			log.Printf("[signal] NAT write to %s: %v", conn.RemoteAddr(), err)
		}
	}
}

// heartbeatCleaner periodically checks heartbeat status for all peers,
// transitions them through status tiers (ONLINE→DEGRADED→CRITICAL→OFFLINE),
// and removes peers that have fully expired.
func (s *Server) heartbeatCleaner() {
	defer s.wg.Done()

	ticker := time.NewTicker(config.HeartbeatCheck)
	defer ticker.Stop()

	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			s.pruneUDPSeen(time.Now())
			// Phase 1: Check heartbeats and transition status tiers
			degraded, critical := s.peers.CheckHeartbeats(config.HeartbeatExpected)

			// Update database for peers that transitioned to DEGRADED
			if len(degraded) > 0 {
				if err := s.db.BatchUpdatePeerStatus(degraded, "DEGRADED", "signal"); err != nil {
					log.Printf("[signal] Failed to mark %d peers degraded: %v", len(degraded), err)
				}
				for _, id := range degraded {
					log.Printf("[signal] Peer %s → DEGRADED (missed heartbeats)", id)
					s.eventBus.Publish(events.Event{
						Type: events.EventPeerDegraded,
						Data: map[string]string{"id": id},
					})
				}
			}

			// Update database for peers that transitioned to CRITICAL
			if len(critical) > 0 {
				if err := s.db.BatchUpdatePeerStatus(critical, "CRITICAL", "signal"); err != nil {
					log.Printf("[signal] Failed to mark %d peers critical: %v", len(critical), err)
				}
				for _, id := range critical {
					log.Printf("[signal] Peer %s → CRITICAL (about to go offline)", id)
					s.eventBus.Publish(events.Event{
						Type: events.EventPeerCritical,
						Data: map[string]string{"id": id},
					})
				}
			}

			// Phase 2: Remove fully expired peers (offline)
			s.markOffline(s.peers.CleanExpired(config.RegTimeout))
		}
	}
}

// markOffline records peers whose registration expired as offline, ends
// their connection sessions and announces it.
func (s *Server) markOffline(expired []string) {
	if len(expired) == 0 || s.db == nil {
		return
	}
	if err := s.db.MarkPeersOffline(expired, config.RegTimeout, "signal"); err != nil {
		log.Printf("[signal] Failed to mark %d peers offline: %v", len(expired), err)
	}
	// A device that went offline has no connection left; a direct one has
	// no relay whose close would have ended its session
	if _, err := s.db.EndPeerConnectionSessionsOfHosts(expired); err != nil {
		log.Printf("[signal] Failed to end the connection sessions of %d offline peers: %v", len(expired), err)
	}
	if s.eventBus != nil {
		for _, id := range expired {
			s.eventBus.Publish(events.Event{
				Type: events.EventPeerOffline,
				Data: map[string]string{"id": id},
			})
		}
	}
	log.Printf("[signal] Cleaned %d expired peers (→ OFFLINE)", len(expired))
}

// cleanupTCPPunchConns periodically evicts stale entries from tcpPunchConns.
// M2: Prevents memory exhaustion from abandoned TCP connections that the
// handler goroutine didn't clean up (e.g., stuck io.Read, goroutine leak).
// Also enforces a hard cap on total entries to mitigate DDoS.
func (s *Server) cleanupTCPPunchConns() {
	defer s.wg.Done()

	const (
		maxTTL     = 2 * time.Minute // per entry, since a registered device last answered (well beyond 30s read timeout)
		maxEntries = 10000           // hard cap on total pending connections
	)

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			now := time.Now()
			count := 0
			evicted := 0

			s.tcpPunchConns.Range(func(key, value any) bool {
				count++
				pc := value.(*tcpPunchConn)

				// Evict entries nobody was heard on for maxTTL
				if now.Sub(pc.lastSeen()) > maxTTL {
					s.tcpPunchConns.Delete(key)
					pc.conn.Close()
					evicted++
					return true
				}

				// If over capacity, evict oldest first (simple approach: evict all over TTL/2)
				if count > maxEntries && now.Sub(pc.lastSeen()) > maxTTL/2 {
					s.tcpPunchConns.Delete(key)
					pc.conn.Close()
					evicted++
				}

				return true
			})

			if evicted > 0 {
				log.Printf("[signal] TCP punch conns cleanup: evicted %d stale entries (remaining ~%d)", evicted, count-evicted)
			}

			// Also cleanup stale pendingRelayUUIDs (same TTL as punch conns)
			uuidEvicted := 0
			s.pendingRelayUUIDs.Range(func(key, value any) bool {
				pu := value.(*pendingUUID)
				if now.Sub(pu.createdAt) > maxTTL {
					s.pendingRelayUUIDs.Delete(key)
					if pu.uuid != "" {
						s.pendingRelayByUUID.Delete(pu.uuid)
					}
					if pu.advertisedAddr != "" {
						s.pendingRelayByAdvertised.Delete(
							pendingRelayAdvertisedKey(pu.targetID, pu.advertisedAddr),
						)
					}
					uuidEvicted++
				}
				return true
			})
			if uuidEvicted > 0 {
				log.Printf("[signal] Pending relay UUIDs cleanup: evicted %d stale entries", uuidEvicted)
			}

			s.maybeWarnSharedNATRelayDisabled()

			// Safety sweep for pendingPunches. Entries normally
			// self-remove when the fallback fires or is cancelled; this only
			// reclaims orphans left by abnormal shutdown paths.
			punchEvicted := 0
			s.pendingPunches.Range(func(key, value any) bool {
				pp := value.(*pendingPunch)
				if now.Sub(pp.createdAt) > maxTTL {
					if val, ok := s.pendingPunches.LoadAndDelete(key); ok {
						if stale, ok := val.(*pendingPunch); ok {
							stale.fired.Store(true)
							stale.timer.Stop()
						}
					}
					punchEvicted++
				}
				return true
			})
			if punchEvicted > 0 {
				log.Printf("[signal] Pending punches cleanup: evicted %d stale entries", punchEvicted)
			}
		}
	}
}

// sendUDP sends a protobuf message to a UDP address. Returns false when the
// UDP socket is unavailable or the write fails (tests often have a nil udpConn).
// In a cluster, an address that sends to another pod gets the message from
// that pod's socket, the only one its NAT lets through.
func (s *Server) sendUDP(msg *pb.RendezvousMessage, addr *net.UDPAddr) bool {
	if s != nil && msg != nil && addr != nil {
		s.countRendezvousFailure(msg)
		if pod := s.remoteUDPOwner(addr); pod != "" {
			return s.call(pod, "signal.send-udp", remoteMsg{Addr: addr.String(), Msg: marshalMsg(msg)})
		}
	}
	return s.sendUDPLocal(msg, addr)
}

// sendUDPLocal is sendUDP from this pod's socket.
func (s *Server) sendUDPLocal(msg *pb.RendezvousMessage, addr *net.UDPAddr) bool {
	if s == nil || msg == nil || addr == nil {
		return false
	}
	// A caller secret never goes over UDP, nor through a relay node
	stripCallerSecret(msg)
	data, ok := marshalForUDP(msg)
	if !ok {
		return false
	}
	// A computer behind a relay node gets its answers through the node
	if handled, ok := s.sendForwardedUDP(data, addr); handled {
		return ok
	}
	if s.udpConn == nil {
		return false
	}
	if _, err := s.udpConn.WriteToUDP(data, addr); err != nil {
		log.Printf("[signal] UDP send to %s: %v", addr, err)
		return false
	}
	return true
}

// pendingRelayKey isolates a target's relay session by the initiator endpoint.
// RustDesk's socket_addr is the only stable correlation field available from
// old clients that omit the UUID in RelayResponse.
func pendingRelayKey(targetID string, initiatorAddr *net.UDPAddr) string {
	if initiatorAddr == nil {
		return targetID + "\x00"
	}
	return targetID + "\x00" + normalizeAddrKey(initiatorAddr.String())
}

func pendingRelayAdvertisedKey(targetID, advertisedAddr string) string {
	return targetID + "\x00" + normalizeAddrKey(advertisedAddr)
}

// storePendingUUID stores relay session correlation for later RelayResponse
// forwarding. uuid may be empty when PunchHole has not minted a relay
// ticket yet; initiatorID should still be recorded so the reverse path does
// not resolve via FindByIP on shared NAT.
func (s *Server) storePendingUUID(targetID string, initiatorAddr *net.UDPAddr, uuid, initiatorID string) {
	s.storePendingRelay(targetID, initiatorAddr, initiatorAddr, uuid, initiatorID)
}

// storePendingRelay stores both addresses involved in a relay session.
// correlationAddr identifies the live TCP/WS connection inside the server;
// advertisedAddr is the endpoint encoded into RequestRelay.socket_addr and
// therefore visible to the target client. They are normally identical for
// native UDP/TCP clients, but differ for WSS sessions behind a proxy.
func (s *Server) storePendingRelay(targetID string, correlationAddr, advertisedAddr *net.UDPAddr, uuid, initiatorID string) {
	s.storePendingRelayFor(targetID, correlationAddr, advertisedAddr, uuid, initiatorID, 0, "", nil)
}

// storePendingRelayFor is storePendingRelay for a punch request with the
// console account behind it, the console session its proof named and the
// connection it came on (nil for UDP or a WebSocket without the key exchange).
func (s *Server) storePendingRelayFor(targetID string, correlationAddr, advertisedAddr *net.UDPAddr, uuid, initiatorID string, account int64, consoleSession string, from *tcpPunchConn) {
	if targetID == "" && uuid == "" {
		return
	}
	key := pendingRelayKey(targetID, correlationAddr)
	entry := &pendingUUID{
		uuid:           uuid,
		targetID:       targetID,
		initiatorID:    initiatorID,
		createdAt:      time.Now(),
		account:        account,
		consoleSession: consoleSession,
	}
	if from.carriesSecret() {
		entry.secretConn = from
	}
	if correlationAddr != nil {
		entry.correlationAddr = normalizeAddrKey(correlationAddr.String())
	}
	if advertisedAddr != nil {
		entry.advertisedAddr = normalizeAddrKey(advertisedAddr.String())
	}
	// Merge with an existing entry for the same endpoint so a later UUID
	// fill-in does not wipe initiator identity (or vice versa).
	if prev, ok := s.pendingRelayUUIDs.Load(key); ok {
		if old, ok := prev.(*pendingUUID); ok && old != nil {
			if entry.uuid == "" {
				entry.uuid = old.uuid
			}
			if entry.initiatorID == "" {
				entry.initiatorID = old.initiatorID
			}
			if entry.advertisedAddr == "" {
				entry.advertisedAddr = old.advertisedAddr
			}
			if entry.initiatorID == old.initiatorID {
				entry.attempt.Store(old.attempt.Load())
			}
			if old.uuid != "" && old.uuid != entry.uuid {
				s.pendingRelayByUUID.Delete(old.uuid)
			}
			if old.advertisedAddr != "" && old.advertisedAddr != entry.advertisedAddr {
				s.pendingRelayByAdvertised.Delete(
					pendingRelayAdvertisedKey(old.targetID, old.advertisedAddr),
				)
			}
		}
	}
	s.pendingRelayUUIDs.Store(key, entry)
	if entry.uuid != "" {
		s.pendingRelayByUUID.Store(entry.uuid, entry)
	}
	if entry.advertisedAddr != "" {
		s.pendingRelayByAdvertised.Store(
			pendingRelayAdvertisedKey(entry.targetID, entry.advertisedAddr),
			entry,
		)
	}
	// The target's RelayResponse can reach another pod
	s.sharePending(key, entry)
}

// getPendingRelay returns the pending session for target + initiator endpoint.
func (s *Server) getPendingRelay(targetID string, initiatorAddr *net.UDPAddr) *pendingUUID {
	key := pendingRelayKey(targetID, initiatorAddr)
	if val, ok := s.pendingRelayUUIDs.Load(key); ok {
		if pu, ok := val.(*pendingUUID); ok {
			return pu
		}
	}
	return s.sharedPendingAt("sig:pend:" + key)
}

// getPendingRelayByAdvertised looks up a legacy relay response using the
// address that the target echoed from RequestRelay.socket_addr.
func (s *Server) getPendingRelayByAdvertised(targetID string, advertisedAddr *net.UDPAddr) *pendingUUID {
	if advertisedAddr == nil {
		return nil
	}
	if targetID != "" {
		key := pendingRelayAdvertisedKey(targetID, advertisedAddr.String())
		if val, ok := s.pendingRelayByAdvertised.Load(key); ok {
			if pu, ok := val.(*pendingUUID); ok {
				return pu
			}
		}
		return s.sharedPendingAt("sig:penda:" + key)
	}

	want := normalizeAddrKey(advertisedAddr.String())
	var found *pendingUUID
	s.pendingRelayByAdvertised.Range(func(_, value any) bool {
		pu, ok := value.(*pendingUUID)
		if !ok || pu == nil || pu.advertisedAddr != want {
			return true
		}
		found = pu
		return false
	})
	return found
}

// getPendingUUID retrieves the pending UUID for a target device (without removing it).
// The UUID remains available for subsequent retry attempts; cleanup happens via ticker.
// Returns empty string if no pending UUID exists for this target and initiator.
func (s *Server) getPendingUUID(targetID string, initiatorAddr *net.UDPAddr) string {
	if pu := s.getPendingRelay(targetID, initiatorAddr); pu != nil {
		return pu.uuid
	}
	return ""
}

// getPendingRelayByUUID looks up a pending session by relay UUID.
func (s *Server) getPendingRelayByUUID(uuid string) *pendingUUID {
	if uuid == "" {
		return nil
	}
	if val, ok := s.pendingRelayByUUID.Load(uuid); ok {
		if pu, ok := val.(*pendingUUID); ok {
			return pu
		}
	}
	return s.sharedPendingAt("sig:pendu:" + uuid)
}

// maybeWarnSharedNATRelayDisabled logs when SAME_NAT_RELAY is off and several
// live peers share one public IP — a silent failure mode for office NATs.
func (s *Server) maybeWarnSharedNATRelayDisabled() {
	if s == nil || s.cfg == nil || s.cfg.ConnectionSettings().SameNATRelay || s.peers == nil {
		return
	}
	const minInterval = 10 * time.Minute
	now := time.Now().UnixNano()
	if last := s.lastSharedNATWarnUnixNano.Load(); last != 0 && time.Duration(now-last) < minInterval {
		return
	}
	counts := make(map[string]int)
	s.peers.ForEach(func(e *peer.Entry) {
		if e == nil || e.IsExpired(config.RegTimeout) {
			return
		}
		var ip string
		if e.UDPAddr != nil && e.UDPAddr.IP != nil {
			ip = e.UDPAddr.IP.String()
		} else {
			ip = clientaddr.Host(e.IP)
		}
		if ip != "" {
			counts[ip]++
		}
	})
	for ip, n := range counts {
		if n < 2 {
			continue
		}
		last := s.lastSharedNATWarnUnixNano.Load()
		if last != 0 && time.Duration(now-last) < minInterval {
			return
		}
		if !s.lastSharedNATWarnUnixNano.CompareAndSwap(last, now) {
			return
		}
		log.Printf("[signal] WARNING: SAME_NAT_RELAY is disabled but %d live peers share public IP %s — same-site sessions often fail without hairpin NAT. Enable SAME_NAT_RELAY=Y or -same-nat-relay", n, ip)
		return
	}
}

// schedulePunchFallback registers a delayed P2P-first fallback for an
// initiator. After the configured grace period, fallback() runs
// unless cancelPunchFallback is called first (i.e. the target completed hole
// punching and the genuine PunchHoleResponse was delivered). Any pre-existing
// pending punch for the same initiator is replaced.
func (s *Server) schedulePunchFallback(initiatorKey string, fallback func()) {
	delay := time.Duration(s.cfg.ConnectionSettings().P2PFallbackMs) * time.Millisecond
	if delay <= 0 {
		delay = 2 * time.Second
	}
	pp := &pendingPunch{createdAt: time.Now()}
	pp.timer = time.AfterFunc(delay, func() {
		if pp.fired.Swap(true) {
			return
		}
		s.pendingPunches.Delete(initiatorKey)
		fallback()
	})
	if old, loaded := s.pendingPunches.Swap(initiatorKey, pp); loaded {
		if op, ok := old.(*pendingPunch); ok {
			op.fired.Store(true)
			op.timer.Stop()
		}
	}
	s.notePunch(initiatorKey, delay+5*time.Second)
}

// cancelPunchFallback cancels a scheduled P2P-first fallback for an initiator.
// Returns true if the fallback was cancelled before it could fire. In a
// cluster the timer can be on the pod the initiator asked.
func (s *Server) cancelPunchFallback(initiatorKey string) bool {
	if s.cancelLocalPunchFallback(initiatorKey) {
		return true
	}
	if pod := s.ownerOf("sig:punch:" + initiatorKey); pod != "" {
		return s.call(pod, "signal.cancel-punch", remoteMsg{Key: initiatorKey})
	}
	return false
}

// cancelLocalPunchFallback is cancelPunchFallback on this pod's timers.
func (s *Server) cancelLocalPunchFallback(initiatorKey string) bool {
	val, ok := s.pendingPunches.LoadAndDelete(initiatorKey)
	if !ok {
		return false
	}
	pp, ok := val.(*pendingPunch)
	if !ok {
		return false
	}
	if pp.fired.Swap(true) {
		return false // already fired
	}
	pp.timer.Stop()
	return true
}

// isNormalClose returns true if the error represents a normal connection close
// (EOF, timeout, or connection reset by peer). These are expected during
// TCP connection lifecycle and should not be logged as errors.
func isNormalClose(err error) bool {
	if err == nil {
		return false
	}
	if err == io.EOF {
		return true
	}
	s := err.Error()
	return strings.Contains(s, "EOF") ||
		strings.Contains(s, "timeout") ||
		strings.Contains(s, "use of closed network connection") ||
		strings.Contains(s, "connection reset by peer") ||
		strings.Contains(s, "broken pipe") ||
		strings.Contains(s, "connection refused")
}
