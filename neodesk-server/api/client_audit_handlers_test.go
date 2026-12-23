package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	cryptopkg "github.com/neodeskapp/neodesk/neodesk-server/crypto"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// startTestServer spins up a Server on the given port with a generated
// keypair, on a database the seed functions fill first.
func startTestServer(t *testing.T, port int, seed ...func(db.Database)) (*config.Config, func()) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.APIPort = port
	database := testSetupDB(t)
	for _, fill := range seed {
		fill(database)
	}
	kp, err := cryptopkg.GenerateKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	srv := New(cfg, database, peer.NewMap(), nil, "1.0.0-test")
	srv.SetKeyPair(kp)
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	return cfg, func() {
		srv.Stop()
		database.Close()
	}
}

func TestAuditConnEndpoint(t *testing.T) {
	cfg, cleanup := startTestServer(t, 19901, func(database db.Database) {
		if err := database.UpsertPeer(&db.Peer{ID: "1340238749", UUID: "686f73742d75756964"}); err != nil {
			t.Fatal(err)
		}
	})
	defer cleanup()
	base := fmt.Sprintf("http://127.0.0.1:%d", cfg.APIPort)

	// POST takes no credential: a client reports a connection event of its
	// device with the uuid the device registered with.
	payload := map[string]any{
		"host_id":   1340238749, // numeric host_id (RustDesk client behaviour)
		"host_uuid": "aG9zdC11dWlk",
		"peer_id":   "PEER01",
		"peer_name": "workstation",
		"action":    "connect",
		"conn_type": 0,
	}
	body, _ := json.Marshal(payload)
	resp, err := http.Post(base+"/api/audit/conn", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST /api/audit/conn: %v", err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("POST status: %d", resp.StatusCode)
	}
	resp.Body.Close()

	// GET requires auth and returns {data, total}.
	resp, err = testAuthGet(base + "/api/audit/conn")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("GET status: %d", resp.StatusCode)
	}
	var out struct {
		Data  []map[string]any `json:"data"`
		Total int              `json:"total"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Total != 1 || len(out.Data) != 1 {
		t.Fatalf("expected 1 record, got total=%d len=%d", out.Total, len(out.Data))
	}
	if out.Data[0]["host_id"] != "1340238749" {
		t.Errorf("host_id coercion: %v", out.Data[0]["host_id"])
	}
}

// The NeoDesk and stock RustDesk clients post a connection record with id,
// uuid, type and peer [id, name] (src/server/connection.rs post_conn_audit),
// not host_id: the record is stored under the device's ID with the peer
// and the connection type.
func TestAuditConnTakesTheClientsFields(t *testing.T) {
	cfg, cleanup := startTestServer(t, 19906, func(database db.Database) {
		if err := database.UpsertPeer(&db.Peer{ID: "900100001", UUID: "686f73742d75756964"}); err != nil {
			t.Fatal(err)
		}
	})
	defer cleanup()
	base := fmt.Sprintf("http://127.0.0.1:%d", cfg.APIPort)

	for _, record := range []map[string]any{
		{"ip": "198.51.100.7", "action": "new"},
		{"peer": []any{"900200002", "Front desk"}, "type": 1},
		{"action": "close"},
	} {
		record["id"] = "900100001"
		record["uuid"] = "aG9zdC11dWlk"
		record["conn_id"] = 7
		record["session_id"] = 12345
		record["nonce"] = fmt.Sprintf("a1b2-%v", record["action"])
		body, _ := json.Marshal(record)
		resp, err := http.Post(base+"/api/audit/conn", "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("POST %s: status %d", body, resp.StatusCode)
		}
	}

	resp, err := testAuthGet(base + "/api/audit/conn?host_id=900100001")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Data  []map[string]any `json:"data"`
		Total int              `json:"total"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Total != 3 {
		t.Fatalf("records of 900100001: %d, want 3 (%v)", out.Total, out.Data)
	}
	var authorized map[string]any
	for _, row := range out.Data {
		if row["peer_id"] == "900200002" {
			authorized = row
		}
	}
	if authorized == nil {
		t.Fatalf("no record names the peer 900200002: %v", out.Data)
	}
	if authorized["peer_name"] != "Front desk" || authorized["conn_type"] != float64(1) {
		t.Errorf("authorized record: %v", authorized)
	}
}

