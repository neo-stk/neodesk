package policies_test

import (
	"context"
	"net/http"
	"path/filepath"
	"slices"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath/proxytest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// withDevices mounts the group as register does, with the device token
// check on the group's database and the token rows that
// testdata/device_vectors.json was recorded with.
func withDevices(t *testing.T) func(d *kit.Deps) {
	return func(d *kit.Deps) {
		ctx := context.Background()
		service, err := authn.New(authn.Options{DB: d.Store, GoAPI: goapi.New(http.NotFoundHandler())})
		if err != nil {
			t.Fatal(err)
		}
		d.Authn = service
		if _, err := d.Store.Exec(ctx, "INSERT INTO users (id, username, password_hash, role) VALUES (1, 'device-owner', 'x', 'operator')"); err != nil {
			t.Fatal(err)
		}
		for _, row := range [][2]string{{"tok-device-a", "device-a"}, {"tok-device-b", "device-b"}, {"tok-numeric", "123"}, {"tok-unbound", ""}} {
			if _, err := d.Store.Exec(ctx, "INSERT INTO access_tokens (token, token_hash, user_id, client_id, client_uuid, expires_at, token_kind) VALUES (?, ?, 1, ?, '', '2999-01-01 00:00:00', 'device')",
				row[0], authn.HashAccessToken(row[0]), row[1]); err != nil {
				t.Fatal(err)
			}
		}
		register(d)
	}
}

// deviceFixes are the vectors of device_vectors.json whose answer a bug
// fix of BUGS.md changed on purpose (proxytest.Replay).
var deviceFixes = slices.Concat(proxytest.Fixes("DV1",
	// The policy is the token's device's: a request that names its own
	// device in the body gets that policy whatever the query or
	// X-Device-Id names, at both mounts.
	14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26,
	41, 42, 43, 44, 45, 46, 47, 48, 49, 50, 51, 52, 53,
), proxytest.Fixes("DV4",
	// Only text names a device: a number or a list is refused as another
	// device, where Node compared the text String() made of it.
	92, 93, 114, 115,
), proxytest.Fixes("FL6",
	// The body goes to the API server with every member, also __proto__,
	// constructor and prototype.
	97, 119,
), proxytest.Fixes("AT1",
	// Device verification (#1465): the attestation report no longer needs or
	// forwards a software fingerprint — the security-chip binding is in
	// platform_data. A report with only device_id is valid and goes to the
	// API server; only a missing device_id is refused ("device_id required").
	// Both mounts (/api/dataguard-style plain and /api/nd).
	80, 84, 85, 86, 87, 88, 89, 90, 94, 95, 96, 98, 99, 100, 101, 102,
	106, 107, 108, 109, 110, 111, 112, 116,
	117, 118, 120, 121, 122, 123, 124, 125, 126, 127, 128, 129, 130, 131,
	132, 133, 134, 135, 136, 137, 138, 139, 140, 141, 142,
	143, 144, 145, 146, 147, 148, 149,
))

// TestDeviceVectors replays what the device routes of the Node file
// answered and asked the API server, with the device token checks in front
// (testdata/device_vectors.json).
func TestDeviceVectors(t *testing.T) {
	proxytest.Replay(t, filepath.Join("testdata", "device_vectors.json"), withDevices(t), deviceFixes...)
}

// withToken adds the device token to a request's headers.
func withToken(headers map[string]string, token string) map[string]string {
	out := map[string]string{"Authorization": "Bearer " + token}
	for name, value := range headers {
		out[name] = value
	}
	return out
}

// TestChallengeCheckOnly: the check-only read reaches the API server as one,
// and nothing else of the request's query does.
func TestChallengeCheckOnly(t *testing.T) {
	w := proxytest.NewWorld(t, withDevices(t))
	const challenge = "/api/peers/device-a/attestation/challenge"
	for query, want := range map[string]string{
		"":                  challenge,
		"?nonce=abc":        challenge,
		"?check=0":          challenge,
		"?check=1":          challenge + "?check=1",
		"?check=1&nonce=ab": challenge + "?check=1",
	} {
		rec, calls := w.Do(proxytest.Request{Path: "/api/nd/attestation-challenge" + query, Headers: withToken(nil, "tok-device-a")},
			&proxytest.Answer{Status: 200, Type: "application/json", Body: `{"recheck":true}`})
		if rec.Code != 200 || len(calls) != 1 || calls[0].URL != want {
			t.Errorf("GET %q: %d after %+v, want %s", query, rec.Code, calls, want)
		}
	}
}
