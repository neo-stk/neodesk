package integrations

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
)

// A syslog target sends events to a SIEM or log server over TLS (default
// port 6514), TCP or UDP. The message is the webhook payload as JSON, or
// a CEF line.
// Its own sink (syslogSinkName) sends each target's events in the order
// they were emitted and keeps what a target that is down missed until it
// is back (OrderedSink).
//
// The address is "tls://host:port", "tcp://host:port" or "udp://host:port".
// Settings:
//
//	format           "json" (default) or "cef"
//	framing          "octet" (default) or "newline" for TLS and TCP.
//	                 UDP sends one message per datagram and stores no framing.
//	header           "rfc5424" (default) or "rfc3164" with tag "neodesk"
//	facility         0 to 23, default 13 (log audit)
//	app_name         the RFC 5424 APP-NAME field, default "neodesk"
//	hostname         the HOSTNAME field, default the server's name
//	ca_pem           certificates (PEM) the receiver's certificate must
//	                 chain to, instead of the system's
//	tls_server_name  the name the receiver's certificate must have,
//	                 instead of the address's host
//
// UDP can't tell whether a message arrived: an attempt counts as done when
// it was sent. Over TCP a message counts as done when it was written; a
// receiver that went away is noticed before the next batch.

// KindSyslog is the kind of a syslog target.
const KindSyslog = "syslog"

const syslogSinkName = "syslog"

// Default ports by scheme.
var syslogPorts = map[string]string{"tls": "6514", "tcp": "514", "udp": "514"}

const (
	syslogOctet   = "octet"
	syslogNewline = "newline"
	syslogRFC5424 = "rfc5424"
	syslogRFC3164 = "rfc3164"

	syslogDialTimeout  = 10 * time.Second
	syslogWriteTimeout = 10 * time.Second
	// syslogUDPMax is the largest message sent over UDP; a larger one
	// can't go that way and is given up.
	syslogUDPMax = 65000
	// syslogNewlineMax counts the message in bytes, including its header.
	// A Wazuh 4.x manager reads lines of up to 65535 bytes and then puts
	// the sender's address in front, so a line close to that arrives cut.
	syslogNewlineMax = 65000
	// syslogIdle closes a connection nothing was sent on for this long.
	syslogIdle = 5 * time.Minute
)

func init() { RegisterPreset(syslogPreset{}) }

type syslogPreset struct{}

func (syslogPreset) Kind() string     { return KindSyslog }
func (syslogPreset) SinkName() string { return syslogSinkName }

func (syslogPreset) Request(context.Context, *Target, Opened, Payload, []byte) (*http.Request, error) {
	return nil, errors.New("a syslog target is not sent over HTTP")
}

// CheckAddress takes tls://, tcp:// or udp:// with a host the guard allows
// and a port (the scheme's default when none is given).
func (syslogPreset) CheckAddress(g *Guard, raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || syslogPorts[u.Scheme] == "" {
		return "", &BlockedError{Message: "Enter an address that starts with tls://, tcp:// or udp://, like tls://siem.example.com:6514."}
	}
	if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", &BlockedError{Message: "A syslog address is the scheme, the host and the port only."}
	}
	if err := g.CheckHost(u.Hostname()); err != nil {
		return "", err
	}
	port := u.Port()
	if port == "" {
		port = syslogPorts[u.Scheme]
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return "", &BlockedError{Message: "The port is a number from 1 to 65535."}
	}
	return u.Scheme + "://" + net.JoinHostPort(u.Hostname(), port), nil
}

// SyslogSettings are a syslog target's settings, defaults filled in.
type SyslogSettings struct {
	Format        string
	Framing       string
	Header        string
	Facility      int
	AppName       string
	Hostname      string
	CAPEM         string
	TLSServerName string
}