// A body that is JSON null is a record without a host, not a crash.
// A client posts a report again with the same nonce when the answer to
// the first post got lost; the listener stores it once and answers the
// retry as stored (neo-stk/neodesk#914).
func TestAuditRetriesAreStoredOnce(t *testing.T) {
	cfg, cleanup := startTestServer(t, 19908, func(database db.Database) {
		if err := database.UpsertPeer(&db.Peer{ID: "900100003", UUID: "686f73742d75756964"}); err != nil {
			t.Fatal(err)
		}
	})
	defer cleanup()
	base := fmt.Sprintf("http://127.0.0.1:%d", cfg.APIPort)
	post := func(path, body string) {
		t.Helper()
		resp, err := http.Post(base+path, "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		var answer bytes.Buffer
		answer.ReadFrom(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || strings.TrimSpace(answer.String()) != "{}" {
			t.Fatalf("POST %s %s: %d %s", path, body, resp.StatusCode, answer.String())
		}
	}
	device := `"id":"900100003","uuid":"aG9zdC11dWlk"`
	conn := `{"action":"new","conn_id":7,"session_id":1,` + device + `,"nonce":"c1"}`
	file := `{"peer_id":"900200002","type":0,"path":"C:\\x","is_file":true,"info":"{\"files\":[[\"x\",1]],\"num\":1}",` + device + `,"nonce":"f1"}`
	alarm := `{"typ":2,"info":"{\"ip\":\"198.51.100.7\"}",` + device + `,"nonce":"l1"}`
	for _, report := range []struct{ path, body string }{
		{"/api/audit/conn", conn}, {"/api/audit/conn", conn},
		{"/api/audit/file", file}, {"/api/audit/file", file},
		{"/api/audit/alarm", alarm}, {"/api/audit/alarm", alarm},
		// a new report of the same kind is stored
		{"/api/audit/conn", strings.Replace(conn, `"c1"`, `"c2"`, 1)},
	} {
		post(report.path, report.body)
	}
	for path, want := range map[string]int{"/api/audit/conn": 2, "/api/audit/file": 1, "/api/audit/alarm": 1} {
		resp, err := testAuthGet(base + path + "?host_id=900100003")
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Total int `json:"total"`
		}
		err = json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if out.Total != want {
			t.Errorf("%s: %d records, want %d", path, out.Total, want)
		}
	}
}

func TestAuditConnNullBody(t *testing.T) {
	cfg, cleanup := startTestServer(t, 19907)
	defer cleanup()
	resp, err := http.Post(fmt.Sprintf("http://127.0.0.1:%d/api/audit/conn", cfg.APIPort), "application/json", strings.NewReader("null"))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Errorf("null body: status %d, want 400", resp.StatusCode)
	}
}

func TestAuditConnRequiresHostID(t *testing.T) {
	cfg, cleanup := startTestServer(t, 19902)
	defer cleanup()
	base := fmt.Sprintf("http://127.0.0.1:%d", cfg.APIPort)

	body, _ := json.Marshal(map[string]any{"peer_id": "P1"})
	resp, err := http.Post(base+"/api/audit/conn", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Errorf("expected 400 for missing host_id, got %d", resp.StatusCode)
	}
}

