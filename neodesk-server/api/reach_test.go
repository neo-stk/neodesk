package api

import (
	"encoding/json"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	"github.com/neodeskapp/neodesk/neodesk-server/security"
)

// TestReachNamesTheRealCause: the console's viewer asks why a device it
// could not find can't be reached. Offline is only a device that has not
// registered; a revoked, blocked, banned, deleted or unknown ID, a
// refused key and a paused computer each have their own reason (L550,
// L556, #465).
func TestReachNamesTheRealCause(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
	bl := security.NewBlocklist()
	srv.SetBlocklist(bl)
	for _, p := range []*db.Peer{
		{ID: "700000001"}, {ID: "700000002"}, {ID: "700000003"}, {ID: "700000004"}, {ID: "700000005"}, {ID: "700000006"},
	} {
		if err := database.UpsertPeer(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.UpdatePeerStatus("700000001", "ONLINE", "10.0.0.1", "heartbeat"); err != nil {
		t.Fatal(err)
	}
	if err := bl.BlockID("700000002", "revoked via panel"); err != nil {
		t.Fatal(err)
	}
	if err := bl.BlockID("700000009", "revoked via panel"); err != nil {
		t.Fatal(err)
	}
	if err := database.BanPeer("700000003", "test"); err != nil {
		t.Fatal(err)
	}
	if err := database.DeletePeer("700000004"); err != nil {
		t.Fatal(err)
	}
	srv.peers.Put(&peer.Entry{ID: "700000005", LastReg: time.Now()})
	srv.markPeerPaused("700000006", "10.0.0.6")

	for id, want := range map[string]string{
		"700000001": "device_offline", // a heartbeat, but not registered with the signal server
		"700000002": "device_revoked",
		"700000009": "device_revoked", // revoked and deleted: no device, still revoked
		"700000003": "device_banned",
		"700000004": "device_removed",
		"700000005": "online",
		"700000006": "device_paused", // its person paused connections (#465)
		"700000099": "device_unknown",
	} {
		status, raw := asConsole(t, srv, http.MethodGet, "/api/peers/"+id+"/reach", "")
		var out struct {
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal([]byte(raw), &out)
		if status != http.StatusOK || out.Reason != want {
			t.Errorf("%s: %d %s, want reason %s", id, status, raw, want)
		}
	}

	// last_online is an API time, null for a device never seen
	for id, want := range map[string]*regexp.Regexp{
		"700000001": regexp.MustCompile(`"last_online":"\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z"`),
		"700000003": regexp.MustCompile(`"last_online":null`),
		"700000099": regexp.MustCompile(`"last_online":null`),
	} {
		if _, raw := asConsole(t, srv, http.MethodGet, "/api/peers/"+id+"/reach", ""); !want.MatchString(raw) {
			t.Errorf("%s: %s, want last_online matching %s", id, raw, want)
		}
	}
}

// TestUnblockTakesTheIDOffTheBlocklist: an administrator unblocks a
// revoked computer from the console; the server forgets the block and
// writes it to the audit log. An ID that is not blocked is 404.
func TestUnblockTakesTheIDOffTheBlocklist(t *testing.T) {
	database := testSetupDB(t)
	defer database.Close()
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
	bl := security.NewBlocklist()
	srv.SetBlocklist(bl)
	if err := bl.BlockID("828416401", "revoked via panel"); err != nil {
		t.Fatal(err)
	}
	if status, raw := asConsole(t, srv, http.MethodPost, "/api/peers/828416401/unblock", "{}"); status != http.StatusOK {
		t.Fatalf("unblock: %d %s", status, raw)
	}
	if bl.IsIDBlocked("828416401") {
		t.Fatal("the ID is still blocked")
	}
	if status, raw := asConsole(t, srv, http.MethodPost, "/api/peers/828416401/unblock", "{}"); status != http.StatusNotFound {
		t.Fatalf("unblock again: %d %s, want 404", status, raw)
	}
}

// An ID no device has says nothing to an account that doesn't see every
// device, and stays blocked: nobody can tell whose computer it was. A
// device in its scope it still unblocks.
func TestReachAndUnblockOfAnIDWithoutADeviceNeedEveryDevice(t *testing.T) {
	srv := scopedFixture(t)
	if err := srv.db.SetRolePermission(auth.RoleOperator, auth.PermDeviceDelete, true); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"PEERAAA1", "PEERBBB2", "700000009"} {
		if err := srv.blocklist.BlockID(id, "revoked via panel"); err != nil {
			t.Fatal(err)
		}
	}
	key := map[string]string{"X-API-Key": testOperatorKey}
	for _, c := range []struct {
		id, reach string
		status    int
		unblock   int
	}{
		{"700000009", "device_unknown", http.StatusOK, http.StatusNotFound},
		{"PEERAAA1", "", http.StatusForbidden, http.StatusForbidden},
		{"PEERBBB2", "device_revoked", http.StatusOK, http.StatusOK},
	} {
		if status, body := listenerCall(t, srv, http.MethodGet, "/api/peers/"+c.id+"/reach", "", key); status != c.status || !strings.Contains(body, c.reach) {
			t.Errorf("reach of %s: %d %s, want %d %s", c.id, status, body, c.status, c.reach)
		}
		if status, body := listenerCall(t, srv, http.MethodPost, "/api/peers/"+c.id+"/unblock", "{}", key); status != c.unblock {
			t.Errorf("unblock %s: %d %s, want %d", c.id, status, body, c.unblock)
		}
		if blocked := srv.blocklist.IsIDBlocked(c.id); blocked != (c.unblock != http.StatusOK) {
			t.Errorf("%s is blocked: %v", c.id, blocked)
		}
	}
	if status, body := asConsole(t, srv, http.MethodPost, "/api/peers/700000009/unblock", "{}"); status != http.StatusOK {
		t.Errorf("an account that sees every device: %d %s", status, body)
	}
}
