package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	consoleconfig "github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// TestOneDeviceOnTheClientPort: GET /api/peers/{id} on the client API port
// answers an app with what the account's device list there says of the device,
// and 404 for every other device. The computer of a quick support session
// is there for its supporter while the session is open.
func TestOneDeviceOnTheClientPort(t *testing.T) {
	// The port passes the request on to the server's API, or answers it
	// itself (RUSTDESK_API_PROXY=false) as the console's own port does
	t.Run("passed on", func(t *testing.T) { oneDevice(t, true) })
	t.Run("answered there", func(t *testing.T) { oneDevice(t, false) })
}

func oneDevice(t *testing.T, passedOn bool) {
	ctx := context.Background()
	sdb := storetest.Migrated(t)
	gdb := storetest.GoServer(t, sdb)
	apiSrv := api.New(config.DefaultConfig(), gdb, peer.NewMap(), nil, "test")
	if pg, ok := gdb.(db.PanelSyncStore); ok && sdb.IsPostgres() {
		apiSrv.SetPanelStore(pg)
	} else {
		panel, err := db.OpenConsoleAuth(storetest.DSN(t, sdb))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = panel.Close() })
		apiSrv.SetPanelStore(panel)
	}
	w := newWorld(t, setup{db: sdb, api: apiSrv.InternalHandler(), listener: apiSrv.ClientPortHandler(),
		configure: func(c *consoleconfig.Config) { c.APIEnabled, c.ClientAPIProxy = true, passedOn }})

	const enrolled, temporary = "900200001", "900200002"
	for _, q := range []string{
		`INSERT INTO settings (key, value) VALUES ('device_scope_default', 'restricted')`,
		`INSERT INTO peers (id, hostname, device_type) VALUES ('` + enrolled + `', 'office', 'neodesk')`,
		`INSERT INTO user_peer_grants (user_id, peer_id) VALUES (5, '` + enrolled + `')`,
	} {
		if _, err := sdb.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	// An app's sign-in is known to the server's API or to the console,
	// whichever answered it
	tokens := map[string]string{}
	for _, role := range []string{"operator", "viewer", "server_admin", "pro"} {
		if !passedOn {
			token, err := w.s.Deps().Authn.IssueAccessToken(ctx, roleIDs[role], role, "", "")
			if err != nil {
				t.Fatal(err)
			}
			tokens[role] = token
			continue
		}
		tokens[role] = strings.Repeat(hex.EncodeToString([]byte{byte(roleIDs[role])}), 32)
		hash := sha256.Sum256([]byte(tokens[role]))
		if err := gdb.CreateClientSession(&db.ClientSession{TokenHash: hex.EncodeToString(hash[:]), UserID: roleIDs[role], ClientID: role,
			ExpiresAt: httpx.TimeOf(time.Now().Add(time.Hour)), LastUsed: httpx.TimeOf(time.Now())}); err != nil {
			t.Fatal(err)
		}
	}
	call := func(role, method, path string) (int, map[string]any) {
		t.Helper()
		r := httptest.NewRequest(method, path, nil)
		r.RemoteAddr = "203.0.113.9:40000"
		r.Header.Set("Content-Type", "application/json")
		if role != "" {
			r.Header.Set("Authorization", "Bearer "+tokens[role])
		}
		rec := httptest.NewRecorder()
		w.s.ClientAPIHandler().ServeHTTP(rec, r)
		var body map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		return rec.Code, body
	}
	want := func(when, role, method, path string, status int) map[string]any {
		t.Helper()
		got, body := call(role, method, path)
		if got != status {
			t.Errorf("%s: %s %s as %q: %d %v, want %d", when, method, path, role, got, body, status)
		}
		return body
	}

	device := want("in the list", "operator", "GET", "/api/peers/"+enrolled, http.StatusOK)
	_, list := call("operator", "GET", "/api/peers?accessible=&pageSize=100")
	rows, _ := list["data"].([]any)
	if len(rows) != 1 || !reflect.DeepEqual(rows[0], any(device)) {
		t.Errorf("the device %v is not as the list has it: %v", device, list)
	}
	want("sees every device", "server_admin", "GET", "/api/peers/"+enrolled, http.StatusOK)
	hidden := want("not in the list", "viewer", "GET", "/api/peers/"+enrolled, http.StatusNotFound)
	if unknown := want("no such device", "viewer", "GET", "/api/peers/900200009", http.StatusNotFound); !reflect.DeepEqual(hidden, unknown) {
		t.Errorf("a device outside the list answers %v, an unknown one %v", hidden, unknown)
	}
	want("a role that sees no devices", "pro", "GET", "/api/peers/"+enrolled, http.StatusForbidden)
	if !passedOn {
		// The console's own port has no list of paths in front, and takes the
		// same IDs: PC123 is in the account's list, but no plain device ID
		for _, q := range []string{`INSERT INTO peers (id, device_type) VALUES ('PC123', 'neodesk')`, `INSERT INTO user_peer_grants (user_id, peer_id) VALUES (5, 'PC123')`} {
			if _, err := sdb.Exec(ctx, q); err != nil {
				t.Fatal(err)
			}
		}
		for id, status := range map[string]int{enrolled: http.StatusOK, "PC123": http.StatusNotFound, "..%2Fpeers%2F" + enrolled: http.StatusNotFound} {
			r := httptest.NewRequest("GET", "/api/peers/"+id, nil)
			r.Header.Set("Authorization", "Bearer "+tokens["operator"])
			rec := httptest.NewRecorder()
			if w.s.ServeHTTP(rec, r); rec.Code != status {
				t.Errorf("%s on the console's port: %d %s, want %d", id, rec.Code, rec.Body, status)
			}
		}
	}
	want("no sign-in", "", "GET", "/api/peers/"+enrolled, http.StatusUnauthorized)
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE", "HEAD"} {
		want("another method", "server_admin", method, "/api/peers/"+enrolled, http.StatusMethodNotAllowed)
	}
	for _, path := range []string{"/api/peers/" + enrolled + "/status", "/api/peers/" + enrolled + "/connect-password", "/api/peers/online"} {
		want("a longer path or a list", "server_admin", "GET", path, http.StatusNotFound)
	}

	supporter := w.agent().signIn("operator")
	made := supporter.post("/api/support/sessions", `{"name":"Try"}`)
	if made.status != http.StatusCreated {
		t.Fatalf("make the session: %d %s", made.status, made.body)
	}
	session, _ := made.json(t)["session"].(map[string]any)
	code, _ := made.json(t)["code"].(string)
	app := w.agent()
	bearer := ""
	step := func(path, body string) map[string]any {
		t.Helper()
		res := app.do("POST", path, body, "Content-Type", "application/json", "Authorization", "Bearer "+bearer)
		if res.status != http.StatusOK {
			t.Fatalf("%s: %d %s", path, res.status, res.body)
		}
		return res.json(t)
	}
	bearer, _ = step("/api/support/redeem", `{"code":"`+code+`"}`)["session_token"].(string)
	want("no computer yet", "operator", "GET", "/api/peers/"+temporary, http.StatusNotFound)
	step("/api/support/session/device", `{"device_id":"`+temporary+`","uuid":"dXVpZA==","hostname":"pc","platform":"Windows"}`)
	step("/api/support/session/consent", `{"allowed":true}`)
	want("their open session", "operator", "GET", "/api/peers/"+temporary, http.StatusOK)
	want("another account's session", "viewer", "GET", "/api/peers/"+temporary, http.StatusNotFound)
	ended := supporter.do("DELETE", "/api/support/sessions/"+session["id"].(string), "", "X-CSRF-Token", supporter.csrf())
	if ended.status != http.StatusOK {
		t.Fatalf("end the session: %d %s", ended.status, ended.body)
	}
	want("after the session", "operator", "GET", "/api/peers/"+temporary, http.StatusNotFound)
}
