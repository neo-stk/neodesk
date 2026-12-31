// Package httpx holds the HTTP plumbing every console package shares: how
// the client's address and scheme are derived, JSON answers and body limits.
package httpx

import (
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/clientaddr"
)

// TrustProxy decides which hops in front of the console may speak for the
// client. It follows the TRUST_PROXY setting of the console:
//
//	unset, false, 0, no, n, off  trust nobody: the socket address is the client
//	true, 1, yes, y, on          trust one hop
//	a number n                   trust n hops
//	loopback, linklocal, uniquelocal, addresses or CIDR ranges, comma separated
//	                             trust hops whose address is in the list
//
// A hop count alone says nothing about who the first hop is: whoever
// connects may speak for the client. TRUSTED_PROXIES names the proxies'
// addresses (From, OnlyFrom).
type TrustProxy struct {
	hops int
	nets []*net.IPNet
	// from are the addresses a connection must come from for a hop count
	// to count; empty takes every one
	from []*net.IPNet
}

// From is tp with a hop count that counts only for connections from one of
// proxies (TRUSTED_PROXIES). Without any it stays as it is, and so does a
// list of addresses.
func (tp TrustProxy) From(proxies []*net.IPNet) TrustProxy {
	if tp.hops > 0 {
		tp.from = proxies
	}
	return tp
}

// OnlyFrom is tp for a port anybody may reach: a hop count without the
// proxies' addresses trusts nobody there, as on the server's API port.
func (tp TrustProxy) OnlyFrom() TrustProxy {
	if tp.hops > 0 && len(tp.from) == 0 {
		return TrustProxy{}
	}
	return tp
}

var namedRanges = map[string][]string{
	"loopback":    {"127.0.0.1/8", "::1/128"},
	"linklocal":   {"169.254.0.0/16", "fe80::/10"},
	"uniquelocal": {"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7"},
}

// ParseTrustProxy reads a TRUST_PROXY value.
func ParseTrustProxy(raw string) (TrustProxy, error) {
	trimmed := strings.TrimSpace(raw)
	switch strings.ToLower(trimmed) {
	case "", "false", "0", "no", "n", "off":
		return TrustProxy{}, nil
	case "true", "1", "yes", "y", "on":
		return TrustProxy{hops: 1}, nil
	}
	if n, err := strconv.Atoi(trimmed); err == nil && strconv.Itoa(n) == trimmed {
		if n < 0 {
			n = 0
		}
		return TrustProxy{hops: n}, nil
	}
	var tp TrustProxy
	for _, part := range strings.Split(trimmed, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		ranges, ok := namedRanges[strings.ToLower(part)]
		if !ok {
			ranges = []string{part}
		}
		for _, cidr := range ranges {
			ipnet, err := parseRange(cidr)
			if err != nil {
				return TrustProxy{}, fmt.Errorf("trust proxy %q: %w", part, err)
			}
			tp.nets = append(tp.nets, ipnet)
		}
	}
	return tp, nil
}

func parseRange(s string) (*net.IPNet, error) {
	if !strings.Contains(s, "/") {
		ip := net.ParseIP(s)
		if ip == nil {
			return nil, fmt.Errorf("invalid IP address: %s", s)
		}
		bits := 128
		if ip.To4() != nil {
			bits = 32
		}
		return &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)}, nil
	}
	_, ipnet, err := net.ParseCIDR(s)
	if err != nil {
		return nil, fmt.Errorf("invalid range: %s", s)
	}
	return ipnet, nil
}

// Ranges are the trusted proxies' ranges, as CIDR; none for a hop count.
func (tp TrustProxy) Ranges() []string {
	out := make([]string, 0, len(tp.nets))
	for _, n := range tp.nets {
		out = append(out, n.String())
	}
	return out
}

// Enabled reports whether any hop is trusted.
func (tp TrustProxy) Enabled() bool { return tp.hops > 0 || len(tp.nets) > 0 }

// trusts reports whether the hop with this address, i hops away from the
// console (0 is the socket), may speak for the hop before it.
func (tp TrustProxy) trusts(addr string, i int) bool {
	if tp.hops > 0 {
		return i < tp.hops && (i > 0 || len(tp.from) == 0 || inRanges(addr, tp.from))
	}
	return inRanges(addr, tp.nets)
}

func inRanges(addr string, nets []*net.IPNet) bool {
	ip := net.ParseIP(addr)
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// SocketIP is the address of the connection, without the port.
func SocketIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// ClientIP is the client's address: the socket address, or with trusted
// proxies the first address in the chain (socket, then X-Forwarded-For from
// right to left) that is not a trusted hop. When every hop is trusted it is
// the leftmost address. The API server takes its client address with the
// same rule (clientaddr.Rightmost).
func (tp TrustProxy) ClientIP(r *http.Request) string {
	socket := SocketIP(r)
	if !tp.Enabled() {
		return socket
	}
	return clientaddr.Rightmost(socket, clientaddr.Forwarded(r.Header), tp.trusts)
}

// Scheme is "https" when the connection is TLS. Behind a trusted proxy it
// is the first value of X-Forwarded-Proto exactly as sent, so only a
// lower-case "https" counts as secure. "http" otherwise.
func (tp TrustProxy) Scheme(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	if !tp.Enabled() || !tp.trusts(SocketIP(r), 0) {
		return "http"
	}
	proto := r.Header.Get("X-Forwarded-Proto")
	if i := strings.IndexByte(proto, ','); i >= 0 {
		proto = proto[:i]
	}
	if proto = strings.TrimSpace(proto); proto != "" {
		return proto
	}
	return "http"
}

// TrustsSocket reports whether the hop the request came from directly is
// a proxy the console trusts.
func (tp TrustProxy) TrustsSocket(r *http.Request) bool {
	return tp.Enabled() && tp.trusts(SocketIP(r), 0)
}

// Host is the host the client asked for: X-Forwarded-Host from a trusted
// proxy, the Host header otherwise.
func (tp TrustProxy) Host(r *http.Request) string {
	if tp.Enabled() && tp.trusts(SocketIP(r), 0) {
		host := r.Header.Get("X-Forwarded-Host")
		if i := strings.IndexByte(host, ','); i >= 0 {
			host = host[:i]
		}
		if host = strings.TrimSpace(host); host != "" {
			return host
		}
	}
	return r.Host
}
