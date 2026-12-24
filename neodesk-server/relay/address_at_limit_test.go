package relay

import "testing"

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