func syslogSettings(t *Target) (SyslogSettings, error) {
	st := SyslogSettings{Format: "json", Framing: syslogOctet, Header: syslogRFC5424, Facility: 13, AppName: "neodesk"}
	m := t.Settings
	if v, ok := m["format"]; ok && v != nil && v != "" {
		f, _ := v.(string)
		if f != "json" && f != "cef" {
			return st, invalid("settings", "The format is json or cef.")
		}
		st.Format = f
	}
	if v := m["framing"]; v != nil && v != "" {
		f, _ := v.(string)
		if f != syslogOctet && f != syslogNewline {
			return st, invalid("settings", "The framing is octet or newline.")
		}
		st.Framing = f
	}
	if v := m["header"]; v != nil && v != "" {
		h, _ := v.(string)
		if h != syslogRFC5424 && h != syslogRFC3164 {
			return st, invalid("settings", "The header is rfc5424 or rfc3164.")
		}
		st.Header = h
	}
	if v, ok := m["facility"]; ok && v != nil && v != "" {
		n, ok := number(v)
		if !ok || n < 0 || n > 23 || n != float64(int(n)) {
			return st, invalid("settings", "The facility is a whole number from 0 to 23.")
		}
		st.Facility = int(n)
	}
	if v, ok := m["app_name"].(string); ok && v != "" {
		if !printASCII(v) || len(v) > 48 {
			return st, invalid("settings", "The app name has at most 48 letters, digits or signs, without spaces.")
		}
		st.AppName = v
	}
	if v, ok := m["hostname"].(string); ok && v != "" {
		if !printASCII(v) || len(v) > 255 {
			return st, invalid("settings", "The host name has at most 255 letters, digits or signs, without spaces.")
		}
		st.Hostname = v
	}
	if v, ok := m["ca_pem"].(string); ok && strings.TrimSpace(v) != "" {
		if !x509.NewCertPool().AppendCertsFromPEM([]byte(v)) {
			return st, invalid("settings", "The CA certificates are no PEM certificates.")
		}
		st.CAPEM = v
	}
	if v, ok := m["tls_server_name"].(string); ok && v != "" {
		st.TLSServerName = strings.TrimSpace(v)
	}
	return st, nil
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		return f, err == nil
	}
	return 0, false
}

func printASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 33 || s[i] > 126 {
			return false
		}
	}
	return true
}

// Validate checks the settings and that only TLS targets name
// certificates.
func (syslogPreset) Validate(t *Target, _ Opened) error {
	st, err := syslogSettings(t)
	if err != nil {
		return err
	}
	if (st.CAPEM != "" || st.TLSServerName != "") && !strings.HasPrefix(t.URL, "tls://") {
		return invalid("settings", "CA certificates and a certificate name are for tls:// addresses only.")
	}
	return nil
}

// Send makes one attempt over a connection of its own: the test button.
func (p syslogPreset) Send(ctx context.Context, s *Service, t *Target, _ Opened, deliveryID string, ev Event) Attempt {
	st, err := syslogSettings(t)
	if err != nil {
		return Attempt{Err: err.Error(), Final: true}
	}
	msg, err := syslogMessage(ctx, s, t, st, deliveryID, ev)
	if err != nil {
		return Attempt{Err: err.Error(), Final: true}
	}
	start := time.Now()
	c, err := dialSyslog(ctx, s.o.Guard, t, st)
	if err != nil {
		return Attempt{Err: err.Error(), Duration: time.Since(start), Final: IsBlocked(err)}
	}
	defer c.Close()
	if err := c.write(msg, st.Framing); err != nil {
		return Attempt{Err: err.Error(), Duration: time.Since(start), Final: syslogSizeError(err)}
	}
	return Attempt{OK: true, Duration: time.Since(start)}
}

// syslogSink delivers to the syslog targets, keeping a connection per
// target.
type syslogSink struct {
	s     *Service
	mu    sync.Mutex
	conns map[string]*syslogConn
}

func (k *syslogSink) Name() string { return syslogSinkName }

func (k *syslogSink) Targets(ctx context.Context, ev Event) ([]string, error) {
	if ev.Type == WebhookTest {
		return nil, nil
	}
	ts, err := listTargets(ctx, k.s.o.DB, []string{KindSyslog})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, t := range ts {
		if !t.Enabled || !t.Wants(ev.Type) {
			continue
		}
		fits, err := k.s.InScope(ctx, t.ScopeType, t.ScopeID, ev)
		if err != nil {
			return nil, err // the event is handed out again
		}
		if fits {
			out = append(out, t.ID)
		}
	}
	return out, nil
}

func (k *syslogSink) Gone(context.Context, string, string) {}

func (k *syslogSink) Deliver(ctx context.Context, d *Delivery, ev Event) Attempt {
	n, a := k.DeliverBatch(ctx, d.TargetID, []*Delivery{d}, []Event{ev})
	if n == 1 {
		return Attempt{OK: true}
	}
	return a
}

