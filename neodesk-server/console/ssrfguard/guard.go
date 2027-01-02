// Package ssrfguard decides whether the console may open a connection to
// a host or fetch a URL that a signed-in person named: the checks of
// lib/ssrfGuard.js, with its messages.
//
// An address is parsed and refused by its range (IsBlockedIP); a name is
// resolved once and every address it resolves to is checked the same way.
// Nothing here opens a connection. A caller that connects goes to the
// addresses that were checked (CheckHost, CheckHTTPURL), so a name that
// answers with another address the second time cannot lead it elsewhere.
package ssrfguard

import (
	"context"
	"net/netip"
	"strings"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/weburl"
)

// Options say how strict a check is.
type Options struct {
	// AllowPrivate lets the private ranges through (10.0.0.0/8,
	// 172.16.0.0/12, 192.168.0.0/16, 100.64.0.0/10, 198.18.0.0/15, the
	// unique local and the site-local IPv6 addresses), for the network
	// tools of an administrator. Loopback, link-local, 0.0.0.0/8, :: and
	// the cloud metadata services stay blocked: a connection to 0.0.0.0 or
	// :: reaches the machine itself.
	AllowPrivate bool
}

// BlockedError is the refusal of a check (SsrfBlockedError). Its message
// goes to the client as it is.
type BlockedError struct{ Message string }

func (e *BlockedError) Error() string { return e.Message }

func blocked(message string) *BlockedError {
	return &BlockedError{Message: message}
}

// blockedHostnames are refused by name, before any lookup.
var blockedHostnames = map[string]bool{
	"localhost":                true,
	"localhost.localdomain":    true,
	"metadata.google.internal": true,
	"metadata.goog":            true,
}

// The ranges the guard refuses. alwaysBlocked holds even for the network
// tools of an administrator; it has the metadata services of AWS over
// IPv6 (fd00:ec2::254) and of Alibaba Cloud (100.100.100.200), which lie
// in private ranges.
var (
	alwaysBlocked = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("100.100.100.200/32"),
		netip.MustParsePrefix("::/128"),
		netip.MustParsePrefix("::1/128"),
		netip.MustParsePrefix("fe80::/10"),
		netip.MustParsePrefix("fd00:ec2::/32"),
	}
	privateRanges = []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.168.0.0/16"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("fc00::/7"),
		netip.MustParsePrefix("fec0::/10"),
	}
)

// The IPv6 ranges whose addresses carry an IPv4 address that a gateway
// reaches for them: NAT64 (64:ff9b::/96 and the local-use 64:ff9b:1::/48,
// the IPv4 address in the last 32 bits), IPv4-translated addresses
// (::ffff:0:0:0/96, the same) and 6to4 (2002::/16, the IPv4 address in the
// 32 bits after the first 16).
var (
	nat64          = netip.MustParsePrefix("64:ff9b::/96")
	nat64LocalUse  = netip.MustParsePrefix("64:ff9b:1::/48")
	ipv4Translated = netip.MustParsePrefix("::ffff:0:0:0/96")
	sixToFour      = netip.MustParsePrefix("2002::/16")
)

// IsBlockedIP reports whether an address, as text, must not be reached
// (isBlockedIp). The address is parsed and its range decides, however it
// is written: "0:0:0:0:0:0:0:1" is ::1, and an IPv4 address inside an
// IPv6 one, mapped (::ffff:7f00:1, ::ffff:127.0.0.1), compatible
// (::127.0.0.1), translated (::ffff:0:7f00:1), NAT64 (64:ff9b::7f00:1) or
// 6to4 (2002:7f00:1::), counts as that IPv4 address. A zone does not
// matter. Text that is no address is blocked.
//
//	0.0.0.0/8, 127.0.0.0/8, 169.254.0.0/16,
//	100.100.100.200, ::, ::1, fe80::/10,
//	fd00:ec2::/32                                      always
//	10.0.0.0/8, 172.16.0.0/12, 192.168.0.0/16,
//	100.64.0.0/10, 198.18.0.0/15, fc00::/7,
//	fec0::/10                                          unless AllowPrivate
func IsBlockedIP(ip string, opts Options) bool {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return true
	}
	addr = EmbeddedIPv4(addr.WithZone(""))
	for _, r := range alwaysBlocked {
		if r.Contains(addr) {
			return true
		}
	}
	if opts.AllowPrivate {
		return false
	}
	for _, r := range privateRanges {
		if r.Contains(addr) {
			return true
		}
	}
	return false
}

// EmbeddedIPv4 is the IPv4 address an IPv6 address carries: in its last 32
// bits for a mapped address (::ffff:0:0/96), a compatible one (::/96,
// without :: and ::1), a translated one and the two NAT64 ranges, and in
// bits 16 to 47 for a 6to4 address. It is the address itself otherwise.
func EmbeddedIPv4(addr netip.Addr) netip.Addr {
	if addr.Is4In6() {
		return addr.Unmap()
	}
	if !addr.Is6() || addr.IsUnspecified() || addr.IsLoopback() {
		return addr
	}
	b := addr.As16()
	switch {
	case sixToFour.Contains(addr):
		return netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]})
	case nat64.Contains(addr), nat64LocalUse.Contains(addr), ipv4Translated.Contains(addr):
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
	}
	for _, octet := range b[:12] {
		if octet != 0 {
			return addr
		}
	}
	return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]})
}

// normalizeHostname trims a host name, lowers its letters and takes the
// square brackets off an IPv6 literal. A name with letters outside ASCII is
// written as it is looked up, with "xn--" labels, so "\uff11\uff12\uff17.0.0.1"
// is seen as 127.0.0.1 here and not only by the resolver.
func normalizeHostname(host string) string {
	h := httpx.LowerASCII(httpx.TrimJS(host))
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") && len(h) >= 2 {
		h = h[1 : len(h)-1]
	}
	if !strings.Contains(h, "%") && International(h) {
		if name, ok := weburl.Host(h); ok {
			return name
		}
	}
	return h
}

