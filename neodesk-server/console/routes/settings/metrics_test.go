package settings_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
)

// metricsAnswer is the data of GET /api/settings/metrics.
type metricsAnswer struct {
	Available bool `json:"available"`
	Enabled   bool `json:"enabled"`
	Settings  []struct {
		Key         string `json:"key"`
		EnvVar      string `json:"env_var"`
		Value       any    `json:"value"`
		Default     any    `json:"default"`
		ValueSource string `json:"value_source"`
	} `json:"settings"`
	Endpoints []map[string]any `json:"endpoints"`
}

func readMetrics(t *testing.T, w *routetest.World) (metricsAnswer, string) {
	t.Helper()
	res := w.As("admin").Do("GET", "/api/settings/metrics", "")
	var answer struct {
		Success bool          `json:"success"`
		Data    metricsAnswer `json:"data"`
	}
	if err := json.Unmarshal([]byte(res.Body), &answer); res.Status != http.StatusOK || err != nil || !answer.Success {
		t.Fatalf("metrics settings: %d %s", res.Status, res.Body)
	}
	return answer.Data, res.Body
}

// The server's settings with some groups off, a token, an allowlist and
// a separate listener, as main hands them over.
func someMetricsSettings() *kit.MetricsSettings {
	return &kit.MetricsSettings{
		Enabled: true,
		Console: true,
		APIPort: 21114,
		Listen:  ":21130",
		// the test console does not listen on a port of its own
		ConsoleAddr: func() (int, bool) { return 5443, true },
		Settings: []kit.MetricsSetting{
			{Key: "enabled", EnvVar: "METRICS_ENABLED", Value: true, Default: true},
			{Key: "db", EnvVar: "METRICS_DB", Value: false, Default: true, FromEnv: true},
			{Key: "jobs", EnvVar: "METRICS_JOBS", Value: false, Default: true, FromEnv: true},
			{Key: "listen", EnvVar: "METRICS_LISTEN", Value: ":21130", Default: "", FromEnv: true},
			{Key: "ip_allowlist", EnvVar: "METRICS_IP_ALLOWLIST", Value: []string{"10.0.0.0/8"}, Default: []string{}, FromEnv: true},
			{Key: "token", EnvVar: "METRICS_TOKEN", Value: true, Default: false, FromEnv: true},
		},
	}
}

// Only server.config reads the metrics settings: signed out 401, without
// the permission the panel guard's 403, and no answer carries a value.
func TestMetricsSettingsNeedServerConfig(t *testing.T) {
	w := routetest.New(t, routetest.Options{MetricsSettings: someMetricsSettings()})
	if res := w.SignedOut().Do("GET", "/api/settings/metrics", ""); res.Status != http.StatusUnauthorized {
		t.Errorf("signed out: %d %s", res.Status, res.Body)
	}
	for _, role := range []string{"viewer", "operator", "guest_issuer"} {
		res := w.As(role).Do("GET", "/api/settings/metrics", "")
		if res.Status != http.StatusForbidden || strings.Contains(res.Body, "METRICS_") {
			t.Errorf("%s: %d %s, want 403 without the settings", role, res.Status, res.Body)
		}
	}
	if res := w.As("server_admin").Do("GET", "/api/settings/metrics", ""); res.Status != http.StatusOK {
		t.Errorf("server_admin: %d %s", res.Status, res.Body)
	}
}

// The answer is the settings main handed over: values, defaults and
// where each comes from, the token only as set, and where /metrics
// answers (the separate listener and the console's own port).
func TestMetricsSettingsShowTheServersValues(t *testing.T) {
	w := routetest.New(t, routetest.Options{MetricsSettings: someMetricsSettings()})
	got, body := readMetrics(t, w)
	if !got.Available || !got.Enabled {
		t.Errorf("available %v, enabled %v", got.Available, got.Enabled)
	}
	byKey := map[string]int{}
	for i, s := range got.Settings {
		byKey[s.Key] = i
	}
	want := []struct {
		key, env, source string
		value, def       any
	}{
		{"enabled", "METRICS_ENABLED", "default", true, true},
		{"db", "METRICS_DB", "environment", false, true},
		{"jobs", "METRICS_JOBS", "environment", false, true},
		{"listen", "METRICS_LISTEN", "environment", ":21130", ""},
		{"ip_allowlist", "METRICS_IP_ALLOWLIST", "environment", []any{"10.0.0.0/8"}, []any{}},
		{"token", "METRICS_TOKEN", "environment", true, false},
	}
	if len(got.Settings) != len(want) {
		t.Fatalf("%d settings, want %d: %s", len(got.Settings), len(want), body)
	}
	for i, w := range want {
		s := got.Settings[i]
		if s.Key != w.key || s.EnvVar != w.env || s.ValueSource != w.source || !reflect.DeepEqual(s.Value, w.value) || !reflect.DeepEqual(s.Default, w.def) {
			t.Errorf("setting %d: %+v, want %+v", i, s, w)
		}
	}
	wantEndpoints := []map[string]any{
		{"target": "server", "address": ":21130"},
		{"target": "console", "port": float64(5443), "https": true},
	}
	if !reflect.DeepEqual(got.Endpoints, wantEndpoints) {
		t.Errorf("endpoints %v, want %v", got.Endpoints, wantEndpoints)
	}
}

// Without METRICS_LISTEN the server's /metrics is on the API port; with
// METRICS_CONSOLE off the console has none; with METRICS_ENABLED off
// nothing answers.
func TestMetricsSettingsEndpoints(t *testing.T) {
	m := someMetricsSettings()
	m.Listen, m.Console = "", false
	got, _ := readMetrics(t, routetest.New(t, routetest.Options{MetricsSettings: m}))
	if want := []map[string]any{{"target": "server", "port": float64(21114)}}; !reflect.DeepEqual(got.Endpoints, want) {
		t.Errorf("on the API port: %v, want %v", got.Endpoints, want)
	}
	off := someMetricsSettings()
	off.Enabled = false
	got, _ = readMetrics(t, routetest.New(t, routetest.Options{MetricsSettings: off}))
	if got.Enabled || len(got.Endpoints) != 0 || len(got.Settings) == 0 {
		t.Errorf("metrics off: %+v", got)
	}
}

// A console the server handed no settings says so instead of guessing.
func TestMetricsSettingsWithoutTheServer(t *testing.T) {
	got, body := readMetrics(t, routetest.New(t, routetest.Options{}))
	if got.Available || len(got.Settings) != 0 || len(got.Endpoints) != 0 {
		t.Errorf("without settings: %s", body)
	}
}
