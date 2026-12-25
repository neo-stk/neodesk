package api

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ssrfguard"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

const (
	remoteTargetDialTimeout = 10 * time.Second
	// remoteTargetIdleTimeout ends a session whose gateway sends nothing for
	// this long; guacd sends a keep-alive every few seconds.
	remoteTargetIdleTimeout = 60 * time.Second
	remoteTargetMaxMessage  = 16 << 20
	// remoteTargetMaxInstruction is how much of an unfinished instruction is
	// kept; guacd itself takes none over 32 KB.
	remoteTargetMaxInstruction = 64 << 10
)

// handleRemoteTargetTunnel is a narrow browser -> guacd bridge. The browser
// never receives the target host or stored password; the bridge rewrites the
// Guacamole connect instruction from the server-side target record. The
// query can only narrow the session (remoteTargetLimitsOf).
func (s *Server) handleRemoteTargetTunnel(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	limits := remoteTargetLimitsOf(r.URL.Query()).and(s.accountLimits(r))
	target, err := s.db.GetRemoteTarget(id)
	if err != nil || target == nil || !target.Enabled {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "remote target not found"})
		return
	}
	originalHost := target.Host
	resolvedHost, err := resolveRemoteTargetHost(originalHost)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "remote target is not allowed"})
		return
	}
	if target.CertFingerprint != "" {
		if err := verifyRemoteTargetCertificate(resolvedHost, target.Port, originalHost, target.CertFingerprint); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": "remote certificate fingerprint mismatch"})
			return
		}
	}
	// Pin the resolved address for the lifetime of this session to prevent a
	// DNS-rebinding race between validation and guacd's own connection.
	target.Host = resolvedHost
	if s.cfg == nil || s.cfg.GuacdAddress == "" {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "RDP/VNC gateway is not configured"})
		return
	}
	if err := validateGuacdAddress(s.cfg.GuacdAddress); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "invalid gateway address"})
		return
	}

	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{})
	if err != nil {
		return
	}
	defer ws.CloseNow()

	guacd, err := net.DialTimeout("tcp", s.cfg.GuacdAddress, remoteTargetDialTimeout)
	if err != nil {
		_ = ws.Close(websocket.StatusBadGateway, "gateway unavailable")
		return
	}
	defer guacd.Close()
	// The handshake must finish within the dial timeout. Once guacd says
	// ready, each read and write gets the idle timeout instead.
	_ = guacd.SetDeadline(time.Now().Add(remoteTargetDialTimeout))

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	errCh := make(chan error, 2)
	args := newGuacdArgs()

	go func() {
		errCh <- s.remoteTargetBrowserToGuacd(ctx, ws, guacd, target, args, limits)
	}()
	go func() {
		errCh <- s.remoteTargetGuacdToBrowser(ctx, guacd, ws, args)
	}()
	<-errCh
	cancel()
	_ = guacd.Close()
	_ = ws.Close(websocket.StatusNormalClosure, "session ended")
}

// guacdArgs hands the parameter names of guacd's args answer to the
// browser side, which builds the connect from them and so holds a connect
// back until they arrived.
type guacdArgs struct {
	once  sync.Once
	ready chan struct{}
	names []string
}

func newGuacdArgs() *guacdArgs {
	return &guacdArgs{ready: make(chan struct{})}
}

// set keeps the names of guacd's first args answer.
func (a *guacdArgs) set(names []string) {
	a.once.Do(func() {
		a.names = append([]string(nil), names...)
		close(a.ready)
	})
}

// wait returns the names once guacd sent them.
func (a *guacdArgs) wait(ctx context.Context) ([]string, error) {
	timer := time.NewTimer(remoteTargetDialTimeout)
	defer timer.Stop()
	select {
	case <-a.ready:
		return a.names, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, fmt.Errorf("guacd sent no args")
	}
}

