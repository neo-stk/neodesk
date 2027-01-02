package api

import (
	"fmt"
	"log"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/internal/clientaddr"
)

// ProtectedAddresses are the hosts and addresses Wazuh's active response
// must never drop or route away for a device, each with its reason: the
// server's own interface addresses, the endpoints its clients reach (API,
// signal and relay hosts), every relay node, and the device's own public
// address as the server sees it. Host names are given as such; the
// caller resolves them. An error says that the list can't be known in
// full; the caller then leaves every address alone, and the log says so.
func (s *Server) ProtectedAddresses(deviceID string) (map[string]string, error) {
	out, err := s.protectedAddresses(deviceID)
	s.noteProtected(err, time.Now())
	return out, err
}

// unprotectedLogEvery is the shortest time between two log lines about
// protected addresses that can't be read.
const unprotectedLogEvery = time.Hour

// noteProtected logs that the protected addresses can't be read: the first
// time, then once an hour, and once more when they can be read again.
func (s *Server) noteProtected(err error, now time.Time) {
	last := s.response.unprotected.Load()
	if err == nil {
		if last != 0 && s.response.unprotected.CompareAndSwap(last, 0) {
			log.Printf("[response] the addresses this server must leave alone can be read again")
		}
		return
	}
	if (last == 0 || now.Sub(time.Unix(0, last)) >= unprotectedLogEvery) && s.response.unprotected.CompareAndSwap(last, now.UnixNano()) {
		log.Printf("[response] no address is banned or blocked, because the ones this server must leave alone can't be read: %v", err)
	}
}

func (s *Server) protectedAddresses(deviceID string) (map[string]string, error) {
	out := map[string]string{}
	add := func(raw, why string) {
		if h := endpointHost(raw); h != "" {
			if _, ok := out[h]; !ok {
				out[h] = why
			}
		}
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, fmt.Errorf("read this server's addresses: %w", err)
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			add(n.IP.String(), "neodesk_server")
		}
	}
	if fn := s.response.endpoints.Load(); fn != nil {
		if ep, ok := (*fn)(); ok {
			add(ep.API, "neodesk_server")
			add(ep.IDServer, "signal_host")
			add(ep.Relay, "relay_host")
		}
	}
	nodes, err := s.db.ListRelayNodes("")
	if err != nil {
		return nil, fmt.Errorf("read the relay nodes: %w", err)
	}
	for _, n := range nodes {
		add(n.PublicAddr, "relay_node")
		add(n.LANAddr, "relay_node")
	}
	if deviceID == "" {
		return out, nil
	}
	peer, err := s.db.GetPeer(deviceID)
	if err != nil {
		return nil, fmt.Errorf("read device %s: %w", deviceID, err)
	}
	if peer != nil {
		if ip := clientaddr.ParseIP(peer.IP); ip != nil {
			add(ip.String(), "device_address")
		}
	}
	return out, nil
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
