package relay

import (
	"net"
	"testing"
)

// TestAddressAtLimit: the peek the signal server reads to name the refusal
// reports the address is at its limit only once it holds as many sessions as
// it may. A full connLimiter alone doesn't count — those connections free
// their place within moments once they show their approved session — while a
// full claimedLimiter does. It counts only that address and is false with no
// limit.
func TestAddressAtLimit(t *testing.T) {
	var noLimit Server
	if noLimit.AddressAtLimit("198.51.100.4") {
		t.Fatal("no limit set: no address should be at its limit")
	}

	var s Server
	s.SetAddressLimit(1)
	ip := "198.51.100.4"
	other := "198.51.100.5"
	if s.AddressAtLimit(ip) {
		t.Fatal("a fresh address is not at its limit")
	}

	// connLimiter full on its own is not the limit the peek reports.
	if !s.connLimiter.Acquire(ip) {
		t.Fatal("the first unapproved connection should be allowed")
	}
	if s.AddressAtLimit(ip) {
		t.Error("a full connLimiter alone is not at the limit")
	}
	s.connLimiter.Release(ip)

	// claimedLimiter full is: approved sessions stay until one closes.
	for s.claimedLimiter.Acquire(ip) {
	}
	if !s.AddressAtLimit(ip) {
		t.Error("an address that holds its allowed sessions is at its limit")
	}
	if s.AddressAtLimit(other) {
		t.Error("another address is counted on its own")
	}
	s.claimedLimiter.Release(ip)
	if s.AddressAtLimit(ip) {
		t.Error("the address is under its limit again once a session closes")
	}
}

// addressedConn is a connection from an address.
type addressedConn struct {
	net.Conn
	from string
}

func (c addressedConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.ParseIP(c.from), Port: 40000}
}

// A session refused because one side's address is at its limit takes no
// place of the other side's.
func TestARefusedSessionTakesNoPlace(t *testing.T) {
	var s Server
	s.SetAddressLimit(1)
	free, full := "198.51.100.4", "198.51.100.5"
	for s.sessionLimiter.Acquire(full) {
	}
	a, b := net.Pipe()
	s.startRelay(addressedConn{a, free}, addressedConn{b, full}, "refused-session")
	if n := s.sessionLimiter.TotalActive(); n != SessionsPerLimit {
		t.Errorf("%d places taken after a refused session, want the %d of %s", n, SessionsPerLimit, full)
	}
	if n := s.TotalRelayed.Load(); n != 0 {
		t.Errorf("%d sessions ran", n)
	}
}
