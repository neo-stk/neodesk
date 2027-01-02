// Package wol makes and sends wake-on-LAN magic packets.
package wol

import (
	"errors"
	"fmt"
	"net"
	"strings"
)

// Port is the UDP port magic packets go to.
const Port = 9

// ErrMAC is the error of a text that is no 6-byte hardware address.
var ErrMAC = errors.New("invalid MAC address")

// ParseMAC reads a 6-byte hardware address written with colons, dashes,
// dots or nothing between the bytes.
func ParseMAC(text string) (net.HardwareAddr, error) {
	clean := strings.NewReplacer(":", "", "-", "", ".", "").Replace(strings.TrimSpace(text))
	if len(clean) != 12 {
		return nil, fmt.Errorf("%w %q", ErrMAC, text)
	}
	mac := make(net.HardwareAddr, 6)
	for i := range mac {
		var b byte
		for _, c := range []byte(clean[2*i : 2*i+2]) {
			switch {
			case c >= '0' && c <= '9':
				b = b<<4 | (c - '0')
			case c >= 'a' && c <= 'f':
				b = b<<4 | (c - 'a' + 10)
			case c >= 'A' && c <= 'F':
				b = b<<4 | (c - 'A' + 10)
			default:
				return nil, fmt.Errorf("%w %q", ErrMAC, text)
			}
		}
		mac[i] = b
	}
	return mac, nil
}

// Format writes a MAC as AA:BB:CC:DD:EE:FF.
func Format(mac net.HardwareAddr) string {
	return strings.ToUpper(mac.String())
}

// Packet is the magic packet of mac: six bytes FF, then the address
// sixteen times.
func Packet(mac net.HardwareAddr) []byte {
	packet := make([]byte, 0, 102)
	packet = append(packet, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF)
	for i := 0; i < 16; i++ {
		packet = append(packet, mac...)
	}
	return packet
}

// Send sends the magic packet of mac to the IPv4 broadcast address.
func Send(mac net.HardwareAddr, broadcast net.IP) error {
	conn, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: broadcast, Port: Port})
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = conn.Write(Packet(mac))
	return err
}

// SendOnLAN sends the magic packet of mac into every network the machine
// is in: to 255.255.255.255 and to the broadcast address of each IPv4
// network of an interface that is up. It fails when no packet went out.
func SendOnLAN(mac net.HardwareAddr) error {
	targets := []net.IP{net.IPv4bcast}
	targets = append(targets, Broadcasts()...)
	var errs []error
	sent := 0
	for _, to := range targets {
		if err := Send(mac, to); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", to, err))
			continue
		}
		sent++
	}
	if sent == 0 {
		return errors.Join(errs...)
	}
	return nil
}

// Broadcasts lists the broadcast addresses of the machine's IPv4 networks
// on interfaces that are up and can broadcast, loopback left out.
func Broadcasts() []net.IP {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []net.IP
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagBroadcast == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			if ipnet, ok := a.(*net.IPNet); ok {
				if b := BroadcastOf(ipnet); b != nil {
					out = append(out, b)
				}
			}
		}
	}
	return out
}

// BroadcastOf is the broadcast address of an IPv4 network, nil for an IPv6
// network or one too small to have one (/31, /32).
func BroadcastOf(n *net.IPNet) net.IP {
	ip := n.IP.To4()
	if ip == nil || len(n.Mask) != net.IPv4len && len(n.Mask) != net.IPv6len {
		return nil
	}
	mask := n.Mask
	if len(mask) == net.IPv6len {
		mask = mask[12:]
	}
	if ones, _ := net.IPMask(mask).Size(); ones > 30 {
		return nil
	}
	out := make(net.IP, net.IPv4len)
	for i := range out {
		out[i] = ip[i] | ^mask[i]
	}
	return out
}
