package api

import (
	"bytes"
	"crypto/ed25519"
	cryptoRand "crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

func TestSecureEnvelopeMiddlewareAcceptsClientWrapper(t *testing.T) {
	srv, deviceID, _, devicePriv, responsePub, _ := newConnectionModeFixture(t)
	envelope := sealClientHeartbeat(
		t,
		srv,
		deviceID,
		devicePriv,
		1,
		map[string]any{"request": "ok"},
		responsePub,
	)
	body, err := json.Marshal(map[string]json.RawMessage{
		"neodesk_envelope": envelope,
	})
	if err != nil {
		t.Fatalf("marshal wrapped envelope: %v", err)
	}

	req := httptest.NewRequest(
		http.MethodGet,
		"/api/device-group/accessible",
		bytes.NewReader(body),
	)
	req.Header.Set("X-NeoDesk-Envelope", "1")
	req.Header.Set("X-NeoDesk-Device", deviceID)
	rec := httptest.NewRecorder()

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatalf("read decrypted payload: %v", err)
		}
		if string(payload) != `{"request":"ok"}` {
			t.Fatalf("decrypted payload = %s", payload)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})

	srv.secureEnvelopeMiddleware(next).ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body = %s", rec.Code, http.StatusOK, rec.Body.String())
	}
	var response map[string]json.RawMessage
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode encrypted response: %v", err)
	}
	if _, ok := response["neodesk_envelope"]; !ok {
		t.Fatalf("response missing neodesk_envelope: %s", rec.Body.String())
	}
}

// A device that has just joined can be faster than its registration with the
// signal server. It hears that, by its device token, so that it asks again
// soon. Nobody else does: the answer would say which IDs there are.
func TestARefusedEnvelopeNamesAMissingDeviceKeyToTheDeviceAlone(t *testing.T) {
	srv, known, _, _, responsePub, _ := newConnectionModeFixture(t)
	_, priv, err := ed25519.GenerateKey(cryptoRand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	unregistered, unknown := known+"new", known+"none"
	if err := srv.db.UpsertPeer(&db.Peer{ID: unregistered, UUID: "dXVpZC1uZXc"}); err != nil {
		t.Fatal(err)
	}
	tokenOf := map[string]string{}
	for _, id := range []string{known, unregistered, unknown} {
		tokenOf[id] = "token-of-" + id
		if err := srv.db.CreateDeviceToken(&db.DeviceToken{Token: tokenOf[id], TokenHash: hashToken(tokenOf[id]), Name: id, PeerID: id, Status: db.TokenStatusActive}); err != nil {
			t.Fatal(err)
		}
	}
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("a refused request ran") })
	for _, c := range []struct{ name, device, token, want string }{
		{"no key", unregistered, tokenOf[unregistered], "no_device_key"},
		{"not in the list of devices yet", unknown, tokenOf[unknown], "no_device_key"},
		{"no key, no token", unregistered, "", ""},
		{"no key, the token of another device", unregistered, tokenOf[known], ""},
		{"no key, a made-up token", unregistered, "made-up", ""},
		{"another key than the registered one", known, tokenOf[known], ""},
	} {
		envelope := sealClientHeartbeat(t, srv, c.device, priv, 1, map[string]any{}, responsePub)
		body, _ := json.Marshal(map[string]json.RawMessage{"neodesk_envelope": envelope})
		req := httptest.NewRequest(http.MethodGet, "/api/nd/dlp-policies", bytes.NewReader(body))
		req.Header.Set("X-NeoDesk-Envelope", "1")
		req.Header.Set("X-NeoDesk-Device", c.device)
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		rec := httptest.NewRecorder()
		srv.secureEnvelopeMiddleware(next).ServeHTTP(rec, req)
		var answer struct{ Error, Code string }
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if rec.Code != http.StatusUnauthorized || answer.Error != "secure_envelope_rejected" || answer.Code != c.want {
			t.Errorf("%s: %d %s, want 401 secure_envelope_rejected with the code %q", c.name, rec.Code, rec.Body, c.want)
		}
	}
}
