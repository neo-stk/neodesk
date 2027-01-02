package toolkit

import (
	"bytes"
	"context"
	"encoding/hex"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ssrfguard"
	"github.com/neodeskapp/neodesk/neodesk-server/wake"
)

var macPattern = regexp.MustCompile(`^[0-9A-F]{12}$`)

// wolData says where the packet went and where it left from: Via is "node"
// (the relay node Node of the device's site Site sent it into its LAN;
// Broadcast is then "") or "server" (this server sent it to Broadcast, and
// Reason says why no node did; Node is then the node that could not).
type wolData struct {
	MAC       string    `json:"mac"`
	Broadcast jsText    `json:"broadcast"`
	Via       string    `json:"via"`
	Device    string    `json:"device,omitempty"`
	Site      *wake.Ref `json:"site,omitempty"`
	Node      *wake.Ref `json:"node,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	Detail    string    `json:"detail,omitempty"`
}

// wol answers POST /api/toolkit/wol with the body {"mac":"aa:bb:cc:dd:ee:ff",
// "broadcast":"192.168.1.255"}: it sends the wake-on-LAN packet for the
// address to UDP port 9 of the broadcast address, 255.255.255.255 when
// none is given. When the address is a known device's and that device is
// at a site with a relay node online, the node sends the packet into its
// LAN instead (wakeDevice); the answer says which path it took. The broadcast address must be an IPv4 address the guard
// for the network tools lets through: not loopback, link-local or 0.0.0.0.
func (h *handlers) wol(w http.ResponseWriter, r *http.Request) {
	body := kit.Body(r)
	mac, ok := bodyText(body, "mac")
	if !ok || mac == "" {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.mac_address_required", nil))
		return
	}
	// Upper case as JavaScript makes it: the ligature ff becomes FF
	cleaned := strings.ToUpper(strings.NewReplacer(":", "", "-", "", "ﬀ", "FF").Replace(mac))
	if !macPattern.MatchString(cleaned) {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.invalid_mac_address_format", nil))
		return
	}
	address, _ := hex.DecodeString(cleaned)
	// The magic packet: six bytes FF, then the address sixteen times
	packet := append(bytes.Repeat([]byte{0xFF}, 6), bytes.Repeat(address, 16)...)
	broadcast := "255.255.255.255"
	if given, ok := bodyText(body, "broadcast"); ok && given != "" {
		broadcast = given
	}
	if !ssrfguard.IsIPv4(broadcast) {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.invalid_broadcast_address", nil))
		return
	}
	if _, err := ssrfguard.SafeHostname(broadcast, ssrfguard.Options{AllowPrivate: true}); err != nil {
		kit.Fail(w, r, http.StatusBadRequest, refusalText(err, "Invalid broadcast address"))
		return
	}
	pairs := make([]string, 6)
	for i := range pairs {
		pairs[i] = cleaned[2*i : 2*i+2]
	}
	shown := strings.Join(pairs, ":")
	// A device with this address that is at a site gets the packet from
	// the site's relay node; every other address from this server
	dev := h.wakeDevice(r, address)
	route, err := h.wake.router().Send(r.Context(), dev, address, func() error {
		return h.sendMagic(r.Context(), packet, broadcast)
	})
	if err != nil {
		kit.JSON(w, r, http.StatusOK, failed{Error: err.Error()})
		return
	}
	h.logWake(r, shown, dev, route)
	data := wolData{MAC: shown, Broadcast: jsText(broadcast), Via: route.Via, Device: dev.ID, Site: route.Site, Node: route.Node, Reason: route.Reason, Detail: route.Detail}
	if route.Via == wake.ViaNode {
		data.Broadcast = ""
	}
	kit.OK(w, r, data)
}

const wolPort = 9

// sendMagic sends the packet to port 9 of an IPv4 broadcast address. A
// failure has Node's message: send <errno> <address>:9.
func (h *handlers) sendMagic(ctx context.Context, packet []byte, broadcast string) error {
	if err := h.net.SendUDP(ctx, packet, &net.UDPAddr{IP: net.ParseIP(broadcast), Port: wolPort}); err != nil {
		return &connectError{"send " + errnoName(err) + " " + broadcast + ":" + strconv.Itoa(wolPort)}
	}
	return nil
}

// sendUDP sends one packet from a new IPv4 socket. Go lets UDP sockets
// send to broadcast addresses without being asked.
func sendUDP(ctx context.Context, packet []byte, to *net.UDPAddr) error {
	conn, err := (&net.ListenConfig{}).ListenPacket(ctx, "udp4", ":0")
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = conn.WriteTo(packet, to)
	return err
}

var domainPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*[a-z0-9]$`)

