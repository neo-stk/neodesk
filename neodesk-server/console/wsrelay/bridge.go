package wsrelay

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ws"
	pb "github.com/neodeskapp/neodesk/neodesk-server/proto"
)

// bridge is one browser socket and its TCP connection.
type bridge struct {
	s                *Service
	conn             *ws.Conn
	label            string
	target           string
	ip               string
	messageTransport bool
	guest            *guestGrant
	// account is the signed-in account, nil for a guest.
	account *account
	// https is whether the browser's upgrade came over HTTPS.
	https bool
	// background is the context of calls to the API server: they run to
	// their end like the old service's, also when the bridge ends first.
	background context.Context
	cancel     context.CancelFunc
	unregister func()
	// featuresOff are the client features the account behind the bridge
	// (user) could not use when it opened.
	featuresOff []string

	// Used by the socket's reader only. frames reads the rendezvous frames.
	frames         *frameDecoder
	relayBuffer    []byte
	relayValidated bool
	consumed       bool

	// Used by the TCP reader only.
	tcpDecoder *frameDecoder

	// dialed is closed when the dial has an answer, connected when the
	// connection is up, done when the bridge has ended.
	dialed    chan struct{}
	connected chan struct{}
	done      chan struct{}
	writes    *outQueue
	wg        sync.WaitGroup

	mu             sync.Mutex
	cleaned        bool
	openedReported bool
	openedAt       int64
	idle           ws.Timer
	revalidation   ws.Timer
	tcp            net.Conn
}

// bridge counts the socket against its address's limit and passes bytes
// between it and a new TCP connection to target until either side ends,
// nothing passes for IdleTimeout, or a guest or scope check ends it. It
// returns when everything the bridge started has ended.
func (s *Service) bridge(conn *ws.Conn, ip, label, target string, messageTransport bool, guest *guestGrant, signedIn *account, https bool) {
	s.mu.Lock()
	if s.perIP.Count(ip) >= MaxConnectionsPerIP {
		s.mu.Unlock()
		logf("WARN: WS proxy [%s]: Connection limit reached for %s", label, ip)
		conn.Close(1008, "Too many connections")
		_ = conn.Discard()
		return
	}
	s.perIP.Add(ip)
	s.mu.Unlock()

	ctx, cancel := context.WithCancel(conn.Context())
	b := &bridge{
		s: s, conn: conn, label: label, target: target, ip: ip,
		messageTransport: messageTransport, guest: guest, account: signedIn, https: https,
		background: context.WithoutCancel(conn.Context()), cancel: cancel,
		unregister: func() {},
		dialed:     make(chan struct{}), connected: make(chan struct{}), done: make(chan struct{}),
		writes: newOutQueue(),
	}
	if messageTransport {
		b.tcpDecoder = &frameDecoder{}
	}
	// A failed lookup leaves none noted: the next check then ends the
	// bridge unless the account has every feature
	b.featuresOff, _ = s.featuresOffOf(ctx, b.user())
	if label == "rendezvous" {
		b.frames = &frameDecoder{}
	}
	if guest != nil && guest.token != "" && guest.peerID != "" {
		s.registerGrant(guest, b)
	}
	b.wg.Add(2)
	go b.dialAndRead(ctx)
	go b.writeTCP()
	if guest != nil && guest.token != "" && guest.peerID != "" {
		// The first check goes out once the dial has an answer, as the old
		// service's did in practice: its connection to the server on the
		// same machine was up before the API server answered.
		b.wg.Add(1)
		go func() {
			defer b.wg.Done()
			select {
			case <-b.dialed:
			case <-b.done:
				return
			}
			b.revalidate()
		}()
	}
	if signedIn != nil {
		b.wg.Add(1)
		go b.watchSession()
	}
	b.readSocket()
	cancel()
	b.wg.Wait()
}

