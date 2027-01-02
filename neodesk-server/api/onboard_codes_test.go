package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/cluster"
	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/peer"
	"github.com/neo-stk/neodesk/neodesk-server/security"
)

// onboardStores runs a test on a new SQLite database and, when
// NEODESK_TEST_POSTGRES_DSN names a server, on a schema of its own on
// PostgreSQL.
func onboardStores(t *testing.T, test func(t *testing.T, srv *Server)) {
	storetest.Each(t, func(t *testing.T, sdb *store.DB) {
		test(t, onboardServer(storetest.GoServer(t, sdb)))
	})
}

func onboardServer(database db.Database) *Server {
	cfg := config.DefaultConfig()
	cfg.EnrollmentMode = config.EnrollmentModeManaged
	return New(cfg, database, peer.NewMap(), nil, "1.0.0-test")
}

type onboardAnswer struct {
	Success bool        `json:"success"`
	Error   string      `json:"error"`
	Message string      `json:"message"`
	Code    string      `json:"code"`
	Reason  string      `json:"reason"`
	Record  onboardCode `json:"record"`
	Codes   []onboardCode
	Created bool `json:"created"`
	Removed bool `json:"removed"`
	Device  struct {
		ID      string `json:"id"`
		Created bool   `json:"created"`
	} `json:"device"`
}

func onboardCall(t *testing.T, srv *Server, method, path string, body any) (int, onboardAnswer) {
	t.Helper()
	text := ""
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		text = string(data)
	}
	status, raw := asConsole(t, srv, method, path, text)
	var out onboardAnswer
	if strings.HasPrefix(raw, "{") {
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatalf("%s %s: %v: %s", method, path, err, raw)
		}
	}
	return status, out
}

func makeOnboardCode(t *testing.T, srv *Server, body map[string]any) onboardAnswer {
	t.Helper()
	if _, ok := body["ttl_seconds"]; !ok {
		body["ttl_seconds"] = 3600
	}
	if _, ok := body["max_uses"]; !ok {
		body["max_uses"] = 1
	}
	status, out := onboardCall(t, srv, http.MethodPost, "/api/onboard/codes", body)
	if status != http.StatusCreated || !out.Success {
		t.Fatalf("create: %d %+v", status, out)
	}
	return out
}

func TestOnboardCodesAreMadeWithTheirFields(t *testing.T) {
	onboardStores(t, func(t *testing.T, srv *Server) {
		out := makeOnboardCode(t, srv, map[string]any{
			"kind": "join", "name": "Front desk", "folder_id": 7, "email": "ana@example.com",
			"ttl_seconds": 7 * 24 * 3600, "max_uses": 3, "created_by_id": 42,
		})
		if !validOnboardCodeFormat(out.Code) || len(out.Code) != onboardCodeLen {
			t.Fatalf("code %q", out.Code)
		}
		r := out.Record
		if r.Kind != "join" || r.Name != "Front desk" || r.FolderID != 7 || r.Email != "ana@example.com" ||
			r.MaxUses != 3 || r.UsesLeft != 3 || r.CreatedByID != 42 || r.CreatedBy != consoleBridge.Username {
			t.Fatalf("record %+v", r)
		}
		if got := r.ExpiresAt.Sub(r.CreatedAt.Time); got != 7*24*time.Hour {
			t.Fatalf("lifetime %v", got)
		}
		// Only the hash is stored.
		raw, _ := srv.db.GetConfig(pairingCodePrefix + pairingCodeHash(out.Code))
		if raw == "" || strings.Contains(raw, out.Code) {
			t.Fatalf("stored record %q", raw)
		}
	})
}