func (k *syslogSink) SendOrdered(ctx context.Context, id string, evs []Event, ds []*Delivery) []Attempt {
	n, last := k.DeliverBatch(ctx, id, ds, evs)
	out := make([]Attempt, n, len(evs))
	for i := range out {
		out[i] = Attempt{OK: true, Duration: last.Duration / time.Duration(n)}
	}
	if n < len(evs) {
		out = append(out, last)
	}
	return out
}

func (k *syslogSink) DeliverBatch(ctx context.Context, targetID string, ds []*Delivery, evs []Event) (int, Attempt) {
	t, err := loadTarget(ctx, k.s.o.DB, targetID)
	if errors.Is(err, ErrNotFound) {
		return 0, Attempt{Err: "the integration was deleted", Final: true}
	}
	if err != nil {
		return 0, Attempt{Err: "the integration can't be read"}
	}
	if !t.Enabled {
		return 0, Attempt{Err: "the integration is switched off", Final: true}
	}
	st, err := syslogSettings(t)
	if err != nil {
		return 0, Attempt{Err: err.Error()}
	}
	start := time.Now()
	c, err := k.conn(ctx, t, st)
	if err != nil {
		return 0, Attempt{Err: err.Error(), Duration: time.Since(start)}
	}
	for i, ev := range evs {
		if ctx.Err() != nil {
			return i, Attempt{Err: "stopped"}
		}
		if auditOutOfScope(t, ev) {
			return i, Attempt{Err: errAuditOutOfScope, Final: true}
		}
		if out, err := k.s.sourcedOutOfScope(ctx, t, ev); err != nil {
			return i, Attempt{Err: errScopeUnread}
		} else if out {
			return i, Attempt{Err: errSourcedOutOfScope, Final: true}
		}
		msg, err := syslogMessage(ctx, k.s, t, st, ds[i].ID, t.copyOf(ev))
		if err != nil {
			return i, Attempt{Err: err.Error(), Final: true}
		}
		if err := c.write(msg, st.Framing); err != nil {
			final := syslogSizeError(err)
			if !final {
				k.drop(t.ID)
			}
			return i, Attempt{Err: err.Error(), Duration: time.Since(start), Final: final}
		}
	}
	return len(evs), Attempt{OK: true, Duration: time.Since(start)}
}

// conn is the target's open connection, a new one when there is none,
// the target changed or the receiver closed it.
func (k *syslogSink) conn(ctx context.Context, t *Target, st SyslogSettings) (*syslogConn, error) {
	k.mu.Lock()
	if k.conns == nil {
		k.conns = map[string]*syslogConn{}
	}
	for id, c := range k.conns {
		if time.Since(c.used) > syslogIdle {
			c.Close()
			delete(k.conns, id)
		}
	}
	c := k.conns[t.ID]
	if c != nil && (c.version != int64(t.Updated) || !c.alive()) {
		c.Close()
		delete(k.conns, t.ID)
		c = nil
	}
	k.mu.Unlock()
	if c != nil {
		return c, nil
	}
	c, err := dialSyslog(ctx, k.s.o.Guard, t, st)
	if err != nil {
		return nil, err
	}
	k.mu.Lock()
	k.conns[t.ID] = c
	k.mu.Unlock()
	return c, nil
}

func (k *syslogSink) drop(id string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if c := k.conns[id]; c != nil {
		c.Close()
		delete(k.conns, id)
	}
}

// syslogConn is a connection to a syslog receiver.
type syslogConn struct {
	raw     net.Conn // the TCP or UDP connection under TLS
	w       net.Conn // what messages are written to
	stream  bool     // TCP or TLS
	version int64    // the target's updated_ms it was made for
	used    time.Time
}

var (
	errTooLarge        = errors.New("the message is too large for UDP")
	errNewlineTooLarge = errors.New("the message exceeds the newline framing limit of 65000 bytes")
)

func syslogSizeError(err error) bool {
	return errors.Is(err, errTooLarge) || errors.Is(err, errNewlineTooLarge)
}

var syslogLineBreaks = strings.NewReplacer(
	"\r", `\r`, "\n", `\n`, "\v", `\u000b`, "\f", `\u000c`,
	"\x7f", `\u007f`, "\u0085", `\u0085`, "\u2028", `\u2028`, "\u2029", `\u2029`,
)

