package settings

import (
	"net/http"

	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
)

// GET /api/settings/metrics (server.config) shows the server's Prometheus
// metrics settings as it read them at its start (kit.Deps.Metrics), for
// the Settings page: each with its variable, its value, its built-in
// default and whether the environment set it, and where /metrics answers.
// The settings are environment variables only, read at the start, so the
// page can't change them. METRICS_TOKEN comes as whether it is set.

// metricsSetting is one entry of the answer.
type metricsSetting struct {
	Key         string `json:"key"`
	EnvVar      string `json:"env_var"`
	Value       any    `json:"value"`
	Default     any    `json:"default"`
	ValueSource string `json:"value_source"`
}

// metricsEndpoint is a place /metrics answers: the server's API port or
// its separate listener (address), or the console's port.
type metricsEndpoint struct {
	Target  string `json:"target"`
	Port    int    `json:"port,omitempty"`
	Address string `json:"address,omitempty"`
	HTTPS   bool   `json:"https,omitempty"`
}

type metricsAnswer struct {
	// Available is false when the server named no settings: a console
	// that runs without the server in its process.
	Available bool              `json:"available"`
	Enabled   bool              `json:"enabled"`
	Settings  []metricsSetting  `json:"settings"`
	Endpoints []metricsEndpoint `json:"endpoints"`
}

func (g *general) getMetrics(w http.ResponseWriter, r *http.Request) {
	kit.OK(w, r, metricsView(g.d.Metrics))
}

// metricsView is the answer for the settings m.
func metricsView(m *kit.MetricsSettings) metricsAnswer {
	out := metricsAnswer{Settings: []metricsSetting{}, Endpoints: []metricsEndpoint{}}
	if m == nil {
		return out
	}
	out.Available, out.Enabled = true, m.Enabled
	for _, s := range m.Settings {
		src := sourceDefault
		if s.FromEnv {
			src = sourceEnvironment
		}
		out.Settings = append(out.Settings, metricsSetting{Key: s.Key, EnvVar: s.EnvVar, Value: s.Value, Default: s.Default, ValueSource: src})
	}
	if !m.Enabled {
		return out
	}
	if m.Listen != "" {
		out.Endpoints = append(out.Endpoints, metricsEndpoint{Target: "server", Address: m.Listen})
	} else if m.APIPort > 0 {
		out.Endpoints = append(out.Endpoints, metricsEndpoint{Target: "server", Port: m.APIPort})
	}
	if m.Console && m.ConsoleAddr != nil {
		if port, https := m.ConsoleAddr(); port > 0 {
			out.Endpoints = append(out.Endpoints, metricsEndpoint{Target: "console", Port: port, HTTPS: https})
		}
	}
	return out
}
