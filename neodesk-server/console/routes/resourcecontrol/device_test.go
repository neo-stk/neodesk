package resourcecontrol_test

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/authn"
	"github.com/neo-stk/neodesk/neodesk-server/console/goapi"
	"github.com/neo-stk/neodesk/neodesk-server/console/goapipath/proxytest"
	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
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
var deviceFixes = proxytest.Fixes("DV1",
	// The resource policy is the token's device's: a request that names
	// its own device in the query or the body gets that policy whatever
	// X-Device-Id or the query names, at both mounts.
	11, 12, 14, 15, 16, 17, 18, 19, 20, 21, 22,
	34, 35, 37, 38, 39, 40, 41, 42, 43, 44, 45,
)

// TestDeviceVectors replays what the device routes of the Node file
// answered and asked the API server, with the device token checks in front
// (testdata/device_vectors.json).
func TestDeviceVectors(t *testing.T) {
	proxytest.Replay(t, filepath.Join("testdata", "device_vectors.json"), withDevices(t), deviceFixes...)
}

// TestResourcePolicyIsTheTokensDevice: the route fetches the resource
// policy of the device the token is bound to. A request that names its own
// device in the query may name another in X-Device-Id, and one that names
// it in the body may name others in the query; they do not choose the
// policy (BUGS.md DV1).
func TestResourcePolicyIsTheTokensDevice(t *testing.T) {
	w := proxytest.NewWorld(t, withDevices(t))
	policy := &proxytest.Answer{Status: 200, Type: "application/json", Body: `{"usb":{}}`}
	own := `{"device_id":"device-a"}`
	for _, req := range []proxytest.Request{
		{Path: "/api/nd/resource-policy?device_id=device-a", Headers: map[string]string{"X-Device-Id": "device-b"}},
		{Path: "/api/nd/resource-policy?device_id=device-a", Headers: map[string]string{"X-Device-Id": " device-c "}},
		{Path: "/api/nd/resource-policy?device_id=device-a", Headers: map[string]string{"X-Device-Id": "bad id"}},
		{Path: "/api/nd/resource-policy?device_id=device-c", Body: &own},
		{Path: "/api/nd/resource-policy?device_id[]=device-c", Body: &own},
		{Path: "/api/nd/resource-policy?device_id[toString]=x", Body: &own},
		{Path: "/api/nd/api/nd/resource-policy?device_id=device-a", Headers: map[string]string{"X-Device-Id": "device-b"}},
	} {
		if req.Body != nil {
			req.Type = "application/json"
		}
		headers := map[string]string{"Authorization": "Bearer tok-device-a"}
		for name, value := range req.Headers {
			headers[name] = value
		}
		req.Headers = headers
		rec, calls := w.Do(req, policy)
		if rec.Code != 200 || rec.Body.String() != `{"usb":{}}` || len(calls) != 1 || calls[0].URL != "/api/devices/device-a/resources" {
			t.Errorf("GET %s %v: %d %s after %+v; want the policy of device-a", req.Path, req.Headers, rec.Code, rec.Body, calls)
		}
	}
}

// TestReportIsTheTokensDevice: a device's report on its rules goes to the
// API server for the device the token is bound to, with its body, and
// the answer is the API server's; without a token nothing is asked
// (#481).
func TestReportIsTheTokensDevice(t *testing.T) {
	w := proxytest.NewWorld(t, withDevices(t))
	saved := &proxytest.Answer{Status: 200, Type: "application/json", Body: `{"success":true,"device_id":"device-a"}`}
	report := `{"updated_at":"2026-12-02T10:00:00Z","kinds":{"usb":{"state":"compliant"}}}`
	for _, path := range []string{"/api/nd/resource-policy/report", "/api/nd/api/nd/resource-policy/report"} {
		rec, calls := w.Do(proxytest.Request{Method: "POST", Path: path, Type: "application/json", Body: &report,
			Headers: map[string]string{"Authorization": "Bearer tok-device-a", "X-Device-Id": "device-a"}}, saved)
		if rec.Code != 200 || rec.Body.String() != saved.Body {
			t.Errorf("POST %s: %d %s", path, rec.Code, rec.Body)
		}
		if len(calls) != 1 || calls[0].Method != "POST" || calls[0].URL != "/api/devices/device-a/resources/report" || calls[0].Body != report {
			t.Errorf("POST %s asked %+v, want the report of device-a", path, calls)
		}
	}
	refused := &proxytest.Answer{Status: 400, Type: "application/json", Body: `{"error":"usb: state must be one of compliant, partial, noncompliant, unsupported"}`}
	rec, _ := w.Do(proxytest.Request{Method: "POST", Path: "/api/nd/resource-policy/report", Type: "application/json", Body: &report,
		Headers: map[string]string{"Authorization": "Bearer tok-device-a"}}, refused)
	if rec.Code != 400 || rec.Body.String() != refused.Body {
		t.Errorf("a refused report: %d %s", rec.Code, rec.Body)
	}
	for _, headers := range []map[string]string{
		{},
		{"Authorization": "Bearer tok-device-a", "X-Device-Id": "device-b"},
	} {
		rec, calls := w.Do(proxytest.Request{Method: "POST", Path: "/api/nd/resource-policy/report", Type: "application/json", Body: &report, Headers: headers}, saved)
		if rec.Code < 400 || len(calls) != 0 {
			t.Errorf("POST with %v: %d %s after %+v, want a refusal and no call", headers, rec.Code, rec.Body, calls)
		}
	}
}

// TestEventsAreTheTokensDevice: the drives a device logs go to the API
// server for the device the token is bound to, with their body, and the
// answer is the API server's; without the token's device nothing is
// asked (#710).
func TestEventsAreTheTokensDevice(t *testing.T) {
	w := proxytest.NewWorld(t, withDevices(t))
	saved := &proxytest.Answer{Status: 200, Type: "application/json", Body: `{"success":true,"device_id":"device-a","logged":1}`}
	events := `{"events":[{"kind":"usb","vendor_id":"0781","product_id":"5583","label":"SanDisk Ultra","result":"allowed","seen_at":"2026-12-04T10:00:00Z"}]}`
	for _, path := range []string{"/api/nd/resource-policy/events", "/api/nd/api/nd/resource-policy/events"} {
		rec, calls := w.Do(proxytest.Request{Method: "POST", Path: path, Type: "application/json", Body: &events,
			Headers: map[string]string{"Authorization": "Bearer tok-device-a", "X-Device-Id": "device-a"}}, saved)
		if rec.Code != 200 || rec.Body.String() != saved.Body {
			t.Errorf("POST %s: %d %s", path, rec.Code, rec.Body)
		}
		if len(calls) != 1 || calls[0].Method != "POST" || calls[0].URL != "/api/devices/device-a/resources/events" || calls[0].Body != events {
			t.Errorf("POST %s asked %+v, want the events of device-a", path, calls)
		}
	}
	for _, headers := range []map[string]string{
		{},
		{"Authorization": "Bearer tok-device-a", "X-Device-Id": "device-b"},
	} {
		rec, calls := w.Do(proxytest.Request{Method: "POST", Path: "/api/nd/resource-policy/events", Type: "application/json", Body: &events, Headers: headers}, saved)
		if rec.Code < 400 || len(calls) != 0 {
			t.Errorf("POST with %v: %d %s after %+v, want a refusal and no call", headers, rec.Code, rec.Body, calls)
		}
	}
}