func dialSyslog(ctx context.Context, g *Guard, t *Target, st SyslogSettings) (*syslogConn, error) {
	scheme, addr, _ := strings.Cut(t.URL, "://")
	network := "tcp"
	if scheme == "udp" {
		network = "udp"
	}
	raw, err := g.DialContext(ctx, network, addr, syslogDialTimeout)
	if err != nil {
		return nil, fmt.Errorf("can't connect: %s", cleanDialError(err))
	}
	c := &syslogConn{raw: raw, w: raw, stream: network == "tcp", version: int64(t.Updated), used: time.Now()}
	if scheme == "tls" {
		host, _, _ := net.SplitHostPort(addr)
		cfg := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: host}
		if st.TLSServerName != "" {
			cfg.ServerName = st.TLSServerName
		}
		if st.CAPEM != "" {
			pool := x509.NewCertPool()
			pool.AppendCertsFromPEM([]byte(st.CAPEM))
			cfg.RootCAs = pool
		}
		tc := tls.Client(raw, cfg)
		_ = raw.SetDeadline(time.Now().Add(syslogDialTimeout))
		if err := tc.HandshakeContext(ctx); err != nil {
			raw.Close()
			return nil, fmt.Errorf("TLS: %s", cleanDialError(err))
		}
		_ = raw.SetDeadline(time.Time{})
		c.w = tc
	}
	return c, nil
}

func cleanDialError(err error) string {
	if IsBlocked(err) {
		return err.Error()
	}
	var op *net.OpError
	if errors.As(err, &op) && op.Err != nil {
		return op.Err.Error()
	}
	return err.Error()
}

func (c *syslogConn) Close() { _ = c.w.Close() }

