package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/peer"
	"github.com/neo-stk/neodesk/neodesk-server/serverkey"
)

func serverKeyCheckCall(t *testing.T, srv *Server, method, body string) (int, serverKeyCheckAnswer) {
	t.Helper()
	req := httptest.NewRequest(method, "/api/server-key-check", bytes.NewBufferString(body))
	rec := httptest.NewRecorder()
	if method == http.MethodGet {
		srv.handleGetServerKeyCheck(rec, req)
	} else {
		srv.handleSetServerKeyCheck(rec, req)
	}
	var answer serverKeyCheckAnswer
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			t.Fatalf("%s: %v (%s)", method, err, rec.Body.String())
		}
	}
	return rec.Code, answer
}

// An upgraded install reports the devices that connected without the
// key; turning the check on in the console stores it and refuses the
// next request without the key at once.
func TestTurningTheServerKeyCheckOnRefusesKeylessRequests(t *testing.T) {
	database := testSetupDB(t)
	t.Cleanup(func() { database.Close() })
	cfg := config.DefaultConfig()
	srv := New(cfg, database, peer.NewMap(), nil, "test")
	check := serverkey.New("pVnHZp3YQ0DvjqKpwkoh1iLiYcNh2e6xcV3UYp1yGpQ=", cfg.ServerKeyCheck)
	srv.SetServerKeyCheck(check)
	check.Note("OLDPC0001")

	status, answer := serverKeyCheckCall(t, srv, http.MethodGet, "")
	if status != http.StatusOK || answer.Enforced || answer.DevicesWithoutKey != 1 || answer.CountingSince.IsZero() {
		t.Fatalf("GET = %d %+v, want off with one device", status, answer)
	}
	if check.Refuse("") {
		t.Fatal("refused before the check was turned on")
	}

	for _, bad := range []string{`{}`, `{"enforced":"yes"}`, `not json`} {
		if status, _ := serverKeyCheckCall(t, srv, http.MethodPut, bad); status != http.StatusBadRequest {
			t.Errorf("PUT %s = %d, want 400", bad, status)
		}
	}
	if cfg.ServerKeyCheck() {
		t.Fatal("a refused PUT turned the check on")
	}

	status, answer = serverKeyCheckCall(t, srv, http.MethodPut, `{"enforced":true}`)
	if status != http.StatusOK || !answer.Enforced {
		t.Fatalf("PUT on = %d %+v", status, answer)
	}
	if stored, _ := database.GetConfig(config.ServerKeyCheckKey); stored != "on" {
		t.Errorf("stored %q, want on", stored)
	}
	if !check.Refuse("") || check.Refuse("pVnHZp3YQ0DvjqKpwkoh1iLiYcNh2e6xcV3UYp1yGpQ=") {
		t.Error("turned on, the check does not refuse a request without the key, or refuses the key")
	}

	if status, answer = serverKeyCheckCall(t, srv, http.MethodPut, `{"enforced":false}`); status != http.StatusOK || answer.Enforced || cfg.ServerKeyCheck() {
		t.Errorf("PUT off = %d %+v", status, answer)
	}
	if stored, _ := database.GetConfig(config.ServerKeyCheckKey); stored != "off" {
		t.Errorf("stored %q, want off", stored)
	}
}