func (s *Server) remoteTargetBrowserToGuacd(ctx context.Context, ws *websocket.Conn, guacd net.Conn, target *db.RemoteTarget, args *guacdArgs, limits remoteTargetLimits) error {
	parser := &guacInstructionParser{}
	for {
		messageType, data, err := ws.Read(ctx)
		if err != nil {
			return err
		}
		if messageType != websocket.MessageText || len(data) > remoteTargetMaxMessage {
			return fmt.Errorf("invalid Guacamole message")
		}
		instructions, err := parser.Feed(data)
		if err != nil {
			return err
		}
		for _, instruction := range instructions {
			switch instruction.opcode {
			case "select":
				instruction.args = []string{target.Protocol}
			case "connect":
				password, err := s.remoteTargetPassword(target)
				if err != nil {
					return err
				}
				names, err := args.wait(ctx)
				if err != nil {
					return err
				}
				instruction.args = rewriteRemoteTargetConnect(instruction.args, names, target, password, limits)
			}
			_ = guacd.SetWriteDeadline(time.Now().Add(remoteTargetIdleTimeout))
			if _, err := guacd.Write(encodeGuacInstruction(instruction)); err != nil {
				return err
			}
		}
	}
}

func (s *Server) remoteTargetGuacdToBrowser(ctx context.Context, guacd net.Conn, ws *websocket.Conn, args *guacdArgs) error {
	buf := make([]byte, 64*1024)
	parser := &guacInstructionParser{}
	connected := false
	var held []byte // the start of a character whose rest has not arrived
	for {
		// After the handshake a read waits at most the idle timeout.
		if connected {
			_ = guacd.SetReadDeadline(time.Now().Add(remoteTargetIdleTimeout))
		}
		n, err := guacd.Read(buf)
		if n > 0 {
			// Only the handshake is read; what follows goes through as it is.
			if !connected {
				instructions, parseErr := parser.Feed(buf[:n])
				for _, instruction := range instructions {
					switch instruction.opcode {
					case "args":
						args.set(instruction.args)
					case "ready":
						connected = true
					}
				}
				if connected {
					parser = nil
				} else if parseErr != nil {
					return parseErr
				}
			}
			var text []byte
			text, held = wholeCharacters(append(held, buf[:n]...))
			if len(text) > 0 {
				if err := ws.Write(ctx, websocket.MessageText, text); err != nil {
					return err
				}
			}
		}
		if err != nil {
			return err
		}
	}
}

// wholeCharacters splits data before a character at its end that has not
// arrived in full: a browser ends the session on a text message that holds
// half a character.
func wholeCharacters(data []byte) (text, rest []byte) {
	cut := len(data)
	for i := cut - 1; i >= 0 && i > cut-utf8.UTFMax; i-- {
		if utf8.RuneStart(data[i]) {
			if !utf8.FullRune(data[i:]) {
				cut = i
			}
			break
		}
	}
	return data[:cut], data[cut:]
}

func (s *Server) remoteTargetPassword(target *db.RemoteTarget) (string, error) {
	if target == nil || target.CredentialMode != "saved" {
		return "", nil
	}
	if target.CredentialCiphertext == "" {
		return "", fmt.Errorf("saved remote target credential is missing")
	}
	if s.remoteTargetVault == nil {
		return "", fmt.Errorf("remote target credential vault is not configured")
	}
	password, err := s.remoteTargetVault.Open(target.CredentialNonce, target.CredentialCiphertext, target.CredentialKeyID)
	if err != nil {
		log.Printf("[remote-target] credential decrypt failed for %s: %v", target.ID, err)
		return "", fmt.Errorf("remote target credential could not be decrypted")
	}
	return password, nil
}

// remoteTargetBrowserArgs are the connection parameters whose value the
// browser chooses: display, input, clipboard and performance settings,
// none of which reaches the gateway's host or another address.
var remoteTargetBrowserArgs = map[string]bool{
	"width": true, "height": true, "dpi": true, "color-depth": true, "resize-method": true,
	"read-only": true, "swap-red-blue": true, "cursor": true, "force-lossless": true,
	"disable-copy": true, "disable-paste": true, "clipboard-encoding": true, "normalize-clipboard": true,
	"server-layout": true, "timezone": true, "domain": true, "disable-audio": true,
	"enable-wallpaper": true, "enable-theming": true, "enable-font-smoothing": true,
	"enable-full-window-drag": true, "enable-desktop-composition": true, "enable-menu-animations": true,
	"disable-bitmap-caching": true, "disable-offscreen-caching": true, "disable-glyph-caching": true,
}

// remoteTargetLimits narrow a session for the account that opens it (the
// console sets them from the account's client features): read only, no
// clipboard either way, no sound. They can only take away.
type remoteTargetLimits struct {
	readOnly, noClipboard, noAudio bool
}