// alive reports whether a stream connection is still open: a receiver
// that closed it, or sent anything (it never should), ends it.
func (c *syslogConn) alive() bool {
	if !c.stream {
		return true
	}
	var b [1]byte
	_ = c.raw.SetReadDeadline(time.Now().Add(time.Millisecond))
	n, err := c.raw.Read(b[:])
	_ = c.raw.SetReadDeadline(time.Time{})
	if n > 0 {
		return false
	}
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

func (c *syslogConn) write(msg []byte, framing string) error {
	c.used = time.Now()
	if c.stream {
		if framing == syslogNewline {
			if len(msg) > syslogNewlineMax {
				return errNewlineTooLarge
			}
			line := syslogLineBreaks.Replace(string(msg))
			if len(line) > syslogNewlineMax {
				return errNewlineTooLarge
			}
			msg = append([]byte(line), '\n')
		} else {
			msg = append([]byte(strconv.Itoa(len(msg))+" "), msg...)
		}
	} else if len(msg) > syslogUDPMax {
		return errTooLarge
	}
	_ = c.w.SetWriteDeadline(time.Now().Add(syslogWriteTimeout))
	_, err := c.w.Write(msg)
	if err != nil {
		return fmt.Errorf("can't send: %s", cleanDialError(err))
	}
	return nil
}

// Severities of RFC 5424.
const (
	sevCritical = 2
	sevWarning  = 4
	sevNotice   = 5
	sevInfo     = 6
)

// severityOf uses the highest alert severity in a quiet-hours summary.
// Acknowledgement is informational, so it cannot page for the same alert.
func severityOf(ev Event) int {
	if ev.Type == AlertAcknowledged {
		return sevInfo
	}
	if ev.Type == AlertSummary {
		if sev, ok := summarySeverity(ev.Data["alerts"]); ok {
			return sev
		}
	}
	if sev, ok := explicitSeverity(ev.Data["severity"]); ok {
		return sev
	}
	switch ev.Type {
	case SignInLockedOut, SignInBlocked, AlertRaised, SessionAlarm, SecurityKeyMismatch, SecurityDeviceTokenRefused,
		SecurityRaisedRoleUsed, SecuritySessionSweep, SecurityFirstFleetTask, SecurityAuditChainBroken:
		return sevWarning
	case SignInFailed, SignInSecondFactorFailed, SessionRefused,
		SecurityAddressBlocked, SecurityBannedDevice, SecurityRateLimited, SecurityRelayRefused:
		return sevNotice
	}
	return sevInfo
}

func explicitSeverity(v any) (int, bool) {
	s, _ := v.(string)
	switch strings.ToLower(s) {
	case "critical":
		return sevCritical, true
	case "warning":
		return sevWarning, true
	case "info":
		return sevInfo, true
	}
	return 0, false
}

func summarySeverity(v any) (int, bool) {
	// The alert list can be typed at emission or decoded from queue JSON.
	var alerts []struct {
		Severity any `json:"severity"`
	}
	if v == nil {
		return 0, false
	}
	raw, err := json.Marshal(v)
	if err != nil || json.Unmarshal(raw, &alerts) != nil {
		return 0, false
	}
	highest, found := sevInfo, false
	for _, alert := range alerts {
		if sev, ok := explicitSeverity(alert.Severity); ok {
			highest, found = min(highest, sev), true
		}
	}
	return highest, found
}

// syslogMessage is the header and the payload as JSON or CEF. The JSON
// carries the device's field values (FieldsFor); a CEF line has no place
// for keys of its own and leaves them out.
func syslogMessage(ctx context.Context, s *Service, t *Target, st SyslogSettings, deliveryID string, ev Event) ([]byte, error) {
	host := st.Hostname
	name, base, version := "NeoDesk", "", ""
	if s != nil {
		name, base, version = s.ServerName(), s.BaseURL(), s.Version()
	}
	if host == "" {
		host = headerField(name, 255)
	}
	at := ev.OccurredAt
	if at.IsZero() {
		at = httpx.TimeOf(time.Now())
	}
	ev = fileNamesFor(t, ev)
	sev := severityOf(ev)
	var body []byte
	switch st.Format {
	case "cef":
		body = []byte(cefLine(ev, version, sev))
	default:
		ev = s.FieldsFor(ctx, t, ev)
		var err error
		body, err = json.Marshal(Payload{Version: PayloadVersion, DeliveryID: deliveryID, Event: ev, Server: ServerRef{Name: name, URL: base}})
		if err != nil {
			return nil, errors.New("the event can't be encoded")
		}
	}
	pri := st.Facility*8 + sev
	if st.Header == syslogRFC3164 {
		return syslog3164(pri, at.Time, host, body), nil
	}
	head := fmt.Sprintf("<%d>1 %s %s %s - %s - ", pri, at.UTC().Format("2006-01-02T15:04:05.000000Z"),
		host, headerField(st.AppName, 48), headerField(string(ev.Type), 32))
	return append([]byte(head), body...), nil
}

func syslog3164(pri int, at time.Time, host string, body []byte) []byte {
	head := fmt.Sprintf("<%d>%s %s neodesk: ", pri, at.UTC().Format(time.Stamp), host) // formatscan:ok RFC 3164 TIMESTAMP field
	return append([]byte(head), body...)
}

// CheckWazuhSyslog checks the manager's TCP or UDP input address.
func CheckWazuhSyslog(g *Guard, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "tcp://") && !strings.HasPrefix(raw, "udp://") {
		return "", errors.New("Enter a tcp:// or udp:// address. Wazuh's syslog input does not support TLS.")
	}
	return (syslogPreset{}).CheckAddress(g, raw)
}

// SendWazuhSyslog sends encoded JSON through the syslog sender using
// RFC 3164 and a newline on TCP. The first unacknowledged line can retry.
func (s *Service) SendWazuhSyslog(ctx context.Context, address string, evs []Event, lines [][]byte) (int, Attempt) {
	c, err := dialSyslog(ctx, s.o.Guard, &Target{URL: address}, SyslogSettings{})
	if err != nil {
		return 0, Attempt{Err: err.Error()}
	}
	defer c.Close()
	host := headerField(s.ServerName(), 255)
	for i, line := range lines {
		if ctx.Err() != nil {
			return i, Attempt{Unattempted: true}
		}
		ev := evs[i]
		frame := syslog3164(16*8+severityOf(ev), ev.OccurredAt.Time, host, line)
		if err := c.write(frame, syslogNewline); err != nil {
			return i, Attempt{Err: err.Error(), Final: syslogSizeError(err)}
		}
	}
	return len(lines), Attempt{}
}

// headerField is s as a header field of RFC 5424: printable ASCII without
// spaces, at most n bytes, "-" when nothing is left.
func headerField(s string, n int) string {
	var b strings.Builder
	for i := 0; i < len(s) && b.Len() < n; i++ {
		c := s[i]
		if c == ' ' {
			c = '_'
		}
		if c >= 33 && c <= 126 {
			b.WriteByte(c)
		}
	}
	if b.Len() == 0 {
		return "-"
	}
	return b.String()
}

