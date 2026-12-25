package policy

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

func TestNetworkResolverForceRelay(t *testing.T) {
	database, err := db.OpenSQLite(filepath.Join(t.TempDir(), "policy-test.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	if err := database.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	if err := database.CreateOrganization(&db.Organization{ID: "org1", Name: "Test Org"}); err != nil {
		t.Fatalf("CreateOrganization: %v", err)
	}
	if err := database.SetOrgSetting("org1", networkPolicyKey, `{"block_direct_p2p":true}`); err != nil {
		t.Fatalf("SetOrgSetting: %v", err)
	}
	if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org1", DeviceID: "device123"}); err != nil {
		t.Fatalf("AssignDeviceToOrg: %v", err)
	}

	r := NewNetworkResolver(database)
	if !r.ShouldForceRelay("device123") {
		t.Fatal("expected block_direct_p2p to force relay")
	}
	if r.ShouldForceRelay("unknown") {
		t.Fatal("unknown device should not force relay")
	}
}

func TestNetworkResolverAllowedRelayServers(t *testing.T) {
	database, err := db.OpenSQLite(filepath.Join(t.TempDir(), "policy-relay.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	if err := database.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	if err := database.CreateOrganization(&db.Organization{ID: "org2", Name: "Relay Org"}); err != nil {
		t.Fatalf("CreateOrganization: %v", err)
	}
	if err := database.SetOrgSetting("org2", networkPolicyKey, `{"allowed_relay_servers":["relay.example.com:21117"]}`); err != nil {
		t.Fatalf("SetOrgSetting: %v", err)
	}
	if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org2", DeviceID: "devA"}); err != nil {
		t.Fatalf("AssignDeviceToOrg: %v", err)
	}

	r := NewNetworkResolver(database)
	got, err := r.ResolveRelay("198.51.100.1:21117", "devA")
	if err != nil || got != "relay.example.com:21117" {
		t.Fatalf("ResolveRelay = %q, want org allowlist entry", got)
	}
}

func TestRelayAllowedComparesHostAndPortExactly(t *testing.T) {
	cases := []struct {
		entry, relay string
		want         bool
	}{
		{"relay.corp", "relay.corp:21117", true},
		{"relay.corp", "RELAY.corp", true},
		{"relay.corp", "relay.corp.attacker.net:21117", false},
		{"relay.corp:21117", "relay.corp:21117", true},
		{"relay.corp:21117", "relay.corp:211170", false},
		{"relay.corp:21117", "relay.corp:21118", false},
		{"relay.corp:21117", "relay.corp", false},
		{"[2001:db8::1]:21117", "[2001:db8::1]:21117", true},
		{"2001:db8::1", "[2001:db8::1]:21117", true},
		{"10.0.0.1", "10.0.0.10:21117", false},
	}
	for _, tc := range cases {
		if got := relayAllowed(tc.entry, tc.relay); got != tc.want {
			t.Errorf("relayAllowed(%q, %q) = %v, want %v", tc.entry, tc.relay, got, tc.want)
		}
	}
}

func TestResolveRelayRefusesHostThatOnlyStartsWithAllowedOne(t *testing.T) {
	database, err := db.OpenSQLite(filepath.Join(t.TempDir(), "policy-prefix.db"))
	if err != nil {
		t.Fatalf("OpenSQLite: %v", err)
	}
	t.Cleanup(func() { database.Close() })
	if err := database.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if err := database.CreateOrganization(&db.Organization{ID: "org3", Name: "Prefix Org"}); err != nil {
		t.Fatal(err)
	}
	if err := database.SetOrgSetting("org3", networkPolicyKey, `{"allowed_relay_servers":["relay.corp"]}`); err != nil {
		t.Fatal(err)
	}
	if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: "org3", DeviceID: "devP"}); err != nil {
		t.Fatal(err)
	}

	r := NewNetworkResolver(database)
	if got, _ := r.ResolveRelay("relay.corp.attacker.net:21117", "devP"); got != "relay.corp" {
		t.Fatalf("ResolveRelay = %q, want the allowlist entry instead of the look-alike host", got)
	}
	if got, _ := r.ResolveRelay("relay.corp:21117", "devP"); got != "relay.corp:21117" {
		t.Fatalf("ResolveRelay = %q, want the allowed relay kept", got)
	}
}

// orgDatabase is a database with organizations whose network policies these
// are; the device of organization x is "dev-x". While fail is set, reads of
// memberships and policies fail.
type orgDatabase struct {
	db.Database
	fail bool
}

func (d *orgDatabase) DeviceOrgIDs(id string) ([]string, error) {
	if d.fail {
		return nil, errors.New("the database is gone")
	}
	return d.Database.DeviceOrgIDs(id)
}

