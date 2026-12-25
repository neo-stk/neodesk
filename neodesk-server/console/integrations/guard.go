package integrations

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/ssrfguard"
)

// BlockedError is the refusal of an outgoing address. Its message can be
// shown to the person who typed the address.
type BlockedError struct{ Message string }

func (e *BlockedError) Error() string { return e.Message }

// IsBlocked reports whether err is (or wraps) a refusal of the guard.
func IsBlocked(err error) bool {
	var b *BlockedError
	return errors.As(err, &b)
}

// blockedNames are refused by name, before any lookup.
var blockedNames = map[string]bool{
	"localhost":                true,
	"localhost.localdomain":    true,
	"metadata.google.internal": true,
	"metadata.goog":            true,
}

// metadataAddrs are the cloud metadata services outside the link-local
// ranges: Alibaba Cloud and AWS over IPv6.
var metadataAddrs = []netip.Prefix{
	netip.MustParsePrefix("100.100.100.200/32"),
	netip.MustParsePrefix("fd00:ec2::254/128"),
}

// Guard decides which addresses integrations may connect to: the rule of
// the remote targets (RDP and VNC). Loopback, link-local (169.254.0.0/16
// with the metadata service of most clouds, fe80::/10), multicast,
// unspecified (0.0.0.0/8, ::) and the other cloud metadata addresses are
// refused; private ranges are allowed, because ticket and inventory
// systems usually sit on the LAN. An IPv4 address written inside an IPv6
// one counts as that IPv4 address.
//
// The check runs on the address a connection actually goes to, in the
// dialer, so a name that resolves elsewhere the second time, and a
// redirect, are checked too. Proxies from the environment are not used:
// the guard could not see where a proxy connects.
type Guard struct {
	// AllowLoopback lets loopback addresses through. Only tests set it,
	// for servers of net/http/httptest; the console never does.
	AllowLoopback bool
}

// DefaultGuard is the guard the console uses.
var DefaultGuard = &Guard{}

// BlockedAddr reports whether a connection to addr must be refused.
func (g *Guard) BlockedAddr(addr netip.Addr) bool {
	addr = ssrfguard.EmbeddedIPv4(addr.WithZone(""))
	if !addr.IsValid() || addr.IsUnspecified() || addr.IsMulticast() ||
		addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsInterfaceLocalMulticast() {
		return true
	}
	if addr.Is4() && addr.As4()[0] == 0 {
		return true // 0.0.0.0/8 reaches this machine
	}
	if addr.Is4() && addr.As4()[0] >= 224 {
		return true // multicast and the reserved 240.0.0.0/4, broadcast
	}
	if addr.IsLoopback() && !g.AllowLoopback {
		return true
	}
	for _, p := range metadataAddrs {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func refused(host string) *BlockedError {
	return &BlockedError{Message: fmt.Sprintf("The address %s is not allowed: loopback, link-local, multicast and unspecified addresses and cloud metadata services are refused.", host)}
}

// CheckHost refuses a host name or address that is blocked by name or,
// when it is an address, by range. Names are checked again, with every
// address they resolve to, when a connection is made.
func (g *Guard) CheckHost(host string) error {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	if h == "" {
		return &BlockedError{Message: "The address has no host."}
	}
	if blockedNames[h] || strings.HasSuffix(h, ".localhost") {
		if !(g.AllowLoopback && (h == "localhost" || strings.HasSuffix(h, ".localhost"))) {
			return refused(host)
		}
	}
	if addr, err := netip.ParseAddr(h); err == nil && g.BlockedAddr(addr) {
		return refused(host)
	}
	return nil
}

// CheckURL parses an address people typed for an integration: http or
// https, a host, no user name or password in it (they would end up in
// logs), and a host the guard allows.
func (g *Guard) CheckURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return nil, &BlockedError{Message: "Enter a full address that starts with https:// or http://."}
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, &BlockedError{Message: "Only https:// and http:// addresses are allowed."}
	}
	if u.User != nil {
		return nil, &BlockedError{Message: "Put user names and passwords in the headers or the credentials, not in the address."}
	}
	if err := g.CheckHost(u.Hostname()); err != nil {
		return nil, err
	}
	return u, nil
}

// control refuses a connection to a blocked address, after the name was
// resolved: what the dialer is about to connect to.
func (g *Guard) control(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return refused(address)
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || g.BlockedAddr(addr) {
		return refused(host)
	}
	return nil
}

// Dialer is a net.Dialer that refuses blocked addresses, for integrations
// that speak something other than HTTP (IMAP, SMTP).
func (g *Guard) Dialer(timeout time.Duration) *net.Dialer {
	return &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second, Control: g.control}
}

// DialContext checks the host by name and connects through Dialer.
func (g *Guard) DialContext(ctx context.Context, network, address string, timeout time.Duration) (net.Conn, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	if err := g.CheckHost(host); err != nil {
		return nil, err
	}
	return g.Dialer(timeout).DialContext(ctx, network, address)
}

// MaxRedirects is how many redirects an integration's request follows.
const MaxRedirects = 3

// HTTPClient is a client whose every connection, redirects included, goes
// through the guard. It sends no proxy and follows at most MaxRedirects
// redirects, each to an http or https address the guard allows.
func (g *Guard) HTTPClient(timeout time.Duration) *http.Client {
	tr := &http.Transport{
		Proxy:                 nil,
		DialContext:           g.Dialer(10 * time.Second).DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
		MaxIdleConns:          20,
		IdleConnTimeout:       60 * time.Second,
		ForceAttemptHTTP2:     true,
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > MaxRedirects {
				return errors.New("too many redirects")
			}
			if _, err := g.CheckURL(req.URL.String()); err != nil {
				return err
			}
			return nil
		},
	}
}
