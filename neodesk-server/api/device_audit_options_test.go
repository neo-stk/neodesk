package api

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// auditServer is an API server whose database has the console's Wazuh
// tables, a device on every system the audit file knows of, and one
// registration NeoDesk made for each device's agent through connection
// wzc_audit, which is on and has its audit file switch as switchOn says.
func auditServer(t *testing.T, switchOn bool) (*Server, map[string]*db.Peer) {
	t.Helper()
	srv, peers, _ := auditServerAt(t, switchOn)
	return srv, peers
}

// auditServerAt is auditServer, with the path of its database.
func auditServerAt(t *testing.T, switchOn bool) (*Server, map[string]*db.Peer, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	database, err := db.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	database.Migrate()
	peers := map[string]*db.Peer{
		"windows":       {ID: "AUDWIN01", Hostname: "win", OS: "Windows 11", DeviceType: "neodesk", Status: "OFFLINE"},
		"linux-head":    {ID: "AUDLNX01", Hostname: "srv", OS: "Linux", DeviceType: headlessSKU, Status: "OFFLINE"},
		"linux-desktop": {ID: "AUDLNX02", Hostname: "desk", OS: "Linux", DeviceType: "neodesk", Status: "OFFLINE"},
		"linux-companion": {ID: "AUDLNX03", Hostname: "comp", OS: "Linux", DeviceType: "neodesk-support",
			Status: "OFFLINE"},
		"macos":   {ID: "AUDMAC01", Hostname: "mac", OS: "Mac OS", DeviceType: "neodesk", Status: "OFFLINE"},
		"unknown": {ID: "AUDNEW01", Hostname: "new", OS: "", DeviceType: "neodesk", Status: "OFFLINE"},
	}
	for _, p := range peers {
		if err := database.UpsertPeer(p); err != nil {
			t.Fatal(err)
		}
	}
	sdb, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sdb.Close() })
	ctx := context.Background()
	if err := sdb.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := wazuh.Ensure(ctx, sdb); err != nil {
		t.Fatal(err)
	}
	on := 0
	if switchOn {
		on = 1
	}
	if _, err := sdb.Exec(ctx, `INSERT INTO wazuh_connections (id, scope, name, enabled, api_url, api_user, created_ms, updated_ms, audit_file)
		VALUES ('wzc_audit', 'server', 'Wazuh', 1, 'https://wazuh.example:55000', 'neodesk', 1, 1, ?)`, on); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, p := range peers {
		n++
		if _, err := sdb.Exec(ctx, `INSERT INTO wazuh_registrations (connection_id, agent_id, registered_ms, device_id, device_key, key_fp, created_ms)
			VALUES ('wzc_audit', ?, 1, ?, '', 'fp', 1)`, n, p.ID); err != nil {
			t.Fatal(err)
		}
	}
	return &Server{db: database}, peers, path
}

func options(pairs ...string) map[string]string {
	out := map[string]string{}
	for i := 0; i+1 < len(pairs); i += 2 {
		out[pairs[i]] = pairs[i+1]
	}
	return out
}

// An access rule's two audit file options reach every app that writes the
// file: on Windows, macOS and Linux, and not a phone or a device whose
// system the server doesn't know. They leave the rule's other options to
// the strategy.
func TestAuditFileOptionsReachEveryDesktopSystem(t *testing.T) {
	srv, peers := auditServer(t, false)
	peers["phone"] = &db.Peer{ID: "AUDPHN01", OS: "Android 16", DeviceType: "neodesk"}
	want := map[string]bool{"windows": true, "linux-head": true, "linux-desktop": true, "linux-companion": true, "macos": true}
	for name, p := range peers {
		strategy := options(optionAuditFile, "Y", optionAuditFileNames, "N", "enable-audio", "Y")
		got, _ := srv.deviceAuditOptions(p.ID, p, strategy)
		if want[name] {
			if !reflect.DeepEqual(got, options(optionAuditFile, "Y", optionAuditFileNames, "N")) {
				t.Errorf("%s: got %v", name, got)
			}
		} else if len(got) != 0 {
			t.Errorf("%s: held back, but got %v", name, got)
		}
		if !reflect.DeepEqual(strategy, options("enable-audio", "Y")) {
			t.Errorf("%s: the strategy keeps %v", name, strategy)
		}
	}
}

