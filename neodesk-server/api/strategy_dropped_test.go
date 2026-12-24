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
// the options of a strategy that no longer applies once more, empty, and
// then nothing (#1261).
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
	// options answers a heartbeat's options, and keeps the cursor as the
	// client does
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
		modifiedAt = answer.ModifiedAt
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
	expect("without one option", stock, map[string]string{"enable-audio": "N", "enable-file-transfer": ""})
	expect("told once", stock, map[string]string{"enable-audio": "N"})
	change(`{"enable-audio":"N"}`, false)
	// A NeoDesk app resets by itself and doesn't use up the stock client's turn
	expect("a NeoDesk app", `,"product_sku":"neodesk-desktop","telemetry_schema":1`, nil)
	expect("switched off", stock, map[string]string{"enable-audio": ""})
	expect("told once", stock, nil)
}