// CEF severities (0 to 10) of the syslog ones.
var cefSeverity = map[int]int{sevCritical: 10, sevWarning: 7, sevNotice: 5, sevInfo: 3}

// cefLine is an event as ArcSight's Common Event Format:
// CEF:0|NeoDesk|NeoDesk Server|version|type|subject|severity|extension.
// Audit entries carry the entry's fields, its chain number and hash.
func cefLine(ev Event, version string, severity int) string {
	if version == "" {
		version = "-"
	}
	subject := ev.Subject
	if subject == "" {
		subject = string(ev.Type)
	}
	var ext []string
	add := func(k, v string) {
		if v != "" {
			escaped := cefValue(v)
			switch k {
			case "msg":
				escaped = cefCutValue(escaped, 1023)
			case "cs1", "cs2", "cs3", "cs4", "cs5", "cs6":
				escaped = cefCutValue(escaped, 4000)
			}
			ext = append(ext, k+"="+escaped)
		}
	}
	// a custom field and its label, both only with a value
	custom := func(k, label, v string) {
		if v != "" {
			add(k+"Label", label)
			add(k, v)
		}
	}
	add("rt", strconv.FormatInt(ev.OccurredAt.UnixMilli(), 10))
	add("externalId", ev.ID)
	if ev.Device != nil {
		custom("cs4", "deviceId", ev.Device.ID)
		add("dhost", ev.Device.Name)
	}
	if a, ok := auditDataOf(ev); ok {
		add("act", a.Action)
		add("suser", a.Username)
		if a.UserID != nil {
			add("suid", strconv.FormatInt(*a.UserID, 10))
		}
		add("duser", a.TargetUsername)
		if a.TargetUserID != nil {
			add("duid", strconv.FormatInt(*a.TargetUserID, 10))
		}
		if a.IP != nil {
			if ip := net.ParseIP(*a.IP); ip != nil {
				add("src", ip.String())
			}
		}
		if a.Details != nil {
			add("msg", *a.Details)
		}
		if a.Seq > 0 {
			custom("cn1", "chainSeq", strconv.FormatInt(a.Seq, 10))
		}
		custom("cs1", "entryHash", a.Hash)
		custom("cs2", "prevHash", a.PrevHash)
	}
	if in, ok := signInDataOf(ev); ok {
		custom("cs3", "signInMethod", in.Method)
		custom("cs5", "secondFactor", in.SecondFactor)
		custom("cs6", "channel", in.Channel)
		if ev.Type == SignInSucceeded {
			add("outcome", "success")
		} else {
			add("outcome", "failure")
		}
	}
	cefEventDetails(ev, add, custom)
	add("request", ev.Link)
	return "CEF:0|NeoDesk|NeoDesk Server|" + cefHeader(version) + "|" + cefHeader(string(ev.Type)) + "|" + cefHeader(subject) + "|" +
		strconv.Itoa(cefSeverity[severity]) + "|" + strings.Join(ext, " ")
}

