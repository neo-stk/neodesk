package api

import (
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// The addresses Wazuh's active response never takes for a device: the
// server's own, the endpoints its clients reach, every relay node and the
// device's public address.
func TestProtectedAddressesOfADevice(t *testing.T) {
	d := newResponseDevice(t)
	peer, _ := d.srv.db.GetPeer(d.id)
	peer.IP = "198.51.100.23:51234"
	if err := d.srv.db.UpsertPeer(peer); err != nil {
		t.Fatal(err)
	}
	site := &db.Site{ID: "site-1", Name: "Branch"}
	if err := d.srv.db.CreateSite(site); err != nil {
		t.Fatal(err)
	}
	if err := d.srv.db.CreateRelayNode(&db.RelayNode{ID: "node-1", SiteID: "site-1", Name: "n1", PublicKey: "k1"}); err != nil {
		t.Fatal(err)
	}
	if err := d.srv.db.UpdateRelayNodeState("node-1", "1.0", "10.20.0.5:21117", "203.0.113.40:21117", time.Now()); err != nil {
		t.Fatal(err)
	}
	got, err := d.srv.ProtectedAddresses(d.id)
	if err != nil {
		t.Fatal(err)
	}
	for host, why := range map[string]string{
		"desk.example.com": "neodesk_server", "id.example.com": "signal_host", "relay.example.com": "relay_host",
		"203.0.113.40": "relay_node", "10.20.0.5": "relay_node", "198.51.100.23": "device_address", "127.0.0.1": "neodesk_server",
	} {
		if got[host] != why {
			t.Errorf("%s: %q, want %q (all: %v)", host, got[host], why, got)
		}
	}
}
