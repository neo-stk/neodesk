package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/kxseen"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

func keyExchangeCall(t *testing.T, srv *Server, method, body string) (int, keyExchangeAnswer) {
	t.Helper()
	req := httptest.NewRequest(method, "/api/key-exchange", bytes.NewBufferString(body))
	rec := httptest.NewRecorder()
	if method == http.MethodGet {
		srv.handleGetKeyExchange(rec, req)
	} else {
		srv.handleSetKeyExchange(rec, req)
	}
	var answer keyExchangeAnswer
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			t.Fatalf("%s: %v (%s)", method, err, rec.Body.String())
		}
	}
	return rec.Code, answer
}

// The setting lists the devices that last ran version 0, says how many
// the server has not seen yet, and stores and applies a minimum from 0 to
// the newest version the server speaks.
func TestTheKeyExchangeMinimumListsOldDevicesAndApplies(t *testing.T) {
	database := testSetupDB(t)
	t.Cleanup(func() { database.Close() })
	cfg := config.DefaultConfig()
	srv := New(cfg, database, peer.NewMap(), nil, "test")
	book := kxseen.New(database)
	srv.SetKxBook(book)
	for _, p := range []*db.Peer{
		{ID: "KXOLD0001", Hostname: "old-pc", OS: "Windows", Version: "1.6.0-rc.3"},
		{ID: "KXNEW0001", Hostname: "new-pc", OS: "Windows"},
		{ID: "KXUNSEEN1", Hostname: "quiet-pc", OS: "Linux"},
		{ID: "KXSTOCK01", Hostname: "stock-pc", OS: "macOS", Version: "1.4.4"},
	} {
		if err := database.UpsertPeer(p); err != nil {
			t.Fatal(err)
		}
	}
	book.Note("KXOLD0001", 0, kxseen.SourceSignal)
	book.Note("KXNEW0001", 2, kxseen.SourceApp)
	book.Note("KXSTOCK01", 0, kxseen.SourceSignal)
	// A device the console no longer has is not listed
	book.Note("KXGONE001", 0, kxseen.SourceSignal)

	status, answer := keyExchangeCall(t, srv, http.MethodGet, "")
	if status != http.StatusOK || answer.MinVersion != 0 || answer.NewestVersion != 2 || answer.Version2Apps == nil {
		t.Fatalf("GET = %d %+v", status, answer)
	}
	var ids []string
	for _, d := range answer.OldDevices {
		ids = append(ids, d.ID)
		if d.KxVersion != 0 || d.Source != kxseen.SourceSignal || d.SeenAt.IsZero() {
			t.Errorf("old device %+v", d)
		}
	}
	if len(ids) != 2 || ids[0] != "KXOLD0001" || ids[1] != "KXSTOCK01" {
		t.Fatalf("old devices %v, want KXOLD0001 and KXSTOCK01", ids)
	}
	if answer.OldDevices[0].Name != "old-pc" || answer.OldDevices[0].AppVersion != "1.6.0-rc.3" {
		t.Errorf("old device %+v", answer.OldDevices[0])
	}
	if answer.UnseenDevicesCount != 1 {
		t.Errorf("unseen %d, want 1", answer.UnseenDevicesCount)
	}

	for _, bad := range []string{`{}`, `{"min_version":3}`, `{"min_version":-1}`, `{"min_version":"1"}`, `{"min_version":1.5}`, `not json`} {
		if status, _ := keyExchangeCall(t, srv, http.MethodPut, bad); status != http.StatusBadRequest {
			t.Errorf("PUT %s = %d, want 400", bad, status)
		}
	}
	if cfg.MinKxVersion() != 0 {
		t.Fatal("a refused PUT changed the minimum")
	}

	status, answer = keyExchangeCall(t, srv, http.MethodPut, `{"min_version":1}`)
	if status != http.StatusOK || answer.MinVersion != 1 || cfg.MinKxVersion() != 1 {
		t.Fatalf("PUT 1 = %d %+v, applied %d", status, answer, cfg.MinKxVersion())
	}
	if stored, _ := database.GetConfig(config.MinKxVersionKey); stored != "1" {
		t.Errorf("stored %q, want 1", stored)
	}
	// The next start reads it back
	again := config.DefaultConfig()
	if v, err := ApplyMinKxVersion(again, database); err != nil || v != 1 || again.MinKxVersion() != 1 {
		t.Fatalf("read back %d, %v", v, err)
	}

	if status, answer = keyExchangeCall(t, srv, http.MethodPut, `{"min_version":0}`); status != http.StatusOK || answer.MinVersion != 0 || cfg.MinKxVersion() != 0 {
		t.Errorf("PUT 0 = %d %+v", status, answer)
	}
}