func TestOnboardCodeCreationChecksItsFields(t *testing.T) {
	onboardStores(t, func(t *testing.T, srv *Server) {
		for name, tc := range map[string]struct {
			body map[string]any
			want string
		}{
			"no kind":         {map[string]any{"ttl_seconds": 3600, "max_uses": 1}, "invalid_kind"},
			"pairing kind":    {map[string]any{"kind": "", "ttl_seconds": 3600, "max_uses": 1}, "invalid_kind"},
			"too short":       {map[string]any{"kind": "join", "ttl_seconds": 60, "max_uses": 1}, "invalid_lifetime"},
			"too long":        {map[string]any{"kind": "join", "ttl_seconds": 31 * 24 * 3600, "max_uses": 1}, "invalid_lifetime"},
			"no uses":         {map[string]any{"kind": "join", "ttl_seconds": 3600, "max_uses": 0}, "invalid_uses"},
			"too many uses":   {map[string]any{"kind": "join", "ttl_seconds": 3600, "max_uses": 1001}, "invalid_uses"},
			"negative folder": {map[string]any{"kind": "join", "ttl_seconds": 3600, "max_uses": 1, "folder_id": -1}, "invalid_folder"},
		} {
			status, out := onboardCall(t, srv, http.MethodPost, "/api/onboard/codes", tc.body)
			if status != http.StatusBadRequest || out.Error != tc.want {
				t.Errorf("%s: %d %+v, want 400 %s", name, status, out, tc.want)
			}
		}
	})
}

