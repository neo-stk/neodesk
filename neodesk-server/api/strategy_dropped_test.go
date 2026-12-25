package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// TestStockClientLosesTheOptionsOfARemovedStrategy: a stock RustDesk client
// keeps an option until an answer names it with an empty value, so it gets
// the options of a strategy that no longer applies empty, until it has taken
// one of those answers, and then nothing (#1261).
func TestStockClientLosesTheOptionsOfARemovedStrategy(t *testing.T) {
	database := testSetupDB(t)
	t.Cleanup(func() { database.Close() })
	const id, uuid = "PEERAAA1", "dXVpZC1h"
	if err := database.UpsertPeer(&db.Peer{ID: id, UUID: uuid, Hostname: "pc"}); err != nil {
		t.Fatal(err)
	}
	strategy := &db.Strategy{GUID: "s1", Name: "s1", Enabled: true, Permissions: `{"enable-file-transfer":"N","enable-audio":"N"}`}
	if err := database.CreateStrategy(strategy); err != nil {
		t.Fatal(err)
	}
	key, err := database.ResolvePeerAssignmentKey(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.AssignStrategy("s1", []string{key}, nil, nil); err != nil {
		t.Fatal(err)
	}
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
	modifiedAt := json.Number("0")
	// lost: the client doesn't get the answer and keeps the modified_at of
	// the one before
	lost := false
	// options answers a heartbeat's options, and keeps the modified_at as
	// the client does
	options := func(extra string) map[string]string {
		t.Helper()
		body := `{"id":"` + id + `","uuid":"` + uuid + `","modified_at":` + modifiedAt.String() + extra + `}`
		rec := httptest.NewRecorder()
		srv.handleClientHeartbeat(rec, httptest.NewRequest(http.MethodPost, "/api/heartbeat", strings.NewReader(body)))
		var answer struct {
			ModifiedAt json.Number `json:"modified_at"`
			Strategy   struct {
				Options map[string]string `json:"config_options"`
			} `json:"strategy"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			t.Fatalf("%v: %s", err, rec.Body)
		}
		if !lost {
			modifiedAt = answer.ModifiedAt
		}
		return answer.Strategy.Options
	}
	const stock = `,"ver":1005005`
	expect := func(step, extra string, want map[string]string) {
		t.Helper()
		if got := options(extra); len(got)+len(want) > 0 && !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", step, got, want)
		}
	}
	change := func(permissions string, enabled bool) {
		t.Helper()
		strategy.Permissions, strategy.Enabled = permissions, enabled
		if err := database.UpdateStrategy("s1", strategy); err != nil {
			t.Fatal(err)
		}
	}

	both := map[string]string{"enable-file-transfer": "N", "enable-audio": "N"}
	expect("with the strategy", stock, both)
	expect("with the strategy again", stock, both)
	change(`{"enable-audio":"N"}`, true)
	withoutFiles := map[string]string{"enable-audio": "N", "enable-file-transfer": ""}
	lost = true
	expect("without one option, the answer lost", stock, withoutFiles)
	expect("lost again", stock, withoutFiles)
	lost = false
	expect("the answer arrives", stock, withoutFiles)
	expect("taken", stock, map[string]string{"enable-audio": "N"})
	change(`{"enable-audio":"N"}`, false)
	// A NeoDesk app resets by itself and says nothing about the stock client
	expect("a NeoDesk app", `,"product_sku":"neodesk-desktop","telemetry_schema":1`, nil)
	noAudio := map[string]string{"enable-audio": ""}
	expect("switched off", stock, noAudio)
	// Someone else's heartbeat with the same ID carries another modified_at
	own := modifiedAt
	modifiedAt = "7"
	expect("another client under the ID", stock, noAudio)
	modifiedAt = own
	expect("taken", stock, nil)
	expect("and nothing after it", stock, nil)

	// A second option goes while the client hasn't taken the first
	change(`{"enable-file-transfer":"N","enable-audio":"N"}`, true)
	expect("set again", stock, both)
	lost = true
	change(`{"enable-audio":"N"}`, true)
	expect("one goes", stock, withoutFiles)
	change(`{"enable-audio":"N"}`, false)
	lost = false
	expect("the other too", stock, map[string]string{"enable-audio": "", "enable-file-transfer": ""})
	expect("both taken", stock, nil)
	// Set again before the client took the empty one: it isn't dropped
	change(`{"enable-audio":"N"}`, true)
	expect("audio is back", stock, map[string]string{"enable-audio": "N"})
	change(`{"enable-audio":"N"}`, false)
	lost = true
	expect("audio goes", stock, noAudio)
	change(`{"enable-audio":"N"}`, true)
	expect("and is back", stock, map[string]string{"enable-audio": "N"})
}

// unreadableStrategies fails one read of what an access rule applies to.
type unreadableStrategies struct {
	db.Database
	fails string
}

func (d *unreadableStrategies) ListStrategies() ([]*db.Strategy, error) {
	if d.fails == "rules" {
		return nil, errUnreadable
	}
	return d.Database.ListStrategies()
}

func (d *unreadableStrategies) GetStrategyAssignmentSummary(guid string) (*db.StrategyAssignmentSummary, error) {
	if d.fails == "assignments" {
		return nil, errUnreadable
	}
	return d.Database.GetStrategyAssignmentSummary(guid)
}

func (d *unreadableStrategies) DeviceOrgIDs(deviceID string) ([]string, error) {
	if d.fails == "organizations" {
		return nil, errUnreadable
	}
	return d.Database.DeviceOrgIDs(deviceID)
}

func (d *unreadableStrategies) WazuhAuditFileWanted(deviceID string) (bool, error) {
	if d.fails == "audit file" {
		return false, errUnreadable
	}
	return d.Database.WazuhAuditFileWanted(deviceID)
}

// unreadablePanelGroups fails the read of a device's groups.
type unreadablePanelGroups struct {
	groupedPanelStore
	database *unreadableStrategies
}

func (g *unreadablePanelGroups) ListDeviceGroupGUIDsForPeer(peerID string) ([]string, error) {
	if g.database.fails == "groups" {
		return nil, errUnreadable
	}
	return g.groupedPanelStore.ListDeviceGroupGUIDsForPeer(peerID)
}

// TestAFailedReadLeavesTheDeviceItsOptions: while the server can't read what
// applies to a device, its answer names no option, says so with a strategy
// that is null, which every app skips, and keeps what a RustDesk client got.
func TestAFailedReadLeavesTheDeviceItsOptions(t *testing.T) {
	real := testSetupDB(t)
	t.Cleanup(func() { real.Close() })
	const id, uuid = "PEERAAA1", "dXVpZC1h"
	if err := real.UpsertPeer(&db.Peer{ID: id, UUID: uuid, Hostname: "pc", OS: "Windows"}); err != nil {
		t.Fatal(err)
	}
	if err := real.CreateStrategy(&db.Strategy{GUID: "s1", Name: "s1", Enabled: true, Permissions: `{"enable-file-transfer":"N"}`, DeviceGroupGUID: "dg-1"}); err != nil {
		t.Fatal(err)
	}
	database := &unreadableStrategies{Database: real}
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
	srv.SetPanelStore(&unreadablePanelGroups{groupedPanelStore{deviceGroups: map[string][]string{id: {"dg-1"}}}, database})
	heartbeat := func() map[string]json.RawMessage {
		t.Helper()
		rec := httptest.NewRecorder()
		srv.handleClientHeartbeat(rec, httptest.NewRequest(http.MethodPost, "/api/heartbeat", strings.NewReader(`{"id":"`+id+`","uuid":"`+uuid+`","modified_at":77,"ver":1005005}`)))
		var answer map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			t.Fatalf("%v: %s", err, rec.Body)
		}
		return answer
	}
	const options = `{"config_options":{"enable-file-transfer":"N"}}`
	if got := string(heartbeat()["strategy"]); got != options {
		t.Fatalf("the device gets %s, want %s", got, options)
	}
	sent, err := real.GetConfig(strategySentPrefix + id)
	if err != nil || sent == "" {
		t.Fatalf("options sent: %q, %v", sent, err)
	}
	for _, fails := range []string{"rules", "assignments", "groups", "organizations", "audit file"} {
		database.fails = fails
		if answer := heartbeat(); string(answer["strategy"]) != "null" || string(answer["modified_at"]) != "77" {
			t.Errorf("%s unreadable: strategy %s, modified_at %s; want null and the client's own 77", fails, answer["strategy"], answer["modified_at"])
		}
		if now, err := real.GetConfig(strategySentPrefix + id); err != nil || now != sent {
			t.Errorf("%s unreadable: options sent %q, %v; want them unchanged", fails, now, err)
		}
	}
	database.fails = ""
	if got := string(heartbeat()["strategy"]); got != options {
		t.Errorf("readable again: the device gets %s, want %s", got, options)
	}
}