// remoteTargetLimitsOf reads the limits of a tunnel request: read_only,
// no_clipboard and no_audio, each set by "1".
func remoteTargetLimitsOf(query url.Values) remoteTargetLimits {
	return remoteTargetLimits{
		readOnly:    query.Get("read_only") == "1",
		noClipboard: query.Get("no_clipboard") == "1",
		noAudio:     query.Get("no_audio") == "1",
	}
}

// and is both limits together.
func (l remoteTargetLimits) and(more remoteTargetLimits) remoteTargetLimits {
	return remoteTargetLimits{
		readOnly:    l.readOnly || more.readOnly,
		noClipboard: l.noClipboard || more.noClipboard,
		noAudio:     l.noAudio || more.noAudio,
	}
}

// forced is the value limits give a guacd parameter, and whether they set
// one.
func (l remoteTargetLimits) forced(name string) (string, bool) {
	switch {
	case l.readOnly && name == "read-only":
		return "true", true
	case l.noClipboard && (name == "disable-copy" || name == "disable-paste"):
		return "true", true
	case l.noAudio && name == "disable-audio":
		return "true", true
	}
	return "", false
}

// rewriteRemoteTargetConnect builds the values of the connect instruction
// for guacd's parameter names: the server's values for host, port,
// account and certificate check, the browser's for the protocol version
// and the parameters in remoteTargetBrowserArgs, and empty for every other
// name, so the browser cannot map folders, write recordings or reach
// other hosts through the gateway. limits set their parameters over the
// browser's values.
func rewriteRemoteTargetConnect(values, names []string, target *db.RemoteTarget, savedPassword string, limits remoteTargetLimits) []string {
	out := make([]string, len(names))
	for index, name := range names {
		browser := ""
		if index < len(values) {
			browser = values[index]
		}
		lower := strings.ToLower(name)
		if value, ok := limits.forced(lower); ok {
			out[index] = value
			continue
		}
		switch {
		case strings.HasPrefix(name, "VERSION_"):
			out[index] = browser
		case lower == "hostname" || lower == "host" || lower == "server":
			out[index] = target.Host
		case lower == "port":
			out[index] = strconv.Itoa(target.Port)
		case lower == "username" || lower == "user":
			out[index] = browser
			if target.Username != "" {
				out[index] = target.Username
			}
		case lower == "password":
			out[index] = browser
			if savedPassword != "" {
				out[index] = savedPassword
			}
		case lower == "ignore-cert":
			// Never enable trust-all implicitly.
			out[index] = "false"
		case remoteTargetBrowserArgs[lower]:
			out[index] = browser
		}
	}
	return out
}

func validateGuacdAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("guacd must bind to loopback")
	}
	return nil
}

func verifyRemoteTargetCertificate(host string, port int, serverName, expected string) error {
	dialer := &net.Dialer{Timeout: remoteTargetDialTimeout}
	conn, err := tls.DialWithDialer(dialer, "tcp", net.JoinHostPort(host, strconv.Itoa(port)), &tls.Config{
		MinVersion:         tls.VersionTLS12,
		ServerName:         serverName,
		InsecureSkipVerify: true, // fingerprint validation below is the trust decision
	})
	if err != nil {
		return err
	}
	defer conn.Close()
	state := conn.ConnectionState()
	if len(state.PeerCertificates) == 0 {
		return fmt.Errorf("remote target did not provide a certificate")
	}
	sum := sha256.Sum256(state.PeerCertificates[0].Raw)
	actual := hex.EncodeToString(sum[:])
	want := strings.NewReplacer(":", "", " ", "", "-", "").Replace(strings.ToLower(expected))
	if actual != want {
		return fmt.Errorf("certificate fingerprint mismatch")
	}
	return nil
}

func resolveRemoteTargetHost(host string) (string, error) {
	clean := strings.TrimSpace(strings.ToLower(host))
	if clean == "" || clean == "localhost" || clean == "metadata.google.internal" || clean == "metadata.goog" {
		return "", fmt.Errorf("blocked host")
	}
	ips, err := net.LookupIP(clean)
	if err != nil || len(ips) == 0 {
		return "", fmt.Errorf("host resolution failed")
	}
	for _, ip := range ips {
		// An address that carries an IPv4 address counts as that one
		if addr, ok := netip.AddrFromSlice(ip); ok {
			ip = net.IP(ssrfguard.EmbeddedIPv4(addr).AsSlice())
		}
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
			return "", fmt.Errorf("blocked address")
		}
		if ip.Equal(net.ParseIP("169.254.169.254")) {
			return "", fmt.Errorf("blocked metadata address")
		}
	}
	return ips[0].String(), nil
}

