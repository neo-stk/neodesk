package api

import (
	"context"
	"fmt"
	"log"
	"net"
	"strings"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/clientaudit"
	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// Responses on the server itself (PLAN D4): a correlation alert of
// Wazuh about this installation's own events, which came through its own
// transport (the console checks that), bans the address it names through
// the blocklist, for a time. The blocklist keeps devices and desktop
// clients behind the address off signal, the relay, CDAP and Mesh; it
// doesn't touch console sign-ins. A ban made this way is in the log of
// automatic responses (kind address_ban, with its end), and the response
// sweep lifts it at its end, unless a person changed the entry meanwhile
// (its reason no longer starts with autoBanReason).

// autoBanReason starts the blocklist reason of a ban a rule made.
const autoBanReason = "Banned by rule until "

// The bounds of a ban's length.
const (
	AutoBanMinutesDefault = 60
	AutoBanMinutesMax     = 7 * 24 * 60
)

// addressInUse is how far back a device's or a desktop client's
// connection makes its address one a rule only proposes to ban.
const addressInUse = 24 * time.Hour

// AddressBan is a ban a rule asks for.
type AddressBan struct {
	IP      string
	Minutes int
	// Source names the rule ("wazuh:117900"), SourceName its words
	Source     string
	SourceName string
	Alert      string
	// Protected are addresses or ranges the console knows are never
	// banned, each with its reason: its trusted proxies, the Wazuh
	// managers
	Protected map[string]string
}

// notBannable is an address no ban names: loopback, unspecified,
// multicast, private, link-local, shared or broadcast.
func notBannable(ip net.IP) bool {
	return ip.IsLoopback() || ip.IsUnspecified() || ip.IsMulticast() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || sharedNet.Contains(ip) || ip.Equal(net.IPv4bcast)
}

// The IPv6 forms that carry an IPv4 address: NAT64 (64:ff9b::/96) and 6to4
// (2002::/16).
var (
	nat64Net = &net.IPNet{IP: net.ParseIP("64:ff9b::"), Mask: net.CIDRMask(96, 128)}
	sixTo4   = &net.IPNet{IP: net.ParseIP("2002::"), Mask: net.CIDRMask(16, 128)}
)

// embeddedV4 is the IPv4 address a NAT64 or 6to4 address carries, nil for
// none.
func embeddedV4(ip net.IP) net.IP {
	v6 := ip.To16()
	switch {
	case ip.To4() != nil || v6 == nil:
		return nil
	case nat64Net.Contains(ip):
		return net.IPv4(v6[12], v6[13], v6[14], v6[15])
	case sixTo4.Contains(ip):
		return net.IPv4(v6[2], v6[3], v6[4], v6[5])
	}
	return nil
}

// sharedNet is the shared address space of carrier-grade NAT
// (100.64.0.0/10): many customers behind one address.
var sharedNet = &net.IPNet{IP: net.IPv4(100, 64, 0, 0), Mask: net.CIDRMask(10, 32)}

// BanByRule bans an address for a rule. It never bans a loopback,
// unspecified, multicast, private, link-local or shared (CGNAT) address,
// an address of this server (its interfaces, its API, signal and relay
// hosts, its relay nodes), one of the server's or the console's trusted
// proxies, or a Wazuh manager's. For an address a device or a signed-in
// desktop client connected from within the last 24 hours it writes a
// proposal a person confirms on the blocklist, never a ban. An address
// already on the blocklist is left as it is.
func (s *Server) BanByRule(b AddressBan) AutoResult {
	entry := &db.ResponseAutoEntry{Kind: "address_ban", Source: b.Source, SourceName: b.SourceName, Account: "system", Alert: b.Alert}
	finish := func(outcome, reason string) AutoResult {
		entry.Outcome, entry.Reason = outcome, reason
		if err := s.db.Response().AddResponseAuto(entry); err != nil {
			log.Printf("[response] the log of automatic responses: %v", err)
		}
		return AutoResult{Outcome: outcome, Reason: reason}
	}
	ip := net.ParseIP(strings.TrimSpace(b.IP))
	if ip == nil {
		return finish(db.ResponseAutoRefused, "no address to ban")
	}
	entry.DeviceID = "" // a ban is about an address, not a device
	addr := ip.String()
	entry.ActionID = "ip:" + addr
	if notBannable(ip) || (embeddedV4(ip) != nil && notBannable(embeddedV4(ip))) {
		return finish(db.ResponseAutoRefused, "not an address a ban may name (loopback, private, link-local or shared): "+addr)
	}
	why, err := s.ownAddress(ip)
	if err != nil {
		return finish(db.ResponseAutoRefused, "the addresses of this server are unknown: "+err.Error())
	}
	if why != "" {
		return finish(db.ResponseAutoRefused, "an address of this server ("+why+"): "+addr)
	}
	for _, n := range s.cfg.TrustedProxies {
		if n.Contains(ip) {
			return finish(db.ResponseAutoRefused, "an address of the server's trusted proxies: "+addr)
		}
	}
	for raw, why := range b.Protected {
		if addressInRange(raw, ip) {
			return finish(db.ResponseAutoRefused, "an address the console protects ("+why+"): "+addr)
		}
	}
	devices, clients, err := s.db.Response().RecentAddressUse(addr, time.Now().Add(-addressInUse))
	if err != nil {
		return finish(db.ResponseAutoRefused, "the devices behind the address are unknown: "+err.Error())
	}
	if devices > 0 || clients > 0 {
		return finish(db.ResponseAutoProposed, fmt.Sprintf("Many failed sign-ins from %s; %d devices and %d desktop clients connected from there "+
			"in the last 24 hours: ban it on the blocklist by hand if that is meant", addr, devices, clients))
	}
	if s.blocklist == nil {
		return finish(db.ResponseAutoSkipped, "this server keeps no blocklist")
	}
	if s.blocklist.IsIPBlocked(addr) {
		return finish(db.ResponseAutoSkipped, "already on the blocklist: "+addr)
	}
	minutes := b.Minutes
	if minutes <= 0 {
		minutes = AutoBanMinutesDefault
	}
	minutes = min(minutes, AutoBanMinutesMax)
	until := time.Now().Add(time.Duration(minutes) * time.Minute).UTC()
	entry.Until = until.Format(time.RFC3339)
	reason := autoBanReason + entry.Until + ": " + b.SourceName
	if err := s.blocklist.BlockIP(addr, clientaudit.Cut(reason, 200)); err != nil {
		entry.Until = ""
		return finish(db.ResponseAutoRefused, err.Error())
	}
	return finish(db.ResponseAutoIssued, fmt.Sprintf("%s banned for %d minutes", addr, minutes))
}

// ownAddress names why ip is one of this server's addresses, "" when it
// isn't: its interfaces, its API, signal and relay hosts, its relay
// nodes. Host names are resolved.
func (s *Server) ownAddress(ip net.IP) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	hosts, err := s.ProtectedAddresses("")
	if err != nil {
		return "", err
	}
	for host, why := range hosts {
		if h := net.ParseIP(host); h != nil {
			if h.Equal(ip) {
				return why, nil
			}
			continue
		}
		addrs, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if a.Equal(ip) {
				return why, nil
			}
		}
	}
	return "", nil
}

