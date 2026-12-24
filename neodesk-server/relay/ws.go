package relay

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/neodeskapp/neodesk/neodesk-server/codec"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// MaxWSRelayMessage is the max WebSocket binary message size for relay data.
// Matches the MaxPeerFrameSize of RustDesk and the Companion (16 MiB).
const MaxWSRelayMessage = 16 * 1024 * 1024

// wsFirstReadNs bounds the wait for a WebSocket client's first message
// (RequestRelay or HealthCheck), in nanoseconds; tests shorten it.
var wsFirstReadNs = int64(config.WSConnTimeout)

func wsFirstReadTimeout() time.Duration {
	return time.Duration(atomic.LoadInt64(&wsFirstReadNs))
}

// newWSServer is the WebSocket relay listener (e.g., port 21119), with the
// TLS config when TLS is enabled for the relay server (WSS). RustDesk
// WebSocket Mode clients use it for relay traffic over WSS. Start builds it
// before serveWS runs, so Stop always finds it.
func (s *Server) newWSServer(tlsCfg *tls.Config) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleWSRelayUpgrade)
	return &http.Server{
		Addr:              config.ListenAddr(s.cfg.WSRelayPort()),
		Handler:           mux,
		ReadHeaderTimeout: config.WSConnTimeout,
		WriteTimeout:      0, // No write timeout for relay pipe
		TLSConfig:         tlsCfg,
		BaseContext: func(l net.Listener) context.Context {
			return s.ctx
		},
	}
}

// serveWS serves the WebSocket relay listener until Stop shuts it down.
func (s *Server) serveWS() {
	defer s.wg.Done()

	addr := s.wsHTTP.Addr
	if s.wsHTTP.TLSConfig != nil {
		log.Printf("[relay] WSS listening on %s (TLS enabled)", addr)
		if err := s.wsHTTP.ListenAndServeTLS("", ""); err != nil && err != http.ErrServerClosed {
			log.Printf("[relay] WSS server error: %v", err)
		}
	} else {
		if len(s.cfg.GetAllowedWSOrigins()) == 0 {
			log.Printf("[relay] DEBUG: WS origin allowlist not configured: only localhost browser origins are accepted")
		}
		log.Printf("[relay] WS listening on %s", addr)
		if err := s.wsHTTP.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Printf("[relay] WS server error: %v", err)
		}
	}
}

// WSHandler is what the WebSocket port serves, for the console's port, which
// takes the clients behind a proxy too.
func (s *Server) WSHandler() http.Handler { return http.HandlerFunc(s.handleWSRelayUpgrade) }