// cefEventDetails uses standard extension keys where they fit and
// labeled custom fields for NeoDesk IDs and event-specific data. cs4
// always holds the destination device ID when the event has one.
func cefEventDetails(ev Event, add func(string, string), custom func(string, string, string)) {
	d := ev.Data
	switch ev.Type {
	case AlertRaised, AlertAcknowledged, AlertSummary:
		custom("cs1", "ruleId", cefDataValue(d["rule_id"]))
		if ev.Type == AlertSummary {
			add("msg", cefDataValue(d["text"]))
			add("cnt", cefDataValue(d["count"]))
			custom("cs2", "alerts", cefDataValue(d["alerts"]))
		} else {
			add("msg", cefDataValue(d["message"]))
			add("suser", cefDataValue(d["acknowledged_by"]))
			if at, err := httpx.ParseTime(cefDataValue(d["triggered_at"])); err == nil {
				add("start", strconv.FormatInt(at.UnixMilli(), 10))
			}
			custom("cs2", "alertId", cefDataValue(d["alert_id"]))
			custom("cs3", "metric", cefDataValue(d["metric"]))
			custom("cs5", "reading", cefDataFields(d, "value", "op", "threshold", "field", "field_label", "date", "days", "days_left"))
			if ev.Type == AlertAcknowledged {
				custom("cs6", "alertSeverity", cefDataValue(d["severity"]))
			}
		}
	case TicketCreated, TicketChanged, TicketClosed, TicketCommented:
		message, actor := cefDataValue(d["description"]), cefDataValue(d["created_by"])
		details := []string{"created_by", "reporter", "source", "origin", "changed", "previous_status", "reopened", "comment"}
		if comment, ok := d["comment"].(map[string]any); ok {
			message, actor = cefDataValue(comment["body"]), cefDataValue(comment["author"])
			comment = maps.Clone(comment)
			delete(comment, "body")
			d = maps.Clone(d)
			d["comment"] = comment
			details = append(details, "description")
		}
		add("msg", message)
		add("suser", actor)
		add("duser", cefDataValue(d["assigned_to"]))
		custom("cs1", "ticketId", cefDataValue(d["id"]))
		custom("cs2", "status", cefDataValue(d["status"]))
		custom("cs3", "priority", cefDataValue(d["priority"]))
		custom("cs5", "category", cefDataValue(d["category"]))
		custom("cs6", "ticketDetails", cefDataFields(d, details...))
	case SessionStarted, SessionEnded:
		add("suser", cefDataValue(d["username"]))
		add("shost", cefDataValue(d["from_name"]))
		custom("cs1", "sessionId", cefDataValue(d["session_id"]))
		custom("cs2", "sourceDeviceId", cefDataValue(d["from_id"]))
		custom("cs3", "transport", cefDataValue(d["transport"]))
		if ip := net.ParseIP(cefDataValue(d["from_ip"])); ip != nil {
			add("src", ip.String())
		}
		add("destinationServiceName", cefDataValue(d["target"]))
		custom("cs5", "sessionKind", cefDataValue(d["kind"]))
		custom("cs6", "relay", cefDataValue(d["relay"]))
		custom("flexString1", "recordingId", cefDataValue(d["recording_id"]))
		custom("flexString2", "unattended", cefDataValue(d["unattended"]))
		if ev.Type == SessionEnded {
			custom("cn1", "durationSeconds", cefDataValue(d["duration_seconds"]))
			custom("cn2", "tunnelConnections", cefDataValue(d["connections"]))
			add("reason", cefDataValue(d["reason"]))
		}
	case SessionFileTransfer, SessionAlarm, SessionRefused:
		if ip := net.ParseIP(cefDataValue(d["from_ip"])); ip != nil {
			add("src", ip.String())
		}
		custom("cs2", "sourceDeviceId", cefDataValue(d["from_id"]))
		switch ev.Type {
		case SessionFileTransfer:
			add("shost", cefDataValue(d["from_name"]))
			custom("cs3", "direction", cefDataValue(d["direction"]))
			add("filePath", cefDataValue(d["path"]))
			add("fname", cefDataValue(d["file_name"]))
			add("fsize", cefDataValue(d["size_bytes"]))
			custom("cn2", "fileCount", cefDataValue(d["file_count"]))
			custom("cs5", "reportedBy", cefDataValue(d["reported_by"]))
		case SessionAlarm:
			add("act", cefDataValue(d["alarm"]))
			add("msg", cefDataValue(d["details"]))
			custom("cs5", "reportedBy", cefDataValue(d["reported_by"]))
		case SessionRefused:
			add("reason", cefDataValue(d["reason"]))
			custom("cs3", "feature", cefDataValue(d["feature"]))
			custom("cn2", "suppressed", cefDataValue(d["suppressed"]))
			add("outcome", "failure")
		}
	case SecurityAddressBlocked, SecurityBannedDevice, SecurityKeyMismatch, SecurityRateLimited, SecurityRelayRefused,
		SecurityNewDevice, SecurityJoinRequestWaiting, SecurityDeviceTokenRefused:
		if ip := net.ParseIP(cefDataValue(d["from_ip"])); ip != nil {
			add("src", ip.String())
		}
		add("reason", cefDataValue(d["reason"]))
		custom("cs2", "claimedDeviceId", cefDataValue(d["claimed_id"]))
		custom("cs3", "relayNode", cefDataValue(d["node_id"]))
		custom("cs5", "reportedBy", cefDataValue(d["reported_by"]))
		// a summary keeps its type's outcome and says it is one
		custom("cs6", "summary", cefDataValue(d["summary"]))
		custom("cn1", "count", cefDataValue(d["count"]))
		custom("cn2", "suppressed", cefDataValue(d["suppressed"]))
		custom("cn3", "waitingSeconds", cefDataValue(d["waiting_seconds"]))
		// a refusal failed; a new device or a waiting join is no failure
		if ev.Type != SecurityNewDevice && ev.Type != SecurityJoinRequestWaiting {
			add("outcome", "failure")
		}
	case SecurityRaisedRoleUsed, SecuritySessionSweep, SecurityFirstFleetTask, SecurityAuditChainBroken:
		add("suser", cefDataValue(d["username"]))
		add("suid", cefDataValue(d["user_id"]))
		add("reason", cefDataValue(d["reason"]))
		custom("cs1", "taskId", cefDataValue(d["task_id"]))
		custom("cs2", "fromRole", cefDataValue(d["from_role"]))
		custom("cs3", "toRole", cefDataValue(d["to_role"]))
		custom("cs5", "task", cefDataValue(d["task"]))
		custom("cn1", "minutes", cefDataValue(d["minutes"]))
		custom("cn2", "deviceCount", cefDataValue(d["device_count"]))
		custom("cn3", "chainNumber", cefDataValue(d["seq"]))
	case FleetTaskStarted, FleetRunFinished:
		custom("cs1", "taskId", cefDataValue(d["task_id"]))
		custom("cs2", "taskType", cefDataValue(d["type"]))
		custom("cs3", "runId", cefDataValue(d["run_id"]))
		custom("cs5", "task", cefDataValue(d["task"]))
		add("fileHash", cefDataValue(d["script_sha256"]))
		add("suser", cefDataValue(d["started_by"]))
		custom("cn2", "deviceCount", cefDataValue(d["device_count"]))
		custom("cn3", "exitCode", cefDataValue(d["exit_code"]))
		if status := cefDataValue(d["status"]); status != "" {
			custom("cs6", "status", status)
			if status == "success" {
				add("outcome", "success")
			} else {
				add("outcome", "failure")
			}
		}
	}
}