func TestOnboardRoutesAnswerOnlyInProcess(t *testing.T) {
	srv := onboardServer(testSetupDB(t))
	mux := srv.mux.get(srv)
	for _, path := range []string{"/api/onboard/codes", "/api/onboard/codes/lookup", "/api/onboard/codes/redeem", "/api/onboard/devices"} {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"kind":"join","ttl_seconds":3600,"max_uses":1}`))
		req.RemoteAddr = "127.0.0.1:5000"
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s from the listener: %d %s", path, rec.Code, rec.Body.String())
		}
	}
	if n, err := srv.liveOnboardCount(); err != nil || n != 0 {
		t.Fatalf("a listener request made a code: %d %v", n, err)
	}
}

func TestEveryUnusableCodeGetsTheSameAnswer(t *testing.T) {
	onboardStores(t, func(t *testing.T, srv *Server) {
		expired := makeOnboardCode(t, srv, map[string]any{"kind": "join"})
		revoked := makeOnboardCode(t, srv, map[string]any{"kind": "join"})
		used := makeOnboardCode(t, srv, map[string]any{"kind": "support"})
		support := makeOnboardCode(t, srv, map[string]any{"kind": "support"})

		later := time.Now().Add(2 * time.Hour)
		if status, _ := onboardCall(t, srv, http.MethodDelete, "/api/onboard/codes/"+revoked.Record.ID, nil); status != http.StatusOK {
			t.Fatalf("revoke: %d", status)
		}
		if status, _ := onboardCall(t, srv, http.MethodPost, "/api/onboard/codes/redeem", map[string]any{"code": used.Code, "kind": "support"}); status != http.StatusOK {
			t.Fatalf("redeem: %d", status)
		}

		want := `{"error":"invalid_or_expired","success":false}`
		check := func(name, path string, body any) {
			t.Helper()
			data, _ := json.Marshal(body)
			status, raw := asConsole(t, srv, http.MethodPost, path, string(data))
			if status != http.StatusNotFound || raw != want {
				t.Errorf("%s: %d %s", name, status, raw)
			}
		}
		check("wrong code", "/api/onboard/codes/lookup", map[string]any{"code": "ZZZZ-ZZZZ"})
		check("wrong form", "/api/onboard/codes/lookup", map[string]any{"code": "ABC"})
		check("revoked", "/api/onboard/codes/lookup", map[string]any{"code": revoked.Code})
		check("used", "/api/onboard/codes/lookup", map[string]any{"code": used.Code})
		check("wrong kind", "/api/onboard/codes/redeem", map[string]any{"code": support.Code, "kind": "join"})
		check("pairing code", "/api/onboard/codes/lookup", map[string]any{"code": mintCode(t, srv, "desk")})

		srv.now = func() time.Time { return later }
		check("expired", "/api/onboard/codes/lookup", map[string]any{"code": expired.Code})
		if raw, _ := srv.db.GetConfig(pairingCodePrefix + pairingCodeHash(expired.Code)); raw != "" {
			t.Fatal("the expired record is still there")
		}
	})
}

func TestJoinRedeemAdmitsTheDeviceInManagedMode(t *testing.T) {
	onboardStores(t, func(t *testing.T, srv *Server) {
		code := makeOnboardCode(t, srv, map[string]any{"kind": "join", "name": "Reception PC"}).Code
		_ = srv.db.SetConfig(pendingDevicePrefix+"123456789", `{"device_id":"123456789"}`)
		status, out := onboardCall(t, srv, http.MethodPost, "/api/onboard/codes/redeem", map[string]any{
			"code": code, "kind": "join",
			"device": map[string]any{"device_id": "123456789", "uuid": "u-1", "hostname": "reception", "platform": "Windows"},
		})
		if status != http.StatusOK || !out.Success || !out.Device.Created || out.Device.ID != "123456789" || out.Record.UsesLeft != 0 {
			t.Fatalf("redeem: %d %+v", status, out)
		}
		p, err := srv.db.GetPeer("123456789")
		if err != nil || p == nil {
			t.Fatalf("no peer: %v", err)
		}
		if p.DisplayName != "Reception PC" || p.Hostname != "reception" {
			t.Fatalf("peer %+v", p)
		}
		if pending, _ := srv.db.GetConfig(pendingDevicePrefix + "123456789"); pending != "" {
			t.Fatal("the device is still pending")
		}
		// One use: the second redeem fails like a wrong code.
		status, out = onboardCall(t, srv, http.MethodPost, "/api/onboard/codes/redeem", map[string]any{
			"code": code, "kind": "join", "device": map[string]any{"device_id": "223456789"},
		})
		if status != http.StatusNotFound || out.Error != "invalid_or_expired" {
			t.Fatalf("second redeem: %d %+v", status, out)
		}
		if p, _ := srv.db.GetPeer("223456789"); p != nil {
			t.Fatal("the second device was admitted")
		}
	})
}

func TestMultiUseJoinCodeCountsDownAndKeepsHostnames(t *testing.T) {
	onboardStores(t, func(t *testing.T, srv *Server) {
		code := makeOnboardCode(t, srv, map[string]any{"kind": "join", "name": "Lab", "max_uses": 2}).Code
		for i, id := range []string{"300000001", "300000002"} {
			status, out := onboardCall(t, srv, http.MethodPost, "/api/onboard/codes/redeem", map[string]any{
				"code": code, "kind": "join", "device": map[string]any{"device_id": id, "hostname": "lab-" + id},
			})
			if status != http.StatusOK || out.Record.UsesLeft != 1-i {
				t.Fatalf("redeem %d: %d %+v", i, status, out)
			}
			if p, _ := srv.db.GetPeer(id); p == nil || p.DisplayName != "" {
				t.Fatalf("peer %s: %+v", id, p)
			}
		}
		if status, _ := onboardCall(t, srv, http.MethodPost, "/api/onboard/codes/lookup", map[string]any{"code": code}); status != http.StatusNotFound {
			t.Fatalf("a used-up code still looks up: %d", status)
		}
	})
}

func TestRefusedDeviceSpendsNothing(t *testing.T) {
	onboardStores(t, func(t *testing.T, srv *Server) {
		code := makeOnboardCode(t, srv, map[string]any{"kind": "join"}).Code
		if err := srv.db.UpsertPeer(&db.Peer{ID: "400000001", UUID: "machine-a"}); err != nil {
			t.Fatal(err)
		}
		if err := srv.db.BanPeer("400000001", "test"); err != nil {
			t.Fatal(err)
		}
		status, out := onboardCall(t, srv, http.MethodPost, "/api/onboard/codes/redeem", map[string]any{
			"code": code, "kind": "join", "device": map[string]any{"device_id": "400000001"},
		})
		if status != http.StatusForbidden || out.Error != "device_refused" || out.Message != "Device is banned" {
			t.Fatalf("banned: %d %+v", status, out)
		}
		if err := srv.db.UpsertPeer(&db.Peer{ID: "400000002", UUID: "machine-b"}); err != nil {
			t.Fatal(err)
		}
		status, out = onboardCall(t, srv, http.MethodPost, "/api/onboard/codes/redeem", map[string]any{
			"code": code, "kind": "join", "device": map[string]any{"device_id": "400000002", "uuid": "machine-c"},
		})
		if status != http.StatusForbidden || out.Error != "device_refused" {
			t.Fatalf("other machine: %d %+v", status, out)
		}
		status, out = onboardCall(t, srv, http.MethodPost, "/api/onboard/codes/lookup", map[string]any{"code": code})
		if status != http.StatusOK || out.Record.UsesLeft != 1 {
			t.Fatalf("the code was spent: %d %+v", status, out)
		}
		status, out = onboardCall(t, srv, http.MethodPost, "/api/onboard/codes/redeem", map[string]any{
			"code": code, "kind": "join", "device": map[string]any{"device_id": "not an id/"},
		})
		if status != http.StatusBadRequest || out.Error != "invalid_device" {
			t.Fatalf("bad id: %d %+v", status, out)
		}
	})
}

func TestConcurrentRedeemsOfAOneUseCode(t *testing.T) {
	srv := onboardServer(testSetupDB(t))
	code := makeOnboardCode(t, srv, map[string]any{"kind": "support"}).Code
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, _ := onboardCall(t, srv, http.MethodPost, "/api/onboard/codes/redeem", map[string]any{"code": code, "kind": "support"})
			if status == http.StatusOK {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("%d redeems of a one-use code passed", wins)
	}
}

func TestPairingRoutesLeaveOnboardCodesAlone(t *testing.T) {
	srv := onboardServer(testSetupDB(t))
	join := makeOnboardCode(t, srv, map[string]any{"kind": "join"})
	for i := 0; i < pairingCodeMaxLive+2; i++ {
		mintCode(t, srv, "desk")
	}
	if _, record := srv.liveOnboardRecord(join.Code); record == nil {
		t.Fatal("the pairing cap deleted a join code")
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	srv.handleListPairingCodes(rec, req)
	if strings.Contains(rec.Body.String(), join.Record.ID) {
		t.Fatal("the pairing list shows a join code")
	}
	req = httptest.NewRequest(http.MethodDelete, "/", nil)
	req.SetPathValue("id", join.Record.ID)
	rec = httptest.NewRecorder()
	srv.handleDeletePairingCode(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("the pairing route revoked a join code: %d", rec.Code)
	}
}

func TestOnboardListIsPerKindAndRevokeAnswersTheRecord(t *testing.T) {
	onboardStores(t, func(t *testing.T, srv *Server) {
		join := makeOnboardCode(t, srv, map[string]any{"kind": "join", "name": "a"})
		makeOnboardCode(t, srv, map[string]any{"kind": "support"})
		status, out := onboardCall(t, srv, http.MethodGet, "/api/onboard/codes?kind=join", nil)
		if status != http.StatusOK || len(out.Codes) != 1 || out.Codes[0].ID != join.Record.ID {
			t.Fatalf("list: %d %+v", status, out)
		}
		status, out = onboardCall(t, srv, http.MethodDelete, "/api/onboard/codes/"+join.Record.ID, nil)
		if status != http.StatusOK || out.Record.Name != "a" || out.Record.Kind != "join" {
			t.Fatalf("revoke: %d %+v", status, out)
		}
		if status, out = onboardCall(t, srv, http.MethodDelete, "/api/onboard/codes/"+join.Record.ID, nil); status != http.StatusNotFound || out.Error != "not_found" {
			t.Fatalf("revoke again: %d %+v", status, out)
		}
	})
}

func TestTemporaryDeviceIsAdmittedAndRemoved(t *testing.T) {
	onboardStores(t, func(t *testing.T, srv *Server) {
		status, out := onboardCall(t, srv, http.MethodPost, "/api/onboard/devices", map[string]any{
			"device_id": "500000001", "hostname": "laptop", "temporary": true,
		})
		if status != http.StatusOK || !out.Created {
			t.Fatalf("admit: %d %+v", status, out)
		}
		p, _ := srv.db.GetPeer("500000001")
		if p == nil || p.DeviceType != onboardDeviceType {
			t.Fatalf("peer %+v", p)
		}
		if err := srv.db.UpsertPeer(&db.Peer{ID: "500000002", DeviceType: "neodesk"}); err != nil {
			t.Fatal(err)
		}
		status, out = onboardCall(t, srv, http.MethodPost, "/api/onboard/devices", map[string]any{
			"device_id": "500000002", "temporary": true, "display_name": "do not rename",
		})
		if status != http.StatusOK || out.Created {
			t.Fatalf("known device: %d %+v", status, out)
		}
		if status, out = onboardCall(t, srv, http.MethodDelete, "/api/onboard/devices/500000002", nil); status != http.StatusOK || out.Removed {
			t.Fatalf("removed a device of its own: %d %+v", status, out)
		}
		if p, _ := srv.db.GetPeer("500000002"); p == nil || p.DisplayName != "" {
			t.Fatalf("the known device changed: %+v", p)
		}
		if status, out = onboardCall(t, srv, http.MethodDelete, "/api/onboard/devices/500000001", nil); status != http.StatusOK || !out.Removed {
			t.Fatalf("remove: %d %+v", status, out)
		}
		if state, _ := srv.db.GetPeerIDState("500000001"); state != db.PeerIDMissing {
			t.Fatalf("the temporary device is still there: %v", state)
		}
	})
}

func TestTemporaryDeviceIsTakenOverOrKeptForGood(t *testing.T) {
	srv := onboardServer(testSetupDB(t))
	admit := func(id string, temporary bool) onboardAnswer {
		t.Helper()
		status, out := onboardCall(t, srv, http.MethodPost, "/api/onboard/devices", map[string]any{"device_id": id, "temporary": temporary})
		if status != http.StatusOK {
			t.Fatalf("admit %s: %d %+v", id, status, out)
		}
		return out
	}
	admit("600000001", true)
	if out := admit("600000001", true); !out.Created {
		t.Fatal("a second session does not own the temporary device")
	}
	code := makeOnboardCode(t, srv, map[string]any{"kind": "join"}).Code
	if status, out := onboardCall(t, srv, http.MethodPost, "/api/onboard/codes/redeem", map[string]any{
		"code": code, "kind": "join", "device": map[string]any{"device_id": "600000001", "public_key": newJoinKey(t).b64},
	}); status != http.StatusOK || out.Device.Created {
		t.Fatalf("join: %d %+v", status, out)
	}
	if _, err := srv.loadNdMgmtPublicKey("600000001"); err != nil {
		t.Errorf("the joined device has no key: %v", err)
	}
	if p, _ := srv.db.GetPeer("600000001"); p == nil || p.DeviceType == onboardDeviceType {
		t.Fatalf("the joined device is still temporary: %+v", p)
	}
	if status, out := onboardCall(t, srv, http.MethodDelete, "/api/onboard/devices/600000001", nil); status != http.StatusOK || out.Removed {
		t.Fatalf("the joined device was removed: %d %+v", status, out)
	}
}

// The quick support app keeps its ID between sessions and brings no key to
// a session. A temporary device an earlier session left behind must not
// keep the key that session's app registered: the signal server would
// refuse the app's key of today and the supporter could never connect. A
// joined computer keeps its key, which only an administrator replaces.
func TestANewSessionForgetsTheKeyOfALeftoverTemporaryDevice(t *testing.T) {
	onboardStores(t, func(t *testing.T, srv *Server) {
		oldKey := bytes.Repeat([]byte{7}, 32)
		from := &net.UDPAddr{IP: net.ParseIP("10.10.10.75"), Port: 41000}
		leave := func(id, deviceType string) {
			t.Helper()
			if err := srv.db.UpsertPeer(&db.Peer{ID: id, UUID: "6d616368696e65", PK: oldKey, DeviceType: deviceType, Status: "ONLINE"}); err != nil {
				t.Fatal(err)
			}
			srv.peers.Put(&peer.Entry{ID: id, UUID: []byte("machine"), PK: oldKey, UDPAddr: from, IP: from.String(), ConnType: peer.ConnUDP, LastReg: time.Now()})
			if !srv.peers.RefuseKey(id, from.IP) {
				t.Fatal("the refusal was not noted")
			}
			if err := srv.db.SetConfig(keyRefusedNote+id, from.IP.String()); err != nil {
				t.Fatal(err)
			}
		}
		admit := func(id string) onboardAnswer {
			t.Helper()
			status, out := onboardCall(t, srv, http.MethodPost, "/api/onboard/devices", map[string]any{
				"device_id": id, "uuid": "6d616368696e65", "hostname": "laptop", "temporary": true,
			})
			if status != http.StatusOK {
				t.Fatalf("admit %s: %d %+v", id, status, out)
			}
			return out
		}

		leave("600000011", onboardDeviceType)
		if out := admit("600000011"); !out.Created {
			t.Fatal("the session does not own the leftover temporary device")
		}
		p, _ := srv.db.GetPeer("600000011")
		if p == nil || p.DeviceType != onboardDeviceType || len(p.PK) != 0 {
			t.Fatalf("the temporary device kept the earlier session's key: %+v", p)
		}
		if _, pk, _ := srv.peers.Keys("600000011"); len(pk) != 0 {
			t.Fatal("the live entry kept the earlier session's key")
		}
		if reason, _ := srv.peerReach("600000011"); reason == reachKeyChanged {
			t.Fatal("the temporary device is still refused for its key")
		}

		leave("600000012", "neodesk")
		if out := admit("600000012"); out.Created {
			t.Fatal("the session took a joined computer for its own")
		}
		if p, _ := srv.db.GetPeer("600000012"); p == nil || !bytes.Equal(p.PK, oldKey) {
			t.Fatalf("a quick support session changed the key of a joined computer: %+v", p)
		}
		if reason, _ := srv.peerReach("600000012"); reason != reachKeyChanged {
			t.Fatalf("a joined computer's refused key was forgotten: %s", reason)
		}
	})
}

// A quick support session runs only on the computer its app names with the
// uuid the server has for the ID: the device's, or that of the computer that
// waits for approval. What waits for another computer stays.
func TestQuickSupportRunsOnTheComputerOfItsUUID(t *testing.T) {
	onboardStores(t, func(t *testing.T, srv *Server) {
		admit := func(id, uuid string) (int, onboardAnswer) {
			t.Helper()
			return onboardCall(t, srv, http.MethodPost, "/api/onboard/devices", map[string]any{
				"device_id": id, "uuid": uuid, "hostname": "laptop", "temporary": true,
			})
		}
		refused := func(what, id, uuid string) {
			t.Helper()
			if status, _ := admit(id, uuid); status != http.StatusForbidden {
				t.Errorf("%s: %d, want 403", what, status)
			}
		}
		set := func(key, value string) {
			t.Helper()
			if err := srv.db.SetConfig(key, value); err != nil {
				t.Fatal(err)
			}
		}
		holds := func(what, key string, want bool) {
			t.Helper()
			if v, err := srv.db.GetConfig(key); err != nil || (v != "") != want {
				t.Errorf("%s: %q %v, want it there: %v", what, v, err, want)
			}
		}

		// The temporary device of another session
		if status, out := admit("700000001", "uuid-1"); status != http.StatusOK || !out.Created {
			t.Fatalf("first session: %d %+v", status, out)
		}
		if err := srv.db.UpdatePeerFields("700000001", map[string]string{"note": "first"}); err != nil {
			t.Fatal(err)
		}
		refused("another session's device without a uuid", "700000001", "")
		refused("another session's device with another uuid", "700000001", "uuid-2")
		if p, _ := srv.db.GetPeer("700000001"); p == nil || p.Note != "first" {
			t.Errorf("the first session's device changed: %+v", p)
		}
		if status, out := admit("700000001", "uuid-1"); status != http.StatusOK || !out.Created {
			t.Errorf("the app starts again: %d %+v", status, out)
		}
		// One without a uuid is its session's while that runs
		if status, _ := admit("700000002", ""); status != http.StatusOK {
			t.Fatalf("session without a uuid: %d", status)
		}
		set(quickSupportDevicePrefix+"700000002", `{"session":"0123456789abcdef","grants":[]}`)
		refused("a running session's device without a uuid", "700000002", "")

		// A computer that waits for approval
		set(pendingDevicePrefix+"700000003", `{"device_id":"700000003","uuid":"uuid-3","public_key":"`+newJoinKey(t).b64+`"}`)
		refused("a waiting computer's ID", "700000003", "uuid-4")
		refused("a waiting computer's ID without a uuid", "700000003", "")
		holds("the waiting request", pendingDevicePrefix+"700000003", true)
		if p, _ := srv.db.GetPeer("700000003"); p != nil {
			t.Errorf("a device was made under the waiting computer's ID: %+v", p)
		}
		if status, out := admit("700000003", "uuid-3"); status != http.StatusOK || !out.Created {
			t.Errorf("the waiting computer itself: %d %+v", status, out)
		}
		holds("its own request", pendingDevicePrefix+"700000003", false)

		// An enrolled computer keeps the key that waits for approval
		if err := srv.db.UpsertPeer(&db.Peer{ID: "700000005", UUID: "uuid-5", DeviceType: "neodesk"}); err != nil {
			t.Fatal(err)
		}
		set(deviceKeyRequestPrefix+"700000005", `{"public_key":"x"}`)
		refused("an enrolled computer's ID without a uuid", "700000005", "")
		if status, out := admit("700000005", "uuid-5"); status != http.StatusOK || out.Created {
			t.Errorf("quick support on an enrolled computer: %d %+v", status, out)
		}
		holds("the new key of the enrolled computer", deviceKeyRequestPrefix+"700000005", true)
	})
}

// A revoked or blocked ID is refused at the join with a reason the console
// and the client show, and no device is made for it (L550): the signal
// server would refuse its registration for ever.
func TestBlockedIDIsRefusedAtTheJoinWithItsReason(t *testing.T) {
	onboardStores(t, func(t *testing.T, srv *Server) {
		bl := security.NewBlocklist()
		srv.SetBlocklist(bl)
		if err := bl.BlockID("500000011", "revoked via panel"); err != nil {
			t.Fatal(err)
		}
		if err := bl.BlockID("500000012", "abuse"); err != nil {
			t.Fatal(err)
		}
		for id, want := range map[string]string{"500000011": "device_revoked", "500000012": "device_blocked"} {
			status, raw := asConsole(t, srv, http.MethodPost, "/api/onboard/devices",
				`{"device_id":"`+id+`","hostname":"laptop","temporary":true}`)
			var out struct {
				Error  string `json:"error"`
				Reason string `json:"reason"`
			}
			_ = json.Unmarshal([]byte(raw), &out)
			if status != http.StatusForbidden || out.Error != "device_refused" || out.Reason != want {
				t.Fatalf("%s: %d %s", id, status, raw)
			}
			if p, _ := srv.db.GetPeer(id); p != nil {
				t.Fatalf("%s: a device was made for a blocked ID: %+v", id, p)
			}
		}
		code := makeOnboardCode(t, srv, map[string]any{"kind": "join"}).Code
		status, raw := asConsole(t, srv, http.MethodPost, "/api/onboard/codes/redeem",
			`{"code":"`+code+`","kind":"join","device":{"device_id":"500000011"}}`)
		if status != http.StatusForbidden || !strings.Contains(raw, `"reason":"device_revoked"`) {
			t.Fatalf("join: %d %s", status, raw)
		}
	})
}

// heldKV tells of a key that was not free.
type heldKV struct {
	cluster.KV
	waits func()
}

func (kv heldKV) SetNX(ctx context.Context, key, value string, ttl time.Duration) (string, bool, error) {
	current, set, err := kv.KV.SetNX(ctx, key, value, ttl)
	if !set {
		kv.waits()
	}
	return current, set, err
}

// Two instances of one installation that redeem a code for one use at the
// same moment admit one device.
func TestJoinCodeAdmitsOneDeviceBetweenInstances(t *testing.T) {
	database := storetest.GoServer(t, storetest.Migrated(t))
	one, two := onboardServer(database), onboardServer(database)
	created := makeOnboardCode(t, one, map[string]any{"kind": "join"})
	reads := newWaitsForAll(database, 2)
	// The second read never comes while the other instance waits for the code
	kv := heldKV{KV: cluster.NewMemKV(), waits: reads.goOn}
	one.SetSharedKV(kv)
	two.SetSharedKV(kv)
	one.db, two.db = reads, reads
	answers := make(chan int, 2)
	for id, srv := range map[string]*Server{"300200101": one, "300200102": two} {
		go func() {
			status, _ := onboardCall(t, srv, http.MethodPost, "/api/onboard/codes/redeem", map[string]any{
				"code": created.Code, "kind": "join", "device": map[string]any{"device_id": id, "uuid": "uuid-" + id},
			})
			answers <- status
		}()
	}
	got := []int{<-answers, <-answers}
	slices.Sort(got)
	if !slices.Equal(got, []int{http.StatusOK, http.StatusNotFound}) {
		t.Errorf("two redeems of one use: %v, want one 200 and one 404", got)
	}
	peers, err := database.ListPeers(false)
	if err != nil || len(peers) != 1 {
		t.Errorf("%d devices admitted (%v), want one", len(peers), err)
	}
}
