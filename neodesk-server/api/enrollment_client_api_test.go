package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// An app whose API address is https://<host>/client-api signs that path,
// and the console cuts the prefix off before the server sees the request.
// Its proof gets the device its token all the same. A proof for another
// path or with another key still gets none, and one proof counts once,
// whichever way it comes.
func TestAProofSignedUnderClientAPIIssuesTheToken(t *testing.T) {
	const id, register, status = "BD-PREFIX", "/api/devices/register", "/api/devices/register/status"
	database := testSetupDB(t)
	defer database.Close()
	publicKey, privateKey, _ := ed25519.GenerateKey(rand.Reader)
	_, otherKey, _ := ed25519.GenerateKey(rand.Reader)
	if err := database.UpsertPeer(&db.Peer{ID: id, UUID: "machine-prefix"}); err != nil {
		t.Fatal(err)
	}
	srv := New(config.DefaultConfig(), database, peer.NewMap(), nil, "test")
	key := base64.StdEncoding.EncodeToString(publicKey)
	if err := srv.storeNdMgmtPublicKey(id, key); err != nil {
		t.Fatal(err)
	}
	under := true // as the console marks a request that came to /client-api
	ask := func(method, path string, headers http.Header) string {
		t.Helper()
		ctx := context.Background()
		if under {
			ctx = httpx.WithClientAPIPath(ctx)
		}
		rec := httptest.NewRecorder()
		if method == http.MethodPost {
			body, _ := json.Marshal(map[string]any{"device_id": id, "uuid": "machine-prefix", "public_key": key})
			req := httptest.NewRequest(method, path, bytes.NewReader(body)).WithContext(ctx)
			applyHeaders(req, headers)
			srv.handleDeviceRegister(rec, req)
		} else {
			req := httptest.NewRequest(method, path+"?device_id="+id, nil).WithContext(ctx)
			applyHeaders(req, headers)
			srv.handleDeviceRegisterStatus(rec, req)
		}
		var resp EnrollmentResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
		}
		return resp.DeviceToken
	}
	for _, route := range []struct{ method, path string }{{http.MethodPost, register}, {http.MethodGet, status}} {
		for name, headers := range map[string]http.Header{
			"another prefix":      signedEnrollmentHeaders(t, privateKey, route.method, "/other"+route.path, id, publicKey),
			"the prefix twice":    signedEnrollmentHeaders(t, privateKey, route.method, "/client-api/client-api"+route.path, id, publicKey),
			"another route":       signedEnrollmentHeaders(t, privateKey, route.method, "/client-api/api/pairing/redeem", id, publicKey),
			"another method":      signedEnrollmentHeaders(t, privateKey, http.MethodPut, "/client-api"+route.path, id, publicKey),
			"another device's id": signedEnrollmentHeaders(t, privateKey, route.method, "/client-api"+route.path, "BD-OTHER", publicKey),
			"another key":         signedEnrollmentHeaders(t, otherKey, route.method, "/client-api"+route.path, id, publicKey),
		} {
			if ask(route.method, route.path, headers) != "" {
				t.Errorf("%s %s gave a token for a proof with %s", route.method, route.path, name)
			}
		}
		under = false
		if ask(route.method, route.path, signedEnrollmentHeaders(t, privateKey, route.method, "/client-api"+route.path, id, publicKey)) != "" {
			t.Errorf("%s %s gave a token for the longer path to a request that didn't come under /client-api", route.method, route.path)
		}
		under = true
		proof := signedEnrollmentHeaders(t, privateKey, route.method, "/client-api"+route.path, id, publicKey)
		if ask(route.method, route.path, proof) == "" {
			t.Errorf("%s %s gave no token for a proof signed under /client-api", route.method, route.path)
		}
		if ask(route.method, route.path, proof) != "" {
			t.Errorf("%s %s gave a second token for the same proof", route.method, route.path)
		}
	}
}