type guacInstruction struct {
	opcode string
	args   []string
}

type guacInstructionParser struct {
	buffer []byte
}

// Feed returns the instructions data completes, with an error also the ones
// before it. After an error the parser is of no more use.
func (p *guacInstructionParser) Feed(data []byte) ([]guacInstruction, error) {
	p.buffer = append(p.buffer, data...)
	var out []guacInstruction
	for {
		if len(p.buffer) == 0 {
			break
		}
		instruction, consumed, complete, err := parseGuacInstruction(p.buffer)
		if err != nil {
			return out, err
		}
		if !complete {
			break
		}
		p.buffer = p.buffer[consumed:]
		out = append(out, instruction)
	}
	if len(p.buffer) > remoteTargetMaxInstruction {
		return out, fmt.Errorf("Guacamole instruction too large")
	}
	return out, nil
}

func parseGuacInstruction(data []byte) (guacInstruction, int, bool, error) {
	var fields []string
	index := 0
	for {
		dot := index
		for dot < len(data) && data[dot] >= '0' && data[dot] <= '9' {
			dot++
		}
		if dot == index {
			return guacInstruction{}, 0, false, fmt.Errorf("invalid Guacamole length")
		}
		if dot >= len(data) {
			return guacInstruction{}, 0, false, nil
		}
		if data[dot] != '.' {
			return guacInstruction{}, 0, false, fmt.Errorf("invalid Guacamole length")
		}
		length, err := strconv.Atoi(string(data[index:dot]))
		if err != nil || length < 0 || length > remoteTargetMaxMessage {
			return guacInstruction{}, 0, false, fmt.Errorf("invalid Guacamole field length")
		}
		start := dot + 1
		end, complete, err := guacFieldEnd(data, start, length)
		if err != nil || !complete {
			return guacInstruction{}, 0, false, err
		}
		fields = append(fields, string(data[start:end]))
		switch data[end] {
		case ',':
			index = end + 1
		case ';':
			if len(fields) == 0 || fields[0] == "" {
				return guacInstruction{}, 0, false, fmt.Errorf("empty Guacamole opcode")
			}
			return guacInstruction{opcode: fields[0], args: fields[1:]}, end + 1, true, nil
		default:
			return guacInstruction{}, 0, false, fmt.Errorf("invalid Guacamole separator")
		}
		if index >= len(data) {
			return guacInstruction{}, 0, false, nil
		}
	}
}

// guacFieldEnd returns the index after the field of length characters that
// starts at start; complete is false while the field or the separator after
// it has not arrived. guacd counts a field in Unicode characters and ends
// its text at a zero byte, so a field that is no valid text or holds one is
// an error.
func guacFieldEnd(data []byte, start, length int) (end int, complete bool, err error) {
	// A character has at least one byte
	if length >= len(data)-start {
		return 0, false, nil
	}
	end = start
	for range length {
		if end >= len(data) || !utf8.FullRune(data[end:]) {
			return 0, false, nil
		}
		char, size := utf8.DecodeRune(data[end:])
		if char == 0 || (char == utf8.RuneError && size == 1) {
			return 0, false, fmt.Errorf("invalid text in a Guacamole field")
		}
		end += size
	}
	return end, end < len(data), nil
}

// encodeGuacInstruction writes an instruction for guacd, the length of each
// field in Unicode characters.
func encodeGuacInstruction(instruction guacInstruction) []byte {
	fields := append([]string{instruction.opcode}, instruction.args...)
	var builder strings.Builder
	for index, field := range fields {
		if index > 0 {
			builder.WriteByte(',')
		}
		// Bytes that are no text would make guacd's count another one
		field = strings.ToValidUTF8(field, string(utf8.RuneError))
		builder.WriteString(strconv.Itoa(utf8.RuneCountInString(field)))
		builder.WriteByte('.')
		builder.WriteString(field)
	}
	builder.WriteByte(';')
	return []byte(builder.String())
}
