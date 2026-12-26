package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// guidRoutes is a server signed in as an administrator with one computer,
// for the routes that name a strategy or a computer by its GUID.
type guidRoutes struct {
	t        *testing.T
	database db.Database
	handler  http.Handler
	token    string
}

const guidRoutesDevice = "123456789"

func newGUIDRoutes(t *testing.T) *guidRoutes {
	t.Helper()
	database := testSetupDB(t)
	t.Cleanup(func() { database.Close() })
	createClientLoginTestUser(t, database, "admin", "correct-password", false)
	if err := database.UpsertPeer(&db.Peer{ID: guidRoutesDevice, Status: "ONLINE"}); err != nil {
		t.Fatal(err)
	}
	srv := newClientLoginTestServer(database)
	_, resp := postClientLogin(t, srv, map[string]any{
		"username": "admin", "password": "correct-password", "type": "account",
		"id": "admin-desk", "uuid": "admin-desk-uuid",
	})
	token, _ := resp["access_token"].(string)
	if token == "" {
		t.Fatalf("no access token: %v", resp)
	}
	return &guidRoutes{t: t, database: database, handler: srv.ListenerHandler(), token: token}
}

// call sends one request with the administrator's access token.
func (g *guidRoutes) call(method, path string, body any) *httptest.ResponseRecorder {
	g.t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		raw, _ := json.Marshal(body)
		reader = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Authorization", "Bearer "+g.token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	g.handler.ServeHTTP(rec, req)
	return rec
}

func (g *guidRoutes) note() string {
	g.t.Helper()
	p, err := g.database.GetPeer(guidRoutesDevice)
	if err != nil || p == nil {
		g.t.Fatalf("GetPeer: %v", err)
	}
	return p.Note
}

// TestDeviceAssignTakesTheDeviceIDAndGUID: the client's `--assign` posts
// to POST /api/devices/{id}/assign with the computer's ID; RustDesk Pro
// scripts post the GUID of GET /api/devices. Both reach the computer.
func TestDeviceAssignTakesTheDeviceIDAndGUID(t *testing.T) {
	g := newGUIDRoutes(t)
	assign := func(ref, note string) *httptest.ResponseRecorder {
		t.Helper()
		return g.call(http.MethodPost, "/api/devices/"+ref+"/assign", map[string]string{"type": "note", "value": note})
	}

	if rec := assign(guidRoutesDevice, "front desk"); rec.Code != http.StatusOK {
		t.Fatalf("assign by ID: %d %s", rec.Code, rec.Body.String())
	}
	if got := g.note(); got != "front desk" {
		t.Fatalf("note after assign by ID = %q, want %q", got, "front desk")
	}

	guid, err := g.database.EnsurePeerGUID(guidRoutesDevice)
	if err != nil || len(guid) != 36 {
		t.Fatalf("EnsurePeerGUID = %q, %v", guid, err)
	}
	if rec := assign(guid, "back office"); rec.Code != http.StatusOK {
		t.Fatalf("assign by GUID: %d %s", rec.Code, rec.Body.String())
	}
	if got := g.note(); got != "back office" {
		t.Fatalf("note after assign by GUID = %q, want %q", got, "back office")
	}

	if rec := assign("987654321", "nobody"); rec.Code != http.StatusNotFound {
		t.Fatalf("assign to an unknown ID: %d %s, want 404", rec.Code, rec.Body.String())
	}
}

// TestStrategyRoutesTakeTheWholeGUID: a strategy's GUID is a 36-character
// UUID; the routes that name one in the path or the body find it.
func TestStrategyRoutesTakeTheWholeGUID(t *testing.T) {
	g := newGUIDRoutes(t)
	st := &db.Strategy{Name: "Front desk", Enabled: true, Permissions: "{}"}
	if err := g.database.CreateStrategy(st); err != nil {
		t.Fatal(err)
	}
	if len(st.GUID) != 36 {
		t.Fatalf("strategy GUID %q is not a UUID", st.GUID)
	}

	if rec := g.call(http.MethodGet, "/api/strategies/"+st.GUID, nil); rec.Code != http.StatusOK {
		t.Errorf("GET /api/strategies/{guid}: %d %s", rec.Code, rec.Body.String())
	}
	if rec := g.call(http.MethodPost, "/api/strategies", map[string]any{"guid": st.GUID, "name": "Front desk 2"}); rec.Code != http.StatusOK {
		t.Errorf("POST /api/strategies with the GUID: %d %s", rec.Code, rec.Body.String())
	}
	if rec := g.call(http.MethodPost, "/api/strategies/assign", map[string]any{"strategy": st.GUID, "peers": []string{guidRoutesDevice}}); rec.Code != http.StatusOK {
		t.Errorf("POST /api/strategies/assign with the GUID: %d %s", rec.Code, rec.Body.String())
	}
	if rec := g.call(http.MethodPost, "/api/devices/"+guidRoutesDevice+"/assign", map[string]string{"type": "strategy_name", "value": st.GUID}); rec.Code != http.StatusOK {
		t.Errorf("POST /api/devices/{id}/assign with the strategy's GUID: %d %s", rec.Code, rec.Body.String())
	}
	if rec := g.call(http.MethodPut, "/api/strategies/"+st.GUID+"/status", false); rec.Code != http.StatusOK {
		t.Errorf("PUT /api/strategies/{guid}/status: %d %s", rec.Code, rec.Body.String())
	}
	for _, c := range []struct {
		body    any
		status  int
		enabled bool
	}{
		{map[string]any{"enabled": true}, http.StatusOK, true},
		{map[string]any{"enabled": false}, http.StatusOK, false},
		{true, http.StatusOK, true},
		{map[string]any{"on": false}, http.StatusBadRequest, true},
		{map[string]any{"enabled": "no"}, http.StatusBadRequest, true},
		{"off", http.StatusBadRequest, true},
		{nil, http.StatusBadRequest, true},
	} {
		rec := g.call(http.MethodPut, "/api/strategies/"+st.GUID+"/status", c.body)
		got, err := g.database.GetStrategy(st.GUID)
		if err != nil || rec.Code != c.status || got.Enabled != c.enabled {
			t.Errorf("status with the body %v: %d %s, on %t (%v); want %d and on %t", c.body, rec.Code, rec.Body.String(), got.Enabled, err, c.status, c.enabled)
		}
	}
	if rec := g.call(http.MethodDelete, "/api/strategies/"+st.GUID, nil); rec.Code != http.StatusOK {
		t.Errorf("DELETE /api/strategies/{guid}: %d %s", rec.Code, rec.Body.String())
	}
	if got, err := g.database.GetStrategy(st.GUID); err != nil || got != nil {
		t.Errorf("strategy after DELETE: %+v, %v", got, err)
	}
}

// TestDevicePagesFollowEachOther: a page holds at most 1000 devices, and
// the next one starts where it ended, also when the caller asks for more.
func TestDevicePagesFollowEachOther(t *testing.T) {
	srv, database := fleetServer(t)
	for i := range 1000 {
		if err := database.UpsertPeer(&db.Peer{ID: fmt.Sprintf("PAGED%04d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	seen := map[string]bool{}
	for page := 1; page <= 2; page++ {
		_, body := asConsole(t, srv, http.MethodGet, fmt.Sprintf("/api/devices?pageSize=2000&current=%d", page), "")
		for _, d := range decode(t, body)["data"].([]any) {
			seen[d.(map[string]any)["id"].(string)] = true
		}
	}
	if len(seen) != 1003 {
		t.Errorf("two pages name %d devices, want all 1003", len(seen))
	}
}
