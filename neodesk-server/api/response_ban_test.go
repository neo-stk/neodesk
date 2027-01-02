package api

import (
	"bytes"
	"errors"
	"log"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/security"
)

// The ban after many failed sign-ins never takes a loopback, private,
// link-local or shared (CGNAT) address, an address of this server (its
// interfaces, endpoints, relay nodes), one of its or the console's
// trusted proxies, or a Wazuh manager's; for an address a device or a
// signed-in desktop client connected from within the last day it only
// proposes. It bans any other for its time, and the sweep lifts it at its
// end, unless a person changed the entry meanwhile.
func TestBanByRuleSparesProxiesAndAdmins(t *testing.T) {
	srv, database := newInternalServer(t, func(c *config.Config) {
		_, proxies, _ := net.ParseCIDR("203.0.113.0/28")
		c.TrustedProxies = append(c.TrustedProxies, proxies)
	})
	bl := security.NewBlocklist()
	srv.SetBlocklist(bl)
	srv.SetResponseEndpoints(func() (ResponseEndpoints, bool) {
		return ResponseEndpoints{API: "https://203.0.113.50", IDServer: "203.0.113.51", Relay: "[2001:db8::52]:21117"}, true
	})
	if err := database.CreateSite(&db.Site{ID: "site-1", Name: "Branch"}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateRelayNode(&db.RelayNode{ID: "node-1", SiteID: "site-1", Name: "n1", PublicKey: "k1"}); err != nil {
		t.Fatal(err)
	}
	if err := database.UpdateRelayNodeState("node-1", "1.0", "10.20.0.5:21117", "203.0.113.60:21117", time.Now()); err != nil {
		t.Fatal(err)
	}
	// A device and a desktop client connected from addresses of their own
	// today, an old device from another yesterday-but-one
	for _, p := range []struct {
		id, ip string
		seen   time.Time
	}{{"DEVBAN01", "198.51.100.30:40001", time.Now().Add(-time.Hour)}, {"DEVBAN02", "198.51.100.32:40002", time.Now().Add(-49 * time.Hour)}} {
		if err := database.UpsertPeer(&db.Peer{ID: p.id, UUID: "dXVpZA", IP: p.ip, LastOnline: httpx.TimeOf(p.seen)}); err != nil {
			t.Fatal(err)
		}
	}
	tech := &db.User{Username: "tech-ban", PasswordHash: "x", Role: "operator", AuthProvider: "local"}
	if err := database.CreateUser(tech); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateClientSession(&db.ClientSession{TokenHash: "h1", UserID: tech.ID, ClientID: "C1", IPAddress: "198.51.100.31",
		ExpiresAt: httpx.TimeOf(time.Now().Add(time.Hour)), LastUsed: httpx.TimeOf(time.Now().Add(-2 * time.Hour))}); err != nil {
		t.Fatal(err)
	}
	ban := func(ip string) AutoResult {
		return srv.BanByRule(AddressBan{IP: ip, Minutes: 30, Source: "wazuh:117900", SourceName: "Ban after many failed sign-ins",
			Alert: "alert of rule 117900", Protected: map[string]string{"198.51.100.96/28": "trusted_proxy", "2001:db8::20": "wazuh_manager"}})
	}
	for _, c := range []struct{ ip, why string }{
		{"203.0.113.5", "trusted proxies"},
		{"198.51.100.100", "the console protects (trusted_proxy)"},
		{"2001:db8:0:0::20", "the console protects (wazuh_manager)"},
		{"127.0.0.1", "not an address"},
		{"172.18.0.1", "not an address"},
		{"10.1.2.3", "not an address"},
		{"192.168.1.1", "not an address"},
		{"169.254.10.10", "not an address"},
		{"100.64.0.9", "not an address"},
		{"fd00::1", "not an address"},
		{"64:ff9b::a01:203", "not an address"},
		{"2002:a01:203::1", "not an address"},
		{"203.0.113.50", "this server (neodesk_server)"},
		{"203.0.113.51", "this server (signal_host)"},
		{"2001:db8::52", "this server (relay_host)"},
		{"203.0.113.60", "this server (relay_node)"},
		{"", "no address"},
	} {
		if res := ban(c.ip); res.Outcome != db.ResponseAutoRefused || !strings.Contains(res.Reason, c.why) {
			t.Errorf("%q: %+v", c.ip, res)
		}
		if c.ip != "" && bl.IsIPBlocked(c.ip) {
			t.Errorf("%s was banned", c.ip)
		}
	}
	for ip, want := range map[string]string{"198.51.100.30": "1 devices and 0 desktop clients", "198.51.100.31": "0 devices and 1 desktop clients"} {
		if res := ban(ip); res.Outcome != db.ResponseAutoProposed || !strings.Contains(res.Reason, want) || bl.IsIPBlocked(ip) {
			t.Errorf("%s, in use: %+v", ip, res)
		}
	}
	if res := ban("198.51.100.32"); res.Outcome != db.ResponseAutoIssued {
		t.Errorf("an address no device used for two days: %+v", res)
	}
	if res := ban("198.51.100.77"); res.Outcome != db.ResponseAutoIssued || !bl.IsIPBlocked("198.51.100.77") {
		t.Fatalf("a plain address: %+v", res)
	}
	if res := ban("198.51.100.77"); res.Outcome != db.ResponseAutoSkipped {
		t.Fatalf("banned twice: %+v", res)
	}
	// A second address whose entry a person replaced: not lifted
	if res := ban("198.51.100.78"); res.Outcome != db.ResponseAutoIssued {
		t.Fatal(res)
	}
	bl.UnblockIP("198.51.100.78")
	_ = bl.BlockIP("198.51.100.78", "blocked by hand")
	// 600 later entries of other automatic actions push nothing out of
	// the sweep's sight (the review's probe)
	for i := 0; i < 600; i++ {
		if err := database.Response().AddResponseAuto(&db.ResponseAutoEntry{DeviceID: "OTHER", Kind: db.ResponseLockScreen, Source: "rule:9",
			Outcome: db.ResponseAutoIssued}); err != nil {
			t.Fatal(err)
		}
	}
	srv.liftAutoBans(time.Now().Add(29 * time.Minute))
	if !bl.IsIPBlocked("198.51.100.77") {
		t.Fatal("lifted before its end")
	}
	srv.liftAutoBans(time.Now().Add(31 * time.Minute))
	if bl.IsIPBlocked("198.51.100.77") || bl.IsIPBlocked("198.51.100.32") {
		t.Fatal("not lifted at its end")
	}
	if !bl.IsIPBlocked("198.51.100.78") {
		t.Fatal("a person's entry was lifted")
	}
	logged, _ := database.Response().ListResponseAuto("wazuh:117900", "", 50)
	counts := map[string]int{}
	for _, e := range logged {
		counts[e.Outcome]++
	}
	if counts[db.ResponseAutoRefused] != 17 || counts[db.ResponseAutoLifted] != 3 || counts[db.ResponseAutoProposed] != 2 {
		t.Fatalf("log: %v", counts)
	}
}

// No address is banned while the server can't say which ones are its own: a
// relay node could be among them.
func TestBanByRuleNeedsTheServersOwnAddresses(t *testing.T) {
	srv, raw := auditRetryServer(t)
	bl := security.NewBlocklist()
	srv.SetBlocklist(bl)
	ban := func() AutoResult {
		return srv.BanByRule(AddressBan{IP: "198.51.100.77", Minutes: 30, SourceName: "Ban"})
	}
	if _, err := raw.Exec(`ALTER TABLE relay_nodes RENAME TO away`); err != nil {
		t.Fatal(err)
	}
	var said bytes.Buffer
	log.SetOutput(&said)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	for range 3 {
		if got := ban(); got.Outcome != db.ResponseAutoRefused || bl.IsIPBlocked("198.51.100.77") {
			t.Errorf("without the relay nodes: %+v", got)
		}
	}
	if n := strings.Count(said.String(), "no address is banned"); n != 1 {
		t.Errorf("the log says it %d times for three tries, want once", n)
	}
	srv.noteProtected(errors.New("still broken"), time.Now().Add(unprotectedLogEvery))
	if n := strings.Count(said.String(), "no address is banned"); n != 2 {
		t.Errorf("the log says it %d times after an hour, want twice", n)
	}
	if _, err := raw.Exec(`ALTER TABLE away RENAME TO relay_nodes`); err != nil {
		t.Fatal(err)
	}
	if got := ban(); got.Outcome != db.ResponseAutoIssued {
		t.Errorf("with the relay nodes: %+v", got)
	}
	if !strings.Contains(said.String(), "can be read again") {
		t.Errorf("the log doesn't say that it's over: %s", said.String())
	}
}

// An address counts as one a device connected from for a day after the
// device left it (the probe: a device at an office address an hour ago,
// at another one now, kept the office address from a ban only while it
// was there): every such address proposes, not each device's latest. The
// record is pruned after the day.
func TestBanByRuleKnowsTheAddressesDevicesLeft(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	bl := security.NewBlocklist()
	srv.SetBlocklist(bl)
	if err := database.UpsertPeer(&db.Peer{ID: "DEVMOVE1", UUID: "dXVpZA"}); err != nil {
		t.Fatal(err)
	}
	if err := database.UpdatePeerStatus("DEVMOVE1", "ONLINE", "198.51.100.60", "signal"); err != nil {
		t.Fatal(err)
	}
	if err := database.UpdatePeerStatus("DEVMOVE1", "ONLINE", "198.51.100.61", "signal"); err != nil {
		t.Fatal(err)
	}
	ban := func(ip string) AutoResult {
		return srv.BanByRule(AddressBan{IP: ip, Minutes: 30, Source: "wazuh:117900", SourceName: "Ban after many failed sign-ins"})
	}
	if res := ban("198.51.100.60"); res.Outcome != db.ResponseAutoProposed || !strings.Contains(res.Reason, "1 devices") || bl.IsIPBlocked("198.51.100.60") {
		t.Fatalf("the address the device left an hour ago: %+v", res)
	}
	// A day later the record is pruned and the address may be banned
	srv.liftAutoBans(time.Now().Add(25 * time.Hour))
	if res := ban("198.51.100.60"); res.Outcome != db.ResponseAutoIssued {
		t.Fatalf("the address a day after the device left: %+v", res)
	}
}

// A device that registers again from a new address (the signal server's
// registration writes the device row itself) leaves its old address in the
// record too: that address proposes, like one left between two heartbeats.
func TestBanByRuleKnowsTheAddressADeviceLeftByRegistering(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	bl := security.NewBlocklist()
	srv.SetBlocklist(bl)
	if err := database.UpsertPeer(&db.Peer{ID: "DEVMOVE2", UUID: "dXVpZA", IP: "198.51.100.70:4000"}); err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertPeer(&db.Peer{ID: "DEVMOVE2", UUID: "dXVpZA", IP: "192.0.2.201:4000"}); err != nil {
		t.Fatal(err)
	}
	res := srv.BanByRule(AddressBan{IP: "198.51.100.70", Minutes: 30, Source: "wazuh:117900", SourceName: "Ban after many failed sign-ins"})
	if res.Outcome != db.ResponseAutoProposed || !strings.Contains(res.Reason, "1 devices") || bl.IsIPBlocked("198.51.100.70") {
		t.Fatalf("the address the device left by registering again: %+v", res)
	}
	// The same address registered again is one row, not two
	if err := database.UpsertPeer(&db.Peer{ID: "DEVMOVE2", UUID: "dXVpZA", IP: "192.0.2.201:4000"}); err != nil {
		t.Fatal(err)
	}
	if res := srv.BanByRule(AddressBan{IP: "203.0.113.90", Minutes: 30, Source: "wazuh:117900", SourceName: "Ban after many failed sign-ins"}); res.Outcome != db.ResponseAutoIssued {
		t.Fatalf("an address no device used: %+v", res)
	}
}