// readSocket hands every message of the browser to onMessage until the
// socket ends.
func (b *bridge) readSocket() {
	for {
		_, data, err := b.conn.Read()
		if err != nil {
			if ws.ProtocolError(err) {
				logf("ERROR: WS proxy [%s]: WebSocket error: %s", b.label, err.Error())
				b.cleanup("ws-error", err.Error())
			} else {
				b.cleanup("ws-close", "")
			}
			return
		}
		b.onMessage(data)
	}
}

func (b *bridge) isCleaned() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.cleaned
}

func (b *bridge) nowMillis() int64 { return b.s.clock.Now().UnixMilli() }

// onMessage passes one message of the browser to the server, after the
// target checks of a guest or of an account with a device scope (see
// readTargets). A guest's first request uses up one use of the link.
func (b *bridge) onMessage(data []byte) {
	b.resetIdle()
	if b.isCleaned() {
		return
	}
	opening := false
	if b.guest != nil || b.account.readsOn(b.label) {
		send, pass, opens := b.readTargets(data)
		if !pass {
			return
		}
		data, opening = send, opens
	}
	if b.guest != nil && opening && !b.consumed {
		if err := b.s.consume(b.background, b.guest); err != nil {
			logf("WARN: WS proxy [%s]: guest session rejected: %s", b.label, err.Error())
			b.cleanup("guest-use-rejected", "")
			return
		}
		if b.isCleaned() {
			return
		}
		b.consumed = true
		now := b.nowMillis()
		b.mu.Lock()
		b.openedAt = now
		first := !b.openedReported
		b.openedReported = true
		b.mu.Unlock()
		if first {
			b.report("opened", "", now)
		}
	}
	payload := data
	if b.messageTransport {
		framed, err := EncodeRelayFrame(data)
		if err != nil {
			logf("ERROR: WS proxy [%s]: invalid relay WS frame: %s", b.label, err.Error())
			b.cleanup("invalid-ws-frame", err.Error())
			return
		}
		payload = framed
	}
	b.writes.push(payload)
}

// readTargets runs the target checks on a message of a guest or of an
// account with a device scope. On /ws/rendezvous every frame must be a
// rendezvous message the web client sends (see rendezvousMessage.WebClient)
// whose request (punch_hole_request, else request_relay) names a device
// the link or the scope holds, or none. On
// /ws/relay the first bytes must decode to a relay request (firstRequest):
// for a guest one for the link's device, for an account one for a device
// of its scope. They are held until they decode and then go on together,
// as one message; later bytes are not read. send is what goes on to the server when pass is true
// (false: the bytes wait for more, or the bridge ended); opening says it
// holds a request that opens a connection.
func (b *bridge) readTargets(data []byte) (send []byte, pass, opening bool) {
	if b.label == "rendezvous" {
		frames, err := b.frames.feed(data)
		if err != nil {
			logf("ERROR: WS proxy [%s]: invalid relay WS frame: %s", b.label, err.Error())
			b.cleanup("invalid-ws-frame", err.Error())
			return nil, false, false
		}
		for _, payload := range frames {
			msg, err := decodeRendezvous(payload)
			if err != nil || !msg.WebClient {
				b.targetMismatch("")
				return nil, false, false
			}
			if why := b.targetRefused(msg); why != "" {
				if b.guest == nil {
					b.tellRefusal(msg, why)
				}
				b.targetMismatch("")
				return nil, false, false
			}
			if msg.PunchHoleRequest != nil || msg.RequestRelay != nil {
				opening = true
			}
		}
		return data, true, opening
	}
	if b.relayValidated {
		return data, true, false
	}
	if len(b.relayBuffer)+len(data) > guestRelayBuffer {
		b.cleanup("guest-invalid-relay-frame", "")
		return nil, false, false
	}
	b.relayBuffer = append(b.relayBuffer, data...)
	msg, whole := b.firstRequest()
	if !whole {
		return nil, false, false
	}
	allowed := false
	switch {
	case msg == nil || msg.RequestRelay == nil:
	case b.guest != nil:
		allowed = msg.RequestRelay.ID == b.guest.peerID
	case b.s.inScope(b.conn.Context(), b.account, msg.RequestRelay.ID):
		allowed = true
		b.account.addTarget(msg.RequestRelay.ID)
	}
	if !allowed {
		b.targetMismatch("relay ")
		return nil, false, false
	}
	b.relayValidated = true
	send, b.relayBuffer = b.relayBuffer, nil
	return send, true, true
}

