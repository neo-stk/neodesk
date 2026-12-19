package remote

import (
	"encoding/json"
	"net/http"
	"testing"
)

// TestViewerPrefersDisplayNameFromDeviceOrPeer verifies #1122:
// display_name on device or peer wins over hostname before falling back to hostname (and name for targets).
func TestViewerPrefersDisplayNameFromDeviceOrPeer(t *testing.T) {
	w, baseScene := scopedWorld(t)
	operator := as(5, "e2e_operator", "operator")
	okJSON := func(body string) apiAnswer {
		return apiAnswer{Status: http.StatusOK, Type: "application/json", Body: body}
	}

	cases := []struct {
		name     string
		path     string
		devices  map[string]json.RawMessage
		peerBody string
		wantName string
	}{
		{
			name: "peer display_name wins over device hostname",
			path: "/api/remote/viewer/dev-1",
			devices: map[string]json.RawMessage{
				"dev-1": json.RawMessage(`{"id":"dev-1","hostname":"HOST-001","platform":"Windows","tags":[]}`),
			},
			peerBody: `{"id":"dev-1","device_type":"rustdesk","display_name":"Reception PC"}`,
			wantName: "Reception PC",
		},
		{
			name: "device display_name wins over peer display_name",
			path: "/api/remote/viewer/dev-1",
			devices: map[string]json.RawMessage{
				"dev-1": json.RawMessage(`{"id":"dev-1","display_name":"Relay Alias","hostname":"HOST-001","platform":"Windows","tags":[]}`),
			},
			peerBody: `{"id":"dev-1","device_type":"rustdesk","display_name":"Peer Alias"}`,
			wantName: "Relay Alias",
		},
		{
			name: "hostname fallback when neither has display_name",
			path: "/api/remote/viewer/dev-1",
			devices: map[string]json.RawMessage{
				"dev-1": json.RawMessage(`{"id":"dev-1","hostname":"HOST-001","platform":"Windows","tags":[]}`),
			},
			peerBody: `{"id":"dev-1","device_type":"rustdesk"}`,
			wantName: "HOST-001",
		},
		{
			name:     "peer display_name used when device lookup returned nil",
			path:     "/api/remote/viewer/dev-1",
			devices:  map[string]json.RawMessage{},
			peerBody: `{"id":"dev-1","device_type":"rustdesk","display_name":"Peer Only"}`,
			wantName: "Peer Only",
		},
		{
			name:     "remote target falls back to name",
			path:     "/api/remote/viewer/rt_inside01",
			devices:  baseScene.Devices,
			peerBody: `{"id":"dev-1","device_type":"rustdesk"}`,
			wantName: "Inside",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sc := scene{
				Devices: tc.devices,
				API: map[string]apiAnswer{
					"GET /api/peers/dev-1":                okJSON(tc.peerBody),
					"GET /api/health/detail":              baseScene.API["GET /api/health/detail"],
					"GET /api/remote-targets/rt_inside01": baseScene.API["GET /api/remote-targets/rt_inside01"],
				},
				Relay: baseScene.Relay,
			}
			rec := w.do(&vector{Request: request{Method: "GET", Path: tc.path, Session: operator}, World: sc})
			if rec.Code != http.StatusOK {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
			var resp struct {
				Device struct {
					Name string `json:"name"`
				} `json:"device"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatalf("unmarshal: %v (%s)", err, rec.Body.String())
			}
			if resp.Device.Name != tc.wantName {
				t.Errorf("device.name = %q, want %q", resp.Device.Name, tc.wantName)
			}
		})
	}
}