func TestServerKeyEndpoints(t *testing.T) {
	cfg, cleanup := startTestServer(t, 19903)
	defer cleanup()
	base := fmt.Sprintf("http://127.0.0.1:%d", cfg.APIPort)

	// server-key is public.
	resp, err := http.Get(base + "/api/server-key")
	if err != nil {
		t.Fatal(err)
	}
	var kr struct {
		Key string `json:"key"`
	}
	json.NewDecoder(resp.Body).Decode(&kr)
	resp.Body.Close()
	decoded, err := base64.StdEncoding.DecodeString(kr.Key)
	if err != nil || len(decoded) != 32 {
		t.Fatalf("server-key not a 32-byte base64 key: %q (err=%v)", kr.Key, err)
	}

	// fingerprint format: uppercase colon-separated hex.
	resp, err = http.Get(base + "/api/server-key/fingerprint")
	if err != nil {
		t.Fatal(err)
	}
	var fr struct {
		Fingerprint string `json:"fingerprint"`
		Algorithm   string `json:"algorithm"`
	}
	json.NewDecoder(resp.Body).Decode(&fr)
	resp.Body.Close()
	if fr.Algorithm != "SHA-256" {
		t.Errorf("algorithm: %s", fr.Algorithm)
	}
	if !strings.Contains(fr.Fingerprint, ":") || fr.Fingerprint != strings.ToUpper(fr.Fingerprint) {
		t.Errorf("fingerprint format: %s", fr.Fingerprint)
	}
}

func TestUserGroupsEndpoint(t *testing.T) {
	cfg, cleanup := startTestServer(t, 19904)
	defer cleanup()
	base := fmt.Sprintf("http://127.0.0.1:%d", cfg.APIPort)

	// Create a user group (auth required).
	body, _ := json.Marshal(map[string]any{"name": "Support Team"})
	req, _ := http.NewRequest("POST", base+"/api/user-groups", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(testAuthReq(req))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("POST status: %d", resp.StatusCode)
	}
	resp.Body.Close()

	// List user groups.
	resp, err = testAuthGet(base + "/api/user-groups")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Data  []map[string]any `json:"data"`
		Total int              `json:"total"`
	}
	json.NewDecoder(resp.Body).Decode(&out)
	if out.Total != 1 || len(out.Data) != 1 {
		t.Fatalf("expected 1 group, got total=%d len=%d", out.Total, len(out.Data))
	}
	if out.Data[0]["name"] != "Support Team" {
		t.Errorf("name: %v", out.Data[0]["name"])
	}
	if out.Data[0]["guid"] == "" || out.Data[0]["guid"] == nil {
		t.Error("guid should be auto-generated")
	}
}

func TestClientCompatEndpoints(t *testing.T) {
	cfg, cleanup := startTestServer(t, 19905)
	defer cleanup()
	base := fmt.Sprintf("http://127.0.0.1:%d", cfg.APIPort)

	// /api/software and /api/software/client-download-link are public and
	// return an empty JSON object.
	for _, p := range []string{"/api/software", "/api/software/client-download-link"} {
		resp, err := http.Get(base + p)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != 200 {
			t.Fatalf("GET %s status: %d", p, resp.StatusCode)
		}
		var obj map[string]any
		json.NewDecoder(resp.Body).Decode(&obj)
		resp.Body.Close()
		if len(obj) != 0 {
			t.Errorf("GET %s expected empty object, got %v", p, obj)
		}
	}

	// /api/user/group requires auth and returns the singular envelope.
	resp, err := testAuthGet(base + "/api/user/group")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("GET /api/user/group status: %d", resp.StatusCode)
	}
	var ug struct {
		Data map[string]any `json:"data"`
	}
	json.NewDecoder(resp.Body).Decode(&ug)
	resp.Body.Close()
	if ug.Data == nil || ug.Data["name"] == nil {
		t.Errorf("GET /api/user/group missing data.name: %v", ug.Data)
	}

	// /api/audit requires the audit.view permission (admin API key passes).
	resp, err = testAuthGet(base + "/api/audit")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("GET /api/audit status: %d", resp.StatusCode)
	}
	var as struct {
		Data struct {
			Connections []any `json:"connections"`
			Files       []any `json:"files"`
			Alarms      []any `json:"alarms"`
		} `json:"data"`
	}
	json.NewDecoder(resp.Body).Decode(&as)
	resp.Body.Close()
	if as.Data.Connections == nil || as.Data.Files == nil || as.Data.Alarms == nil {
		t.Errorf("GET /api/audit envelope missing arrays: %+v", as.Data)
	}

	// Unauthenticated /api/audit must be rejected.
	resp, err = http.Get(base + "/api/audit")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode == 200 {
		t.Errorf("GET /api/audit without auth should not return 200")
	}
}
