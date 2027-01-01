package api

import (
	"net"
	"net/url"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/clientaddr"
)

// ProtectedAddresses are the hosts and addresses Wazuh's active response
// must never drop or route away for a device, each with its reason: the
// server's own interface addresses, the endpoints its clients reach (API,
// signal and relay hosts), every relay node, and the device's own public
// address as the server sees it. Host names are given as such; the
// caller resolves them.
func (s *Server) ProtectedAddresses(deviceID string) map[string]string {
	out := map[string]string{}
	add := func(raw, why string) {
		if h := endpointHost(raw); h != "" {
			if _, ok := out[h]; !ok {
				out[h] = why
			}
		}
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok {
				add(n.IP.String(), "neodesk_server")
			}
		}
	}
	if fn := s.response.endpoints.Load(); fn != nil {
		if ep, ok := (*fn)(); ok {
			add(ep.API, "neodesk_server")
			add(ep.IDServer, "signal_host")
			add(ep.Relay, "relay_host")
		}
	}
	if nodes, err := s.db.ListRelayNodes(""); err == nil {
		for _, n := range nodes {
			add(n.PublicAddr, "relay_node")
			add(n.LANAddr, "relay_node")
		}
	}
	if peer, err := s.db.GetPeer(deviceID); err == nil && peer != nil {
		if ip := clientaddr.ParseIP(peer.IP); ip != nil {
			add(ip.String(), "device_address")
		}
	}
	return out
}

// endpointHost is the host of a URL, a host:port or a bare host; "" for
// none.
func endpointHost(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.Contains(raw, "://") {
		if u, err := url.Parse(raw); err == nil {
			return strings.ToLower(u.Hostname())
		}
		return ""
	}
	if host, _, err := net.SplitHostPort(raw); err == nil {
		raw = host
	}
	return strings.ToLower(strings.Trim(raw, "[]"))
}