// firstRequest reads the held bytes of /ws/relay as the relay will: with
// ?transport=message they are one message, which the bridge puts into a
// frame, otherwise a stream whose first frame is the message. whole is
// false while they need more; msg is nil for a first frame that is no
// rendezvous message.
func (b *bridge) firstRequest() (msg *rendezvousMessage, whole bool) {
	if b.messageTransport {
		msg, err := decodeRendezvous(b.relayBuffer)
		return msg, err == nil
	}
	frames, err := (&frameDecoder{}).feed(b.relayBuffer)
	if err != nil {
		return nil, true
	}
	if len(frames) == 0 {
		return nil, false
	}
	if msg, err = decodeRendezvous(frames[0]); err != nil {
		return nil, true
	}
	return msg, true
}

// What the bridge answers to a request it refuses. The page words them by
// web-ui/src/lib/remote/server-refusals.json.
const (
	refuseNotAuthorized = "Not authorized"
	refuseFilesOff      = "File transfer is turned off for your account on this server"
	refuseFiles         = "Your account opens the files of this computer only as its shell account"
)

// tellRefusal answers a refused request as the signal server would, so the
// page can say why before the socket closes.
func (b *bridge) tellRefusal(msg *rendezvousMessage, why string) {
	answer := &pb.RendezvousMessage{Union: &pb.RendezvousMessage_RelayResponse{RelayResponse: &pb.RelayResponse{RefuseReason: why}}}
	if msg.PunchHoleRequest != nil {
		answer.Union = &pb.RendezvousMessage_PunchHoleResponse{PunchHoleResponse: &pb.PunchHoleResponse{OtherFailure: why}}
	}
	data, err := proto.Marshal(answer)
	if err == nil {
		data, err = EncodeRelayFrame(data)
	}
	if err == nil {
		b.conn.Send(true, data)
	}
}

// targetRefused is why a rendezvous message's request doesn't go on: it
// names a device the guest's link or the account's scope doesn't hold, or
// opens a kind of session it may not. "" passes, also a message without a
// request.
func (b *bridge) targetRefused(msg *rendezvousMessage) string {
	if b.guest != nil {
		if !guestTargetMatches(msg, b.guest.peerID) {
			return refuseNotAuthorized
		}
		return ""
	}
	req := msg.PunchHoleRequest
	if req == nil {
		req = msg.RequestRelay
	}
	if req == nil {
		return ""
	}
	if b.account.limited && !b.s.inScope(b.conn.Context(), b.account, req.ID) {
		return refuseNotAuthorized
	}
	if why := b.mayOpen(req); why != "" {
		return why
	}
	b.account.addTarget(req.ID)
	return ""
}

// targetMismatch ends the bridge on a request for a device the link or
// the scope does not hold.
func (b *bridge) targetMismatch(kind string) {
	if b.guest != nil {
		logf("WARN: WS proxy [%s]: guest %starget mismatch for grant %s", b.label, kind, grantLabel(b.guest))
		b.cleanup("guest-target-mismatch", "")
		return
	}
	logf("WARN: WS proxy [%s]: %srequest for a device or a kind of session user %d may not open", b.label, kind, b.account.userID)
	b.cleanup("scope-mismatch", "")
}

// grantLabel names a link in a log line: its id, or "unknown".
func grantLabel(g *guestGrant) string {
	if v := g.id(); goapi.Truthy(v) {
		if text, ok := v.(string); ok {
			return text
		}
	}
	return "unknown"
}