// Version 2 can be required once both apps that have it are released, and the
// devices on version 1 are listed from then on.
func TestVersion2NeedsReleasedApps(t *testing.T) {
	database := testSetupDB(t)
	t.Cleanup(func() { database.Close() })
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
	book := kxseen.New(database)
	srv.SetKxBook(book)
	if err := database.UpsertPeer(&db.Peer{ID: "KXONE0001"}); err != nil {
		t.Fatal(err)
	}
	book.Note("KXONE0001", 1, kxseen.SourceApp)
	before := crypto.Kx2Apps
	t.Cleanup(func() { crypto.Kx2Apps = before })
	for _, c := range []struct {
		apps   crypto.KxApps
		status int
		listed int
	}{
		{crypto.KxApps{}, http.StatusBadRequest, 0},
		{crypto.KxApps{Desktop: "9.1.0"}, http.StatusBadRequest, 0},
		{crypto.KxApps{Companion: "9.2.0"}, http.StatusBadRequest, 0},
		{crypto.KxApps{Desktop: "9.1.0", Companion: "9.2.0"}, http.StatusOK, 1},
	} {
		crypto.Kx2Apps = c.apps
		_, answer := keyExchangeCall(t, srv, http.MethodGet, "")
		if len(answer.OldDevices) != c.listed {
			t.Errorf("%+v: %d devices listed, want %d", c.apps, len(answer.OldDevices), c.listed)
		}
		if named := answer.Version2Apps != nil && *answer.Version2Apps == c.apps; named != (c.status == http.StatusOK) {
			t.Errorf("%+v: the answer names %+v", c.apps, answer.Version2Apps)
		}
		if status, _ := keyExchangeCall(t, srv, http.MethodPut, `{"min_version":2}`); status != c.status {
			t.Errorf("%+v: requiring version 2 answers %d, want %d", c.apps, status, c.status)
		}
	}
}

// A server set back to an older version finds a minimum it doesn't know. It
// takes its own newest one, refuses what that refuses, and leaves the row.
func TestAStoredMinimumTheServerDoesntSpeakIsItsNewestVersion(t *testing.T) {
	database := testSetupDB(t)
	t.Cleanup(func() { database.Close() })
	for _, raw := range []string{"7", "one", "-1"} {
		if err := database.SetConfig(config.MinKxVersionKey, raw); err != nil {
			t.Fatal(err)
		}
		cfg := config.DefaultConfig()
		if v, err := ApplyMinKxVersion(cfg, database); err == nil || v != crypto.KxVersionLatest || cfg.MinKxVersion() != v {
			t.Errorf("%q: %d in force, %v", raw, v, err)
		}
		if stored, _ := database.GetConfig(config.MinKxVersionKey); stored != raw {
			t.Errorf("the stored value %q became %q", raw, stored)
		}
	}
	// A reload that can't read the row
	cfg := config.DefaultConfig()
	cfg.SetMinKxVersion(1)
	database.Close()
	if v, err := ApplyMinKxVersion(cfg, database); err == nil || v != 1 || cfg.MinKxVersion() != 1 {
		t.Errorf("a failed read left %d in force, %v", cfg.MinKxVersion(), err)
	}
}