// recordsTimeout is how long the record lookups of one request may take.
const recordsTimeout = 15 * time.Second

type whoisData struct {
	Domain string     `json:"domain"`
	DNS    dnsRecords `json:"dns"`
}

type dnsRecords struct {
	A    []string   `json:"A"`
	AAAA []string   `json:"AAAA"`
	MX   []mxRecord `json:"MX"`
	TXT  []jsText   `json:"TXT"`
	NS   []string   `json:"NS"`
}

type mxRecord struct {
	Priority uint16 `json:"priority"`
	Exchange string `json:"exchange"`
}

// lowerDomain lowers what can become part of a domain name: the ASCII
// capitals and the Kelvin sign, whose lower case is k. Every other
// character stays and fails the pattern.
func lowerDomain(s string) string {
	return strings.Map(func(c rune) rune {
		switch {
		case c >= 'A' && c <= 'Z':
			return c + 'a' - 'A'
		case c == 0x212A:
			return 'k'
		}
		return c
	}, s)
}

// whois answers POST /api/toolkit/whois with the body {"domain":
// "example.com"}: the A, AAAA, MX, TXT and NS records of the domain. A
// kind of record that cannot be read is an empty list. The domain must
// pass the guard like the host of a certificate check.
func (h *handlers) whois(w http.ResponseWriter, r *http.Request) {
	domain, ok := bodyText(kit.Body(r), "domain")
	if !ok || domain == "" {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.domain_required", nil))
		return
	}
	clean := lowerDomain(cleanTarget(domain))
	// An international name is judged and asked for in the form the guard
	// looks it up in, which is ASCII
	if ssrfguard.International(clean) {
		name, err := ssrfguard.SafeHostname(clean, networkTools(r))
		if err != nil {
			kit.Fail(w, r, http.StatusBadRequest, refusalText(err, "Invalid domain"))
			return
		}
		clean = name
	}
	if clean == "" || len(clean) > 253 || !domainPattern.MatchString(clean) {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.invalid_domain", nil))
		return
	}
	if _, err := h.guard.SafeResolvedHost(r.Context(), clean, networkTools(r)); err != nil {
		kit.Fail(w, r, http.StatusBadRequest, refusalText(err, "Invalid domain"))
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), recordsTimeout)
	defer cancel()
	records := dnsRecords{A: []string{}, AAAA: []string{}, MX: []mxRecord{}, TXT: []jsText{}, NS: []string{}}
	// To the record lookups an address is a name like any other, and one
	// that has no address records
	literal := ssrfguard.IsIP(clean) != 0
	var wg sync.WaitGroup
	run := func(lookup func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lookup()
		}()
	}
	addresses := func(network string, into *[]string) {
		if literal {
			return
		}
		if found, err := h.net.Records.LookupIP(ctx, network, clean); err == nil {
			for _, ip := range found {
				*into = append(*into, ip.String())
			}
		}
	}
	run(func() { addresses("ip4", &records.A) })
	run(func() { addresses("ip6", &records.AAAA) })
	run(func() {
		if found, err := h.net.Records.LookupMX(ctx, clean); err == nil {
			for _, mx := range found {
				records.MX = append(records.MX, mxRecord{Priority: mx.Pref, Exchange: strings.TrimSuffix(mx.Host, ".")})
			}
		}
	})
	run(func() {
		if found, err := h.net.Records.LookupTXT(ctx, clean); err == nil {
			for _, txt := range found {
				records.TXT = append(records.TXT, jsText(txt))
			}
		}
	})
	run(func() {
		if found, err := h.net.Records.LookupNS(ctx, clean); err == nil {
			for _, ns := range found {
				records.NS = append(records.NS, strings.TrimSuffix(ns.Host, "."))
			}
		}
	})
	wg.Wait()
	kit.OK(w, r, whoisData{Domain: clean, DNS: records})
}