// addressInRange reports whether ip is the address or in the range raw
// names.
func addressInRange(raw string, ip net.IP) bool {
	if _, n, err := net.ParseCIDR(raw); err == nil {
		return n.Contains(ip)
	}
	h := net.ParseIP(strings.Trim(raw, "[]"))
	return h != nil && h.Equal(ip)
}

// liftAutoBans lifts the bans a rule made whose end passed: it reads the
// bans in force (issued, with an end that passed), however many other
// entries the log holds.
func (s *Server) liftAutoBans(now time.Time) {
	// The addresses devices left more than a day ago no longer hold a ban
	// back
	_ = s.db.Response().PruneAddressHistory(now.Add(-addressInUse))
	if s.blocklist == nil {
		return
	}
	list, err := s.db.Response().ListResponseAutoEnded("address_ban", now, 200)
	if err != nil {
		return
	}
	for _, e := range list {
		if !strings.HasPrefix(e.ActionID, "ip:") {
			continue
		}
		addr := strings.TrimPrefix(e.ActionID, "ip:")
		for _, b := range s.blocklist.List() {
			if b.Value == addr && strings.HasPrefix(b.Reason, autoBanReason+e.Until) {
				s.blocklist.UnblockIP(addr)
			}
		}
		e.Outcome = db.ResponseAutoLifted
		_ = s.db.Response().UpdateResponseAuto(e)
	}
}