// dialAndRead opens the TCP connection, then passes what the server sends
// to the browser: as it comes, or with ?transport=message one message per
// RustDesk frame without its header. A connection to the signal server
// gets the panel proof first, before any message of the browser: the one
// of the bridge's account, for a guest the one of the account that made
// the link, so its client features hold the guest's session as well, and
// a guest's without an account for a link that names none. The proof says
// whether the browser came over HTTPS, which a caller secret needs, and the
// browser's address as the console read it, which the sessions record as
// the operator's.
func (b *bridge) dialAndRead(ctx context.Context) {
	defer b.wg.Done()
	tcp, err := b.s.opts.Dial(ctx, "tcp", b.target)
	if err == nil && b.label == "rendezvous" && b.s.opts.SignalProof != nil {
		var consoleSession string
		if b.account != nil {
			consoleSession = b.account.session
		}
		if proof := b.s.opts.SignalProof(b.user(), consoleSession, b.https, b.ip); len(proof) > 0 {
			if _, err = tcp.Write(proof); err != nil {
				_ = tcp.Close()
			}
		}
	}
	if err != nil {
		if !b.isCleaned() {
			logf("ERROR: WS proxy [%s]: TCP error (%s): %s", b.label, b.target, err.Error())
			b.cleanup("tcp-error", err.Error())
		}
		close(b.dialed)
		return
	}
	b.mu.Lock()
	if b.cleaned {
		b.mu.Unlock()
		_ = tcp.Close()
		close(b.dialed)
		return
	}
	b.tcp = tcp
	b.resetIdleLocked()
	close(b.connected)
	b.mu.Unlock()
	close(b.dialed)

	buf := make([]byte, 64<<10)
	for {
		n, err := tcp.Read(buf)
		if n > 0 && !b.fromServer(append([]byte{}, buf[:n]...)) {
			return
		}
		if err != nil {
			switch {
			case b.isCleaned():
			case errors.Is(err, io.EOF):
				b.cleanup("tcp-close", "")
			default:
				logf("ERROR: WS proxy [%s]: TCP error (%s): %s", b.label, b.target, err.Error())
				b.cleanup("tcp-error", err.Error())
			}
			return
		}
	}
}

// fromServer passes bytes of the server to the browser; false when they
// were not valid frames and the bridge ended.
func (b *bridge) fromServer(data []byte) bool {
	b.resetIdle()
	if !b.conn.Open() {
		return true
	}
	if !b.messageTransport {
		b.conn.Send(true, data)
		return true
	}
	frames, err := b.tcpDecoder.feed(data)
	if err != nil {
		logf("ERROR: WS proxy [%s]: invalid relay TCP frame: %s", b.label, err.Error())
		b.cleanup("invalid-tcp-frame", err.Error())
		return false
	}
	for _, f := range frames {
		b.conn.Send(true, f)
	}
	return true
}

// writeTCP writes the browser's messages to the server once the
// connection is up, in order.
func (b *bridge) writeTCP() {
	defer b.wg.Done()
	select {
	case <-b.connected:
	case <-b.done:
		return
	}
	b.mu.Lock()
	tcp := b.tcp
	b.mu.Unlock()
	for {
		p, ok := b.writes.pop()
		if !ok {
			return
		}
		if _, err := tcp.Write(p); err != nil {
			if !b.isCleaned() {
				logf("ERROR: WS proxy [%s]: TCP error (%s): %s", b.label, b.target, err.Error())
				b.cleanup("tcp-error", err.Error())
			}
			return
		}
	}
}

// resetIdle starts the idle timer again.
func (b *bridge) resetIdle() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.cleaned {
		b.resetIdleLocked()
	}
}

func (b *bridge) resetIdleLocked() {
	if b.idle != nil {
		b.idle.Stop()
	}
	b.idle = b.s.clock.AfterFunc(IdleTimeout, func() {
		logf("WS proxy [%s]: Idle timeout for %s", b.label, b.ip)
		b.cleanup("idle-timeout", "")
	})
}