func cefDataFields(data map[string]any, keys ...string) string {
	out := make(map[string]any)
	for _, key := range keys {
		if v := data[key]; v != nil && v != "" {
			out[key] = v
		}
	}
	if len(out) == 0 {
		return ""
	}
	return cefDataValue(out)
}

func cefDataValue(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return ""
		}
		return string(raw)
	}
}

// auditDataOf reads an event's "audit" data, as made or as read back from
// the queue's JSON.
func auditDataOf(ev Event) (AuditData, bool) {
	switch a := ev.Data["audit"].(type) {
	case AuditData:
		return a, true
	case nil:
		return AuditData{}, false
	default:
		raw, err := json.Marshal(a)
		if err != nil {
			return AuditData{}, false
		}
		var out AuditData
		if json.Unmarshal(raw, &out) != nil {
			return AuditData{}, false
		}
		return out, true
	}
}

// signInDataOf reads an event's "signin" data.
func signInDataOf(ev Event) (SignIn, bool) {
	switch v := ev.Data["signin"].(type) {
	case SignIn:
		return v, true
	case nil:
		return SignIn{}, false
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return SignIn{}, false
		}
		var out SignIn
		if json.Unmarshal(raw, &out) != nil {
			return SignIn{}, false
		}
		return out, true
	}
}

var cefHeaderEscape = strings.NewReplacer(`\`, `\\`, `|`, `\|`)
var cefValueEscape = strings.NewReplacer(`\`, `\\`, `=`, `\=`)

func cefPrintable(s string) string {
	return strings.Map(func(r rune) rune {
		if (r < 0x20 && r != '\t') || r == 0x7f || r == '\u0085' || r == '\u2028' || r == '\u2029' {
			return ' '
		}
		return r
	}, s)
}

func cefHeader(s string) string { return cefHeaderEscape.Replace(cefPrintable(s)) }
func cefValue(s string) string  { return cefValueEscape.Replace(cefPrintable(s)) }

// cefCutValue includes the ellipsis in the byte limit. Keep whole UTF-8
// runes and whole CEF escape sequences, so the ellipsis itself is literal.
func cefCutValue(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	const marker = "…"
	end := maxBytes - len(marker)
	for !utf8.RuneStart(s[end]) {
		end--
	}
	escapeStart := end
	for escapeStart > 0 && s[escapeStart-1] == '\\' {
		escapeStart--
	}
	if (end-escapeStart)%2 != 0 {
		end--
	}
	return s[:end] + marker
}
