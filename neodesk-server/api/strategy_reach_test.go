package api

import (
	"reflect"
	"strconv"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// groupedPanelStore is a panel store whose devices are in device groups.
type groupedPanelStore struct {
	mockPanelACLStore
	deviceGroups map[string][]string
}

func (g *groupedPanelStore) ListDeviceGroupGUIDsForPeer(peerID string) ([]string, error) {
	return g.deviceGroups[peerID], nil
}

// TestAccessRulesReachGroupsAndUsers: an access rule applies to the
// devices it names, to the devices of the users it names, to the devices in
// the device groups it is assigned to, and to the devices its Who and where
// fields name (a device group, a user group of the device's user). A rule
// for the device wins over one for its user, which wins over one for a
// group, as the sheet says (L414).
func TestAccessRulesReachGroupsAndUsers(t *testing.T) {
	database := testSetupDB(t)
	t.Cleanup(func() { database.Close() })
	users := map[string]*db.User{}
	for _, name := range []string{"alice", "bob"} {
		u := &db.User{Username: name, PasswordHash: "x", Role: "operator"}
		if err := database.CreateUser(u); err != nil {
			t.Fatal(err)
		}
		users[name] = u
	}
	for _, p := range []*db.Peer{
		{ID: "PEERAAA1", User: "alice"},
		{ID: "PEERBBB2"},
		{ID: "PEERCCC3", User: "bob"},
	} {
		if err := database.UpsertPeer(p); err != nil {
			t.Fatal(err)
		}
	}
	rule := func(guid, permissions, userGroup, deviceGroup string) {
		t.Helper()
		if err := database.CreateStrategy(&db.Strategy{GUID: guid, Name: guid, Enabled: true, Permissions: permissions,
			UserGroupGUID: userGroup, DeviceGroupGUID: deviceGroup}); err != nil {
			t.Fatal(err)
		}
	}
	rule("s-office", `{"enable-file-transfer":"N","enable-camera":"N"}`, "", "")
	rule("s-alice", `{"enable-file-transfer":"N","disable-clipboard":"Y"}`, "", "")
	rule("s-peer", `{"enable-file-transfer":"Y"}`, "", "")
	rule("s-lab", `{"enable-audio":"N"}`, "", "dg-lab")
	rule("s-ops", `{"enable-tunnel":"N"}`, "ug-ops", "")
	assign := func(guid string, peers, users, groups []string) {
		t.Helper()
		if err := database.AssignStrategy(guid, peers, users, groups); err != nil {
			t.Fatal(err)
		}
	}
	peerKey := func(id string) string {
		key, err := database.ResolvePeerAssignmentKey(id)
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	userKey, err := database.ResolveUserAssignmentKey("alice")
	if err != nil {
		t.Fatal(err)
	}
	assign("s-office", nil, nil, []string{"dg-office"})
	assign("s-alice", nil, []string{userKey}, nil)
	assign("s-peer", []string{peerKey("PEERAAA1")}, nil, nil)

	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
	srv.SetPanelStore(&groupedPanelStore{
		mockPanelACLStore: mockPanelACLStore{
			userIDs:    map[string]int64{"alice": users["alice"].ID, "bob": users["bob"].ID},
			userGroups: map[int64][]string{users["bob"].ID: {"ug-ops"}},
		},
		deviceGroups: map[string][]string{
			"PEERAAA1": {"dg-office"},
			"PEERBBB2": {"dg-office", "dg-lab"},
		},
	})
	for _, c := range []struct {
		device string
		want   map[string]string
	}{
		// the device's own rule over its user's over its group's
		{"PEERAAA1", map[string]string{"enable-file-transfer": "Y", "disable-clipboard": "Y", "enable-camera": "N"}},
		// a device group by assignment and by the rule's Where field
		{"PEERBBB2", map[string]string{"enable-file-transfer": "N", "enable-camera": "N", "enable-audio": "N"}},
		// the device's user is in the rule's user group
		{"PEERCCC3", map[string]string{"enable-tunnel": "N"}},
	} {
		if got, _ := srv.clientStrategyConfigOptions(c.device); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s gets %v, want %v", c.device, got, c.want)
		}
	}
}

// TestAccessRulesTakeTheAccountByItsName: the account of a device is the one
// with exactly the name the device gives, also when the name reads like
// another account's guid; a name that is only an account's ID is nobody's.
func TestAccessRulesTakeTheAccountByItsName(t *testing.T) {
	database := testSetupDB(t)
	t.Cleanup(func() { database.Close() })
	alice := &db.User{Username: "alice", PasswordHash: "x", Role: "operator"}
	if err := database.CreateUser(alice); err != nil {
		t.Fatal(err)
	}
	aliceKey, err := database.EnsureUserGUID(alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	twin := &db.User{Username: aliceKey, PasswordHash: "x", Role: "operator"}
	if err := database.CreateUser(twin); err != nil {
		t.Fatal(err)
	}
	twinKey, err := database.EnsureUserGUID(twin.ID)
	if err != nil {
		t.Fatal(err)
	}
	for guid, rule := range map[string]struct{ key, permissions string }{
		"s-alice": {aliceKey, `{"enable-audio":"N"}`},
		"s-twin":  {twinKey, `{"enable-tunnel":"N"}`},
	} {
		if err := database.CreateStrategy(&db.Strategy{GUID: guid, Name: guid, Enabled: true, Permissions: rule.permissions}); err != nil {
			t.Fatal(err)
		}
		if err := database.AssignStrategy(guid, nil, []string{rule.key}, nil); err != nil {
			t.Fatal(err)
		}
	}
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
	for device, c := range map[string]struct {
		user string
		want map[string]string
	}{
		"PEERAAA1": {"alice", map[string]string{"enable-audio": "N"}},
		"PEERBBB2": {aliceKey, map[string]string{"enable-tunnel": "N"}},
		"PEERCCC3": {strconv.FormatInt(alice.ID, 10), map[string]string{}},
	} {
		if err := database.UpsertPeer(&db.Peer{ID: device, User: c.user}); err != nil {
			t.Fatal(err)
		}
		if got, _ := srv.clientStrategyConfigOptions(device); !reflect.DeepEqual(got, c.want) {
			t.Errorf("the device of %q gets %v, want %v", c.user, got, c.want)
		}
	}
}

// TestAccessRulesReachTagGroups: a tag group's members are the devices
// with its tag, stored as members or not, so a rule assigned to a tag group
// or naming it in its Where field applies to them like to the members of a
// manual group (L425).
func TestAccessRulesReachTagGroups(t *testing.T) {
	database := testSetupDB(t)
	t.Cleanup(func() { database.Close() })
	for _, p := range []*db.Peer{
		{ID: "PEERAAA1", Tags: "office, Kiosk"},
		{ID: "PEERBBB2", Tags: "office"},
		{ID: "PEERCCC3"},
	} {
		if err := database.UpsertPeer(p); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []*db.Strategy{
		{GUID: "s-kiosk", Name: "Kiosk", Enabled: true, Permissions: `{"enable-file-transfer":"N"}`},
		{GUID: "s-office", Name: "Office", Enabled: true, Permissions: `{"enable-audio":"N"}`, DeviceGroupGUID: "dg-office"},
	} {
		if err := database.CreateStrategy(s); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.AssignStrategy("s-kiosk", nil, nil, []string{"dg-kiosk"}); err != nil {
		t.Fatal(err)
	}
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
	srv.SetPanelStore(&groupedPanelStore{
		mockPanelACLStore: mockPanelACLStore{groups: []db.PanelDeviceGroup{
			{ID: 1, GUID: "dg-kiosk", Name: "Kiosks", SourceType: "tag", TagFilter: "kiosk"},
			{ID: 2, GUID: "dg-office", Name: "Office", SourceType: "tag", TagFilter: "Office"},
		}},
	})
	for _, c := range []struct {
		device string
		want   map[string]string
	}{
		{"PEERAAA1", map[string]string{"enable-file-transfer": "N", "enable-audio": "N"}},
		{"PEERBBB2", map[string]string{"enable-audio": "N"}},
		{"PEERCCC3", map[string]string{}},
	} {
		if got, _ := srv.clientStrategyConfigOptions(c.device); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s gets %v, want %v", c.device, got, c.want)
		}
	}
}

// TestAccessRulesDeliverPrivacyModeAndBlockInput: a rule hands the client
// privacy mode and input blocking switched on or off, so an organisation's
// rule can keep both for its helpdesk.
func TestAccessRulesDeliverPrivacyModeAndBlockInput(t *testing.T) {
	database := testSetupDB(t)
	t.Cleanup(func() { database.Close() })
	for _, id := range []string{"PEERAAA1", "PEERBBB2"} {
		if err := database.UpsertPeer(&db.Peer{ID: id}); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []*db.Strategy{
		{GUID: "s-on", Name: "Helpdesk", Enabled: true, Permissions: `{"enable-privacy-mode":"Y","enable-block-input":"Y"}`},
		{GUID: "s-off", Name: "Kiosk", Enabled: true, Permissions: `{"enable-privacy-mode":"N","enable-block-input":"N"}`},
	} {
		if err := database.CreateStrategy(s); err != nil {
			t.Fatal(err)
		}
	}
	for guid, id := range map[string]string{"s-on": "PEERAAA1", "s-off": "PEERBBB2"} {
		key, err := database.ResolvePeerAssignmentKey(id)
		if err != nil {
			t.Fatal(err)
		}
		if err := database.AssignStrategy(guid, []string{key}, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
	for _, c := range []struct {
		device string
		want   map[string]string
	}{
		{"PEERAAA1", map[string]string{"enable-privacy-mode": "Y", "enable-block-input": "Y"}},
		{"PEERBBB2", map[string]string{"enable-privacy-mode": "N", "enable-block-input": "N"}},
	} {
		got, _ := srv.clientStrategyConfigOptions(c.device)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s gets %v, want %v", c.device, got, c.want)
		}
		if merged := mergeRustDeskStrategyOptions(nil, got); !reflect.DeepEqual(merged, c.want) {
			t.Errorf("%s: the heartbeat's config_options are %v, want %v", c.device, merged, c.want)
		}
	}
	stored, err := normalizeRustDeskStrategyPermissions([]byte(`{"enable-privacy-mode":true}`))
	if err != nil || stored != `{"enable-privacy-mode":"Y"}` {
		t.Errorf("the API server stores %s (%v), want privacy mode on", stored, err)
	}
}
