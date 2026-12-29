package api

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// The usage of a verified heartbeat goes to the alert rules when the
// reading was taken just now: a CPU value only with the time it covers,
// the combined disk value only from an app that doesn't know the one of its
// fullest disk, also when that one is null, and nothing from a device whose
// reading is old or whose clock is wrong.
func TestHeartbeatUsageGoesToTheAlertRules(t *testing.T) {
	srv, deviceID, deviceUUID, devicePriv, responsePub, _ := newConnectionModeFixture(t)
	var got []string
	show := func(v *float64) string {
		if v == nil {
			return "-"
		}
		return fmt.Sprint(*v)
	}
	srv.SetUsageReports(func(u UsageReport) {
		got = append(got, strings.Join([]string{u.DeviceID, show(u.CPU), show(u.Memory), show(u.FullestDisk), show(u.AllDisks), show(u.IdleSeconds)}, " "))
	})
	full := map[string]any{"cpu_percent": 84.5, "cpu_window_seconds": 60, "memory_percent": 41, "disk_percent": 22,
		"fullest_disk_percent": 93, "idle_seconds": 700}
	today := map[string]any{"cpu_percent": 100, "memory_percent": 30, "disk_percent": 87}
	for i, tt := range []struct {
		name    string
		taken   string
		metrics map[string]any
		status  string
		want    string
	}{
		{"all values", time.Now().UTC().Format(time.RFC3339Nano), full, "ok", deviceID + " 84.5 41 93 - 700"},
		{"no window, no fullest disk, no idle time", time.Now().Format(time.RFC3339), today, "ok", deviceID + " - 30 - 87 -"},
		{"a fullest disk the app can't tell", time.Now().Format(time.RFC3339),
			map[string]any{"memory_percent": 30, "disk_percent": 87, "fullest_disk_percent": nil}, "ok", deviceID + " - 30 - - -"},
		{"an old reading", time.Now().Add(-11 * time.Minute).Format(time.RFC3339), full, "ok", ""},
		{"a clock ahead", time.Now().Add(11 * time.Minute).Format(time.RFC3339), full, "ok", ""},
		{"no time", "", full, "ok", ""},
		{"a failed reading", time.Now().Format(time.RFC3339), full, "error", ""},
	} {
		got = nil
		seq := uint64(i + 1)
		payload := desktopIdentity(deviceID, deviceUUID, "")
		payload["telemetry"] = map[string]any{"telemetry_schema": 1, "sample_id": "s" + itoa(seq), "collected_at": tt.taken,
			"metrics": tt.metrics, "status": map[string]any{"metrics": tt.status}}
		postHeartbeat(t, srv, deviceID, deviceUUID, sealClientHeartbeat(t, srv, deviceID, devicePriv, seq, payload, responsePub))
		if joined := strings.Join(got, "|"); joined != tt.want {
			t.Errorf("%s: the rules got %q, want %q", tt.name, joined, tt.want)
		}
	}
}