// The minimum goes to the app only inside the signed answer to its
// sealed heartbeat, and the app's report of its own version counts only
// from inside its sealed heartbeat.
func TestTheSealedHeartbeatCarriesTheMinimumBothWays(t *testing.T) {
	srv, deviceID, deviceUUID, priv, responsePub, responsePriv := newConnectionModeFixture(t)
	book := kxseen.New(srv.db)
	srv.SetKxBook(book)
	srv.cfg.SetMinKxVersion(1)
	identity := func() map[string]any {
		body := desktopIdentity(deviceID, deviceUUID, "normal")
		body["kx_version"] = 1
		return body
	}

	// Plain: no minimum in the answer, the report doesn't count
	raw, _ := json.Marshal(identity())
	req := httptest.NewRequest(http.MethodPost, "/api/heartbeat", bytes.NewReader(raw))
	req.RemoteAddr = "198.51.100.10:1234"
	rec := httptest.NewRecorder()
	srv.handleClientHeartbeat(rec, req)
	if bytes.Contains(rec.Body.Bytes(), []byte("min_kx_version")) {
		t.Fatalf("a plain answer carries the minimum: %s", rec.Body.String())
	}
	if all, _ := book.All(); len(all) != 0 {
		t.Fatalf("a plain heartbeat's report was noted: %+v", all)
	}

	answer := postHeartbeat(t, srv, deviceID, deviceUUID, sealClientHeartbeat(t, srv, deviceID, priv, 1, identity(), responsePub))
	sealed := openSealedHeartbeat(t, srv, answer, responsePriv)
	if got, ok := sealed["min_kx_version"].(float64); !ok || got != 1 {
		t.Fatalf("sealed min_kx_version = %v", sealed["min_kx_version"])
	}
	if _, plain := answer["min_kx_version"]; plain {
		t.Fatal("the minimum is also outside the envelope")
	}
	all, _ := book.All()
	if s, ok := all[deviceID]; !ok || s.Version != 1 || s.Source != kxseen.SourceApp {
		t.Fatalf("noted %+v", all)
	}

	// Minimum 0 goes out as 0, so an app forgets an older minimum
	srv.cfg.SetMinKxVersion(0)
	sealed = openSealedHeartbeat(t, srv, postHeartbeat(t, srv, deviceID, deviceUUID, sealClientHeartbeat(t, srv, deviceID, priv, 2, identity(), responsePub)), responsePriv)
	if got, ok := sealed["min_kx_version"].(float64); !ok || got != 0 {
		t.Fatalf("sealed min_kx_version = %v at minimum 0", sealed["min_kx_version"])
	}
}

// The sealed answer says that the ID server's WebSocket runs the key exchange
// for an app that asks. A plain answer, which anyone in between can write,
// doesn't.
func TestTheSealedHeartbeatNamesTheWebSocketsKeyExchange(t *testing.T) {
	srv, deviceID, deviceUUID, priv, responsePub, responsePriv := newConnectionModeFixture(t)
	identity := desktopIdentity(deviceID, deviceUUID, "normal")

	raw, _ := json.Marshal(identity)
	rec := httptest.NewRecorder()
	srv.handleClientHeartbeat(rec, httptest.NewRequest(http.MethodPost, "/api/heartbeat", bytes.NewReader(raw)))
	if rec.Code != http.StatusOK || bytes.Contains(rec.Body.Bytes(), []byte("ws_kx")) {
		t.Fatalf("plain answer: %d %s", rec.Code, rec.Body.String())
	}

	answer := postHeartbeat(t, srv, deviceID, deviceUUID, sealClientHeartbeat(t, srv, deviceID, priv, 1, identity, responsePub))
	if _, plain := answer["ws_kx"]; plain {
		t.Error("ws_kx is outside the envelope")
	}
	if sealed := openSealedHeartbeat(t, srv, answer, responsePriv); sealed["ws_kx"] != true {
		t.Errorf("sealed ws_kx = %v", sealed["ws_kx"])
	}
}