// International reports whether a host has letters outside ASCII. SafeHostname
// answers such a name with "xn--" labels when it is a host name; who judges or
// hands on a name takes that form, never the typed one.
func International(host string) bool {
	return strings.ContainsFunc(host, func(r rune) bool { return r >= utf8.RuneSelf })
}

// SafeHostname checks a host name or address without resolving it
// (assertSafeHostname) and returns it normalized: trimmed, in lower case,
// without the brackets of an IPv6 literal.
//
//	""                         Missing hostname
//	localhost and the like     Blocked hostname: <name>
//	a blocked address          Blocked IP address: <address>
func SafeHostname(host string, opts Options) (string, error) {
	clean := normalizeHostname(host)
	if clean == "" {
		return "", blocked("Missing hostname")
	}
	// A name may end in a dot, which says that it is complete
	if name := strings.TrimSuffix(clean, "."); blockedHostnames[name] {
		return "", blocked("Blocked hostname: " + name)
	}
	if IsIP(clean) != 0 && IsBlockedIP(clean, opts) {
		return "", blocked("Blocked IP address: " + clean)
	}
	return clean, nil
}

// LookupFunc resolves a host name to all of its addresses, as text and in
// the order the system gave them: dns.lookup(host, { all: true, verbatim:
// true }). The text of its error ends the message of a failed lookup.
type LookupFunc func(ctx context.Context, host string) ([]string, error)

// Guard checks names that need a lookup.
type Guard struct {
	// Lookup resolves names. nil means SystemLookup.
	Lookup LookupFunc
}

func (g *Guard) lookup(ctx context.Context, host string) ([]string, error) {
	if g != nil && g.Lookup != nil {
		return g.Lookup(ctx, host)
	}
	return SystemLookup(ctx, host)
}

// Host is a host that passed the guard.
type Host struct {
	// Name is the host trimmed, in lower case, without the brackets of an
	// IPv6 literal.
	Name string
	// Addresses are the addresses that were checked: the address itself
	// for a literal, every address of a name in the order the resolver
	// gave them. A connection to the host goes to one of these, never to
	// the name: looked up again, a name may answer with another address.
	Addresses []string
}

// CheckHost is SafeHostname followed, for a name, by one lookup
// (assertSafeResolvedHost): every address the name resolves to must pass
// IsBlockedIP. An address literal is not looked up.
//
//	the lookup fails           DNS lookup failed for <name>: <error>
//	no addresses               No DNS records for <name>
//	a blocked address          Hostname <name> resolves to blocked address <address>
func (g *Guard) CheckHost(ctx context.Context, host string, opts Options) (Host, error) {
	clean, err := SafeHostname(host, opts)
	if err != nil {
		return Host{}, err
	}
	if IsIP(clean) != 0 {
		return Host{Name: clean, Addresses: []string{clean}}, nil
	}
	records, err := g.lookup(ctx, clean)
	if err != nil {
		return Host{}, blocked("DNS lookup failed for " + clean + ": " + err.Error())
	}
	if len(records) == 0 {
		return Host{}, blocked("No DNS records for " + clean)
	}
	for _, address := range records {
		if IsBlockedIP(address, opts) {
			return Host{}, blocked("Hostname " + clean + " resolves to blocked address " + address)
		}
	}
	return Host{Name: clean, Addresses: records}, nil
}

// SafeResolvedHost is CheckHost for a caller that connects to nothing: it
// returns the host's name only.
func (g *Guard) SafeResolvedHost(ctx context.Context, host string, opts Options) (string, error) {
	checked, err := g.CheckHost(ctx, host, opts)
	return checked.Name, err
}

// SafeHTTPURL checks a URL before the console fetches it
// (assertSafeHttpUrl) and returns it parsed. Fetch URL.Href, not the
// text that came in: the two can differ in what a host is.
//
//	""                         URL is required
//	does not parse             Invalid URL
//	not http or https          Only http and https URLs are allowed
//	user name or password      Credentials in URL are not allowed
//
// and then the refusals of CheckHost for the host.
func (g *Guard) SafeHTTPURL(ctx context.Context, raw string, opts Options) (*weburl.URL, error) {
	parsed, _, err := g.CheckHTTPURL(ctx, raw, opts)
	return parsed, err
}

// CheckHTTPURL is SafeHTTPURL that also returns the addresses the host of
// the URL was checked at, for a caller that connects to them.
func (g *Guard) CheckHTTPURL(ctx context.Context, raw string, opts Options) (*weburl.URL, Host, error) {
	if raw == "" {
		return nil, Host{}, blocked("URL is required")
	}
	parsed, ok := weburl.Parse(raw)
	if !ok {
		return nil, Host{}, blocked("Invalid URL")
	}
	if parsed.Protocol != "http:" && parsed.Protocol != "https:" {
		return nil, Host{}, blocked("Only http and https URLs are allowed")
	}
	if parsed.Username != "" || parsed.Password != "" {
		return nil, Host{}, blocked("Credentials in URL are not allowed")
	}
	checked, err := g.CheckHost(ctx, parsed.Hostname, opts)
	if err != nil {
		return nil, Host{}, err
	}
	return parsed, checked, nil
}

// SafeMonitoringURL is SafeHTTPURL for the network tools of an
// administrator: private addresses are allowed (assertSafeMonitoringUrl).
func (g *Guard) SafeMonitoringURL(ctx context.Context, raw string) (*weburl.URL, error) {
	return g.SafeHTTPURL(ctx, raw, Options{AllowPrivate: true})
}