// handleWSRelayUpgrade upgrades to WebSocket and handles relay pairing.
// After upgrade, the first binary frame must be a RequestRelay (with UUID).
// The raw *websocket.Conn is kept for message-boundary-preserving relay.
func (s *Server) handleWSRelayUpgrade(w http.ResponseWriter, r *http.Request) {
	// Behind a trusted proxy each client counts on its own, not the proxy
	// for all of them
	remoteAddr := wsEffectiveRemoteAddr(r, s.cfg)
	ip, _, _ := net.SplitHostPort(remoteAddr)
	if ip == "" {
		ip = remoteAddr
	}
	slot, ok := s.takeSlot(ip)
	if !ok {
		http.Error(w, "too many connections", http.StatusServiceUnavailable)
		return
	}
	defer slot.release()

	opts := &websocket.AcceptOptions{}

	// Secure-by-default origin validation:
	// - if WS_ALLOWED_ORIGINS is set, use the explicit allowlist
	// - otherwise, only allow browser origins from localhost/127.0.0.1
	// - non-browser/native clients without Origin are still accepted
	allowed := s.cfg.GetAllowedWSOrigins()
	if len(allowed) > 0 {
		opts.OriginPatterns = allowed
	} else if origin := r.Header.Get("Origin"); origin != "" && !isLoopbackOrigin(origin) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
		return
	}

	ws, err := websocket.Accept(w, r, opts)
	if err != nil {
		log.Printf("[relay] WS upgrade error: %v", err)
		return
	}

	// Cap message size for video frames (H.265 IDR can exceed the old 8 MiB limit).
	ws.SetReadLimit(MaxWSRelayMessage)

	wsc := codec.NewWSConn(ws, s.ctx, remoteAddr)

	// Read the first message — must be RequestRelay or HealthCheck. It must
	// come within wsFirstReadTimeout; after it the raw WebSocket is piped.
	wsc.SetReadTimeout(wsFirstReadTimeout())
	msg, err := wsc.ReadMessage()
	if err != nil {
		log.Printf("[relay] WS ReadMessage failed from %s: %v", remoteAddr, err)
		wsc.Close()
		return
	}

	// Handle health check
	if hc := msg.GetHc(); hc != nil {
		resp := &pb.RendezvousMessage{
			Union: &pb.RendezvousMessage_Hc{
				Hc: &pb.HealthCheck{Token: hc.Token},
			},
		}
		if err := wsc.WriteMessage(resp); err != nil {
			log.Printf("[relay] WS health check response failed to %s: %v", remoteAddr, err)
		}
		wsc.Close()
		return
	}

	rr := msg.GetRequestRelay()
	if rr == nil || rr.Uuid == "" {
		log.Printf("[relay] WS missing or empty UUID from %s (rejecting)", remoteAddr)
		wsc.Close()
		return
	}

	if s.relayKeyRefused(rr, remoteAddr) {
		wsc.Close()
		return
	}

	uuid := rr.Uuid
	if s.meet != nil && uuid != "" {
		if !s.awaitTicket(uuid, remoteAddr) {
			log.Printf("[relay] WS unauthorized relay UUID from %s (rejecting)", remoteAddr)
			s.reportRefusal(remoteAddr, "unknown_session")
			wsc.Close()
			return
		}
		if pod := s.meetingPod(uuid); pod != "" {
			if !s.approveSlot(slot) || !s.forwardWSLeg(ws, uuid, remoteAddr, pod) {
				wsc.Close()
			}
			return
		}
	}
	if !s.claimRelayUUID(uuid, remoteAddr) {
		log.Printf("[relay] WS unauthorized relay UUID from %s (rejecting)", remoteAddr)
		s.reportRefusal(remoteAddr, "unknown_session")
		wsc.Close()
		return
	}
	if !s.approveSlot(slot) {
		s.dropClaimed(uuid)
		wsc.Close()
		return
	}
	log.Printf("[relay] WS connection from %s for UUID %s", remoteAddr, relayUUIDLogID(uuid))

	// Keep the raw WebSocket for message-preserving bidirectional copy.
	// Do NOT wrap with websocket.NetConn + io.Copy: NetConn.Write creates a new
	// WS message per Write, and io.Copy's ~32 KiB buffer splits large encrypted
	// video frames — clients then fail with decryption error.
	s.pairIncomingConn(&pendingConn{
		ws:          ws,
		remote:      remoteAddr,
		transport:   relayTransportWS,
		created:     timeNow(),
		done:        make(chan struct{}),
		keyless:     !s.keyCheck.Matches(rr.GetLicenceKey()),
		namesTarget: rr.GetId() != "",
	}, uuid)
}

// wsEffectiveRemoteAddr returns the client address for WS relay registration.
// Behind a trusted proxy (TRUST_PROXY and TRUSTED_PROXIES) it is the
// forwarded entry the API's rule picks (config's ForwardedClient), with the
// socket's port when the entry has none; the socket's address otherwise.
func wsEffectiveRemoteAddr(r *http.Request, cfg *config.Config) string {
	if r == nil {
		return ""
	}
	fwd := cfg.ForwardedClient(r)
	if fwd == "" {
		return r.RemoteAddr
	}
	return joinForwardedClientAddr(fwd, r.RemoteAddr)
}

// joinForwardedClientAddr builds a host:port session key from a forwarded
// client address and the direct RemoteAddr (used for the port when the
// forwarded value is IP-only). Non-IP hostnames and port 0 are rejected.
func joinForwardedClientAddr(fwd, remoteAddr string) string {
	if host, port, err := net.SplitHostPort(fwd); err == nil {
		if port == "" || port == "0" {
			return remoteAddr
		}
		ip := net.ParseIP(host)
		if ip == nil {
			return remoteAddr
		}
		return net.JoinHostPort(ip.String(), port)
	}
	// Bracketed IPv6 without port: "[2001:db8::1]"
	if len(fwd) >= 2 && fwd[0] == '[' && fwd[len(fwd)-1] == ']' {
		fwd = fwd[1 : len(fwd)-1]
	}
	if ip := net.ParseIP(fwd); ip != nil {
		_, port, err := net.SplitHostPort(remoteAddr)
		if err != nil || port == "" || port == "0" {
			return remoteAddr
		}
		return net.JoinHostPort(ip.String(), port)
	}
	return remoteAddr
}

func isLoopbackOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := u.Hostname()
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// startWSRelay runs a message-boundary-preserving bidirectional pipe between
// two WebSocket relay peers.
func (s *Server) startWSRelay(ws1, ws2 *websocket.Conn, addr1, addr2, uuid string) {
	if s.sessionLimiter != nil {
		ips := make([]string, 0, 2)
		for _, addr := range []string{addr1, addr2} {
			ip, _, err := net.SplitHostPort(addr)
			if err != nil {
				ip = addr
			}
			if !s.sessionLimiter.Acquire(ip) {
				log.Printf("[relay] Active session limit exceeded for %s (UUID %s)", ip, relayUUIDLogID(uuid))
				_ = ws1.Close(websocket.StatusNormalClosure, "")
				_ = ws2.Close(websocket.StatusNormalClosure, "")
				return
			}
			ips = append(ips, ip)
		}
		defer func() {
			for _, ip := range ips {
				s.sessionLimiter.Release(ip)
			}
		}()
	}

	s.ActiveSessions.Add(1)
	s.TotalRelayed.Add(1)

	log.Printf("[relay] Pair established: %s <-> %s (UUID: %s, transport=ws)",
		addr1, addr2, relayUUIDLogID(uuid))

	s.reportStarted(uuid)

	// Register bandwidth sessions (same accounting as TCP WrapReader x2).
	var pace1, pace2 io.Writer
	if s.bwLimiter != nil {
		_ = s.bwLimiter.WrapReader(bytes.NewReader(nil))
		_ = s.bwLimiter.WrapReader(bytes.NewReader(nil))
		pace1 = s.bwLimiter.WrapWriter(io.Discard)
		pace2 = s.bwLimiter.WrapWriter(io.Discard)
	}
	// from1 counts what ws1 sends, from2 what ws2 sends
	from1, from2 := s.meters(pace1, pace2)

	idle := config.RelayIdleTimeout
	done := make(chan struct{})
	var once sync.Once

	go func() {
		copyWSMessages(s.ctx, ws1, ws2, from2, idle)
		once.Do(func() { close(done) })
	}()
	go func() {
		copyWSMessages(s.ctx, ws2, ws1, from1, idle)
		once.Do(func() { close(done) })
	}()

	<-done

	s.reportEnded(uuid, from1, from2)

	_ = ws1.Close(websocket.StatusNormalClosure, "")
	_ = ws2.Close(websocket.StatusNormalClosure, "")

	if s.bwLimiter != nil {
		s.bwLimiter.SessionDone()
		s.bwLimiter.SessionDone()
	}

	s.ActiveSessions.Add(-1)
	log.Printf("[relay] Session ended: UUID %s (active: %d)", relayUUIDLogID(uuid), s.ActiveSessions.Load())
}

// copyWSMessages forwards complete WebSocket messages from src to dst.
// Each Read payload is written as a single Write so large encrypted frames
// (video) are not split across message boundaries.
func copyWSMessages(ctx context.Context, dst, src *websocket.Conn, pace io.Writer, idle time.Duration) {
	for {
		readCtx, cancel := context.WithTimeout(ctx, idle)
		typ, data, err := src.Read(readCtx)
		cancel()
		if err != nil {
			return
		}
		if pace != nil && len(data) > 0 {
			_, _ = pace.Write(data)
		}
		writeCtx, cancel := context.WithTimeout(ctx, idle)
		err = dst.Write(writeCtx, typ, data)
		cancel()
		if err != nil {
			return
		}
	}
}

// NOTE: confirmRelay was removed — the RustDesk client does not expect
// a RelayResponse from the relay server. Sending one breaks the E2E
// encryption handshake (see startRelay comment in server.go).