func (d *orgDatabase) GetOrgSetting(orgID, key string) (string, error) {
	if d.fail {
		return "", errors.New("the database is gone")
	}
	return d.Database.GetOrgSetting(orgID, key)
}

func newOrgDatabase(t *testing.T, policies map[string]string) *orgDatabase {
	t.Helper()
	database, err := db.OpenSQLite(filepath.Join(t.TempDir(), "orgs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	if err := database.Migrate(); err != nil {
		t.Fatal(err)
	}
	for org, policy := range policies {
		if err := database.CreateOrganization(&db.Organization{ID: org, Name: org, Slug: org}); err != nil {
			t.Fatal(err)
		}
		if err := database.AssignDeviceToOrg(&db.OrgDevice{OrgID: org, DeviceID: "dev-" + org}); err != nil {
			t.Fatal(err)
		}
		if policy == "" {
			continue
		}
		if err := database.SetOrgSetting(org, networkPolicyKey, policy); err != nil {
			t.Fatal(err)
		}
	}
	return &orgDatabase{Database: database}
}

// A failed read is no rule: the last known rules stand, and without them
// the session gets no direct connection and no relay. It is over with the
// next good read.
func TestRulesStandWhileTheDatabaseFails(t *testing.T) {
	database := newOrgDatabase(t, map[string]string{"a": `{"block_direct_p2p":true,"allowed_relay_servers":["relay.a"]}`, "b": ""})
	r := NewNetworkResolver(database)
	r.ttl = 0 // every question reads
	if !r.ShouldForceRelay("dev-a") {
		t.Fatal("the rule doesn't count to begin with")
	}
	database.fail = true
	if relay, err := r.ResolveRelay("default:21117", "dev-a"); !r.ShouldForceRelay("dev-a") || relay != "relay.a" {
		t.Errorf("the known rules don't stand: relay %q, %v", relay, err)
	}
	if relay, err := r.ResolveRelay("default:21117", "dev-b"); err == nil || !r.ShouldForceRelay("dev-b") {
		t.Errorf("a device whose rules nobody knows gets relay %q or a direct connection", relay)
	}
	database.fail = false
	if relay, err := r.ResolveRelay("default:21117", "dev-b"); err != nil || relay != "default:21117" || r.ShouldForceRelay("dev-b") {
		t.Errorf("after the failure: relay %q, %v", relay, err)
	}
}

// The relay of a session is one the organizations of both devices allow.
func TestResolveRelayKeepsToTheListsOfBothDevices(t *testing.T) {
	r := NewNetworkResolver(newOrgDatabase(t, map[string]string{
		"ab":   `{"allowed_relay_servers":["relay.a","relay.b"]}`,
		"b":    `{"allowed_relay_servers":["relay.b:21117"]}`,
		"c":    `{"allowed_relay_servers":["relay.c"]}`,
		"none": "",
	}))
	for _, tc := range []struct{ from, to, want string }{
		{"dev-ab", "dev-b", "relay.b:21117"},
		{"dev-b", "dev-ab", "relay.b:21117"},
		{"dev-none", "dev-c", "relay.c"},
		{"dev-ab", "dev-none", "relay.a:21117"},
		{"dev-ab", "dev-c", ""},
	} {
		got, err := r.ResolveRelay("relay.a:21117", tc.from, tc.to)
		if got != tc.want || (err != nil) != (tc.want == "") {
			t.Errorf("%s to %s: relay %q, %v; want %q", tc.from, tc.to, got, err, tc.want)
		}
	}
}

// The cache keeps no device for good and has a largest size.
func TestTheNetworkPolicyCacheStaysSmall(t *testing.T) {
	r := NewNetworkResolver(newOrgDatabase(t, nil))
	r.dev["gone"] = cachedEntry{expires: time.Now().Add(-lastKnownFor)}
	r.dev["known"] = cachedEntry{expires: time.Now().Add(-time.Second)}
	if _, err := r.SettingsForDevice("new"); err != nil {
		t.Fatal(err)
	}
	if _, gone := r.dev["gone"]; gone || len(r.dev) != 2 {
		t.Errorf("%d devices are cached, the one of long ago among them: %v", len(r.dev), gone)
	}
	for i := range maxCachedDevices {
		r.dev[fmt.Sprint(i)] = cachedEntry{expires: time.Now().Add(time.Hour)}
	}
	if _, err := r.SettingsForDevice("one more"); err != nil {
		t.Fatal(err)
	}
	if len(r.dev) > maxCachedDevices {
		t.Errorf("%d devices are cached", len(r.dev))
	}
}
