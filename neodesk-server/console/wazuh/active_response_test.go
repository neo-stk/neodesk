package wazuh

import (
	"context"
	"errors"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// A command's field: a single address a firewall rule may name and none
// the device needs, an account other than root.
func TestActiveResponseFieldsAreChecked(t *testing.T) {
	addr, user := ARField{Name: "srcip", Kind: "address"}, ARField{Name: "dstuser", Kind: "user"}
	protected := map[string]string{"10.213.0.10": "wazuh_manager", "203.0.113.5": "neodesk_server", "198.51.100.9": "device_address"}
	for _, bad := range []string{"", "127.0.0.1", "::1", "0.0.0.0", "224.0.0.1", "169.254.1.1", "255.255.255.255", "198.51.100.0/24",
		"example.com", "192.0.2.1; rm"} {
		var fe *ARFieldError
		if _, err := checkARField(addr, bad, protected); !errors.As(err, &fe) || fe.Code != "invalid_address" {
			t.Errorf("address %q: %v", bad, err)
		}
	}
	for ip, why := range protected {
		var fe *ARFieldError
		if _, err := checkARField(addr, ip, protected); !errors.As(err, &fe) || fe.Code != "protected_address" || fe.Reason != why {
			t.Errorf("protected %s: %v", ip, err)
		}
	}
	if got, err := checkARField(addr, "198.51.100.7", protected); err != nil || got != "198.51.100.7" {
		t.Errorf("a plain address: %q %v", got, err)
	}
	for _, bad := range []string{"", "root", "Root", "ROOT", "a/b", "-rf", "x;y", "bob -x", "john smith", ".", ".."} {
		if _, err := checkARField(user, bad, protected); err == nil {
			t.Errorf("account %q was taken", bad)
		}
	}
	for _, good := range []string{"jdoe", "j.doe", "svc_backup-2", "_apt"} {
		if _, err := checkARField(user, good, protected); err != nil {
			t.Errorf("%s: %v", good, err)
		}
	}
}

// The protected addresses of a device: the API server's (its own, its
// endpoints, the relay nodes, the device's public address), the hosts of
// every Wazuh connection, and the device's interface addresses in its
// inventory.
func TestActiveResponseProtectsTheDevicesNeeds(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := New(Options{DB: db})
		ctx := context.Background()
		if err := Ensure(ctx, db); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, `INSERT INTO device_inventory (device_id, hardware) VALUES (?, ?)`,
			"D1", `{"network_interfaces":[{"name":"eth0","ip_addresses":["192.168.7.20","fe80::1","10.1.2.3/24"]}]}`); err != nil {
			t.Fatal(err)
		}
		s.SetARProtected(func(device string) (map[string]string, error) {
			if device != "D1" {
				t.Errorf("asked for %s", device)
			}
			return map[string]string{"203.0.113.5": "neodesk_server", "relay.invalid": "relay_host", "198.51.100.9": "device_address"}, nil
		})
		got, err := s.protectedAddresses(ctx, "D1")
		if err != nil {
			t.Fatal(err)
		}
		for ip, why := range map[string]string{"203.0.113.5": "neodesk_server", "198.51.100.9": "device_address", "192.168.7.20": "device_address",
			"10.1.2.3": "device_address"} {
			if got[ip] != why {
				t.Errorf("%s: %q, want %q (all: %v)", ip, got[ip], why, got)
			}
		}
		s.SetARProtected(nil)
		if got, err := s.protectedAddresses(ctx, "D1"); err != nil || got["203.0.113.5"] != "" || got["192.168.7.20"] != "device_address" {
			t.Errorf("without the API server: %v %v", got, err)
		}
		if got, err := s.protectedAddresses(ctx, "D2"); err != nil || len(got) != 0 {
			t.Errorf("a device without an inventory: %v %v", got, err)
		}
		s.SetARProtected(func(string) (map[string]string, error) { return nil, errors.New("no database") })
		if _, err := s.protectedAddresses(ctx, "D1"); err == nil {
			t.Error("the API server's addresses can't be read, and no error")
		}
		s.SetARProtected(nil)
		if _, err := db.Exec(ctx, `ALTER TABLE device_inventory RENAME TO away`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.protectedAddresses(ctx, "D1"); err == nil {
			t.Error("the device's own addresses can't be read, and no error")
		}
	})
}

// On a 5.x manager the version seam's client offers no active response:
// the device's offer says why, a run is refused, and the v5 client sends
// nothing for either call (#1019).
func TestActiveResponseRefusedOnWazuh5(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		c, _, _ := fl.linkedStateFixture(ScopeServer, "")
		fl.exec(`UPDATE wazuh_agents SET version = 'Wazuh v5.0.0' WHERE connection_id = ? AND agent_id = '000'`, c.ID)
		fl.exec(`UPDATE wazuh_connections SET version = '5.0.0' WHERE id = ?`, c.ID)
		offer, err := fl.s.DeviceActiveResponse(t.Context(), "100000001", "")
		if err != nil || offer.State != "unavailable" || offer.Reason == "" || len(offer.Commands) != 0 {
			t.Fatalf("the offer on 5.x: %+v (%v)", offer, err)
		}
		var refusal *ARRefusal
		if _, err := fl.s.RunDeviceActiveResponse(t.Context(), "100000001", "", "restart-wazuh", nil); !errors.As(err, &refusal) || refusal.State != "unavailable" {
			t.Fatalf("a run on 5.x: %v", err)
		}
		cl := clientForVersion(V(5, 0, 0))
		if _, err := cl.ActiveResponseCommands(t.Context()); !errors.Is(err, ErrNotInWazuh5) {
			t.Errorf("v5 commands: %v", err)
		}
		if err := cl.RunActiveResponse(t.Context(), "001", "restart-wazuh", nil); !errors.Is(err, ErrNotInWazuh5) {
			t.Errorf("v5 run: %v", err)
		}
	})
}