// A device whose agent NeoDesk registered gets nd-audit-file Y only while
// the connection's switch is on, and never the file names; a rule's own
// value wins, also its N.
func TestAuditFileFollowsTheConnectionSwitch(t *testing.T) {
	srv, peers := auditServer(t, false)
	win := peers["windows"]
	if got, _ := srv.deviceAuditOptions(win.ID, win, map[string]string{}); len(got) != 0 {
		t.Fatalf("switch off (the default): got %v", got)
	}

	srv, peers = auditServer(t, true)
	win = peers["windows"]
	for _, p := range []*db.Peer{win, peers["linux-head"], peers["linux-desktop"], peers["macos"]} {
		if got, _ := srv.deviceAuditOptions(p.ID, p, map[string]string{}); !reflect.DeepEqual(got, options(optionAuditFile, "Y")) {
			t.Errorf("%s with the switch on: got %v", p.ID, got)
		}
	}
	if got, _ := srv.deviceAuditOptions(win.ID, win, options(optionAuditFile, "N")); !reflect.DeepEqual(got, options(optionAuditFile, "N")) {
		t.Errorf("a rule's N: got %v", got)
	}
	other := &db.Peer{ID: "AUDWIN99", OS: "Windows 11", DeviceType: "neodesk"}
	if got, _ := srv.deviceAuditOptions(other.ID, other, map[string]string{}); len(got) != 0 {
		t.Errorf("a device without a registration: got %v", got)
	}
}

// An access rule assigned to a device carries both audit file options
// through what the API server stores and what it resolves for the
// device's heartbeat.
func TestAccessRulesCarryTheAuditFileOptions(t *testing.T) {
	database := testSetupDB(t)
	t.Cleanup(func() { database.Close() })
	if err := database.UpsertPeer(&db.Peer{ID: "AUDWIN01"}); err != nil {
		t.Fatal(err)
	}
	stored, err := normalizeRustDeskStrategyPermissions([]byte(`{"nd-audit-file":true,"nd-audit-file-names":"N"}`))
	if err != nil || stored != `{"nd-audit-file":"Y","nd-audit-file-names":"N"}` {
		t.Fatalf("the API server stores %s (%v)", stored, err)
	}
	if err := database.CreateStrategy(&db.Strategy{GUID: "s-audit", Name: "Audit", Enabled: true, Permissions: stored}); err != nil {
		t.Fatal(err)
	}
	key, err := database.ResolvePeerAssignmentKey("AUDWIN01")
	if err != nil {
		t.Fatal(err)
	}
	if err := database.AssignStrategy("s-audit", []string{key}, nil, nil); err != nil {
		t.Fatal(err)
	}
	srv := &Server{db: database}
	if got, _ := srv.clientStrategyConfigOptions("AUDWIN01"); !reflect.DeepEqual(got, options(optionAuditFile, "Y", optionAuditFileNames, "N")) {
		t.Errorf("the device's rule options are %v", got)
	}
}

// An agent someone else installed that NeoDesk took over ("Let NeoDesk
// manage it", whose confirmation names the device audit file) counts as
// one NeoDesk manages once the takeover is confirmed; a pending one
// doesn't.
func TestAuditFileFollowsTheSwitchForAgentsNeoDeskTookOver(t *testing.T) {
	srv, _, path := auditServerAt(t, true)
	sdb, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sdb.Close() })
	for _, a := range []struct {
		device  string
		pending int
	}{{"AUDWIN50", 0}, {"AUDWIN51", 1}} {
		if _, err := sdb.Exec(context.Background(), `INSERT INTO wazuh_adoptions (connection_id, agent_id, registered_ms, device_id, device_key, key_fp, created_ms, pending)
			VALUES ('wzc_audit', ?, 1, ?, '', 'fp', 1, ?)`, "a-"+a.device, a.device, a.pending); err != nil {
			t.Fatal(err)
		}
	}
	taken := &db.Peer{ID: "AUDWIN50", OS: "Windows 11", DeviceType: "neodesk"}
	if got, _ := srv.deviceAuditOptions(taken.ID, taken, map[string]string{}); !reflect.DeepEqual(got, options(optionAuditFile, "Y")) {
		t.Errorf("an agent NeoDesk took over: got %v", got)
	}
	pending := &db.Peer{ID: "AUDWIN51", OS: "Windows 11", DeviceType: "neodesk"}
	if got, _ := srv.deviceAuditOptions(pending.ID, pending, map[string]string{}); len(got) != 0 {
		t.Errorf("a takeover not confirmed yet: got %v", got)
	}
}