// revalidate asks the API server again whether the guest's link is good,
// and then every GuestRevalidationInterval, or at the link's end when that
// comes sooner. A link the API server no longer finds good, or one past
// its end, ends the bridge; a link whose uses are all counted stays good
// for a guest session whose use the console counted. A check that fails
// is not taken as a refusal: the link stays until its end. A client
// feature taken away from the account that made the link ends it too.
func (b *bridge) revalidate() {
	if b.isCleaned() {
		return
	}
	g := b.guest
	data, err := b.s.validate(b.background, g.token, g.peerID)
	if err != nil {
		logf("WARN: WS proxy [%s]: guest grant revalidation failed: %s", b.label, err.Error())
	} else if !goapi.Truthy(goapi.Dig(data, "valid")) && !(useLimitReached(data) && b.s.countedGrant(g.token, g.sessionID, g.peerID) != nil) {
		b.cleanup("guest-grant-invalid", "")
		return
	}
	if lost, err := b.featureLost(b.background); err != nil {
		logf("WARN: WS proxy [%s]: client features of the link's account: %s", b.label, err.Error())
	} else if lost {
		b.cleanup("guest-feature-off", "")
		return
	}
	b.mu.Lock()
	if b.cleaned {
		b.mu.Unlock()
		return
	}
	var remaining int64
	if end, ok := g.expiresAt(); ok {
		remaining = end - b.nowMillis()
	}
	if remaining <= 0 {
		b.mu.Unlock()
		b.cleanup("guest-grant-expired", "")
		return
	}
	delay := GuestRevalidationInterval
	if left := time.Duration(remaining) * time.Millisecond; left < delay {
		delay = left
	}
	b.revalidation = b.s.clock.AfterFunc(jsDelay(delay), func() {
		b.mu.Lock()
		if b.cleaned {
			b.mu.Unlock()
			return
		}
		b.wg.Add(1)
		b.mu.Unlock()
		defer b.wg.Done()
		b.revalidate()
	})
	b.mu.Unlock()
}

// report tells the API server that a guest session opened or closed.
// A failure is logged.
func (b *bridge) report(event, reason string, openedAt int64) {
	g := b.guest
	if g == nil || g.peerID == "" {
		return
	}
	var duration int64
	if openedAt != 0 {
		if duration = b.nowMillis() - openedAt; duration < 0 {
			duration = 0
		}
	}
	var grantID any = ""
	if v := g.id(); goapi.Truthy(v) {
		grantID = v
	}
	body := goapi.NewObject(
		"event", event,
		"grant_id", grantID,
		"peer_id", g.peerID,
		"session_id", g.sessionID,
		"transport", b.label,
		"source_ip", b.ip,
		"duration_ms", float64(duration),
		"reason", reason,
	)
	if _, err := b.s.opts.GoAPI.Post(b.background, "/guest/access-links/events", goapi.Body(body)); err != nil {
		logf("WARN: WS proxy [%s]: guest audit event failed: %s", b.label, err.Error())
	}
}

// cleanup ends the bridge once: the timers stop, the link no longer lists
// it, a guest session that opened is reported closed, the TCP connection
// is dropped, the socket is closed without a status code (when it is
// still open) and the address is counted down.
func (b *bridge) cleanup(cause, detail string) {
	b.mu.Lock()
	if b.cleaned {
		b.mu.Unlock()
		return
	}
	b.cleaned = true
	if b.idle != nil {
		b.idle.Stop()
	}
	if b.revalidation != nil {
		b.revalidation.Stop()
	}
	reportClosed, openedAt := b.openedReported, b.openedAt
	if reportClosed {
		b.wg.Add(1)
	}
	tcp := b.tcp
	b.mu.Unlock()

	b.unregister()
	if reportClosed {
		go func() {
			defer b.wg.Done()
			b.report("closed", cause, openedAt)
		}()
	}
	close(b.done)
	b.writes.close()
	b.cancel()
	if tcp != nil {
		_ = tcp.Close()
	}
	b.conn.Close(1005, "")
	b.s.mu.Lock()
	b.s.perIP.Done(b.ip)
	b.s.mu.Unlock()
	if detail != "" {
		logf("WS proxy [%s]: closed for %s cause=%s error=%q", b.label, b.ip, cause, detail)
	} else {
		logf("WS proxy [%s]: closed for %s cause=%s", b.label, b.ip, cause)
	}
}
