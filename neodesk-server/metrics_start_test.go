package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/cluster"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/metrics"
)

// exercise records one of everything the collector's recorders take.
func exercise(mc *metrics.Collector) {
	mc.Rendezvous().Request(metrics.RendezvousRelay, "udp")()
	mc.Rendezvous().Failure(metrics.RendezvousRelay, "offline")
	mc.Relay().Bytes(10)
	mc.Relay().SessionEnded(time.Second)
	mc.DB().Query("sqlite", "query", time.Millisecond, false)
	mc.Auth().Login(metrics.LoginSuccess)
	mc.Jobs().Ran("x", nil)
	mc.SetEventSource(fakeEvents{})
}

type fakeEvents struct{}

func (fakeEvents) Published() int64      { return 1 }
func (fakeEvents) DroppedSlow() int64    { return 1 }
func (fakeEvents) DroppedCluster() int64 { return 1 }

func families(t *testing.T, mc *metrics.Collector) string {
	t.Helper()
	var out bytes.Buffer
	if err := mc.WritePrometheus(&out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// Each METRICS_* switch turns its own group off, and only that group.
func TestEveryMetricsSwitchTurnsItsGroupOff(t *testing.T) {
	groups := []struct {
		env    string
		set    func(*config.Config, bool)
		prefix string
	}{
		{"METRICS_RUNTIME", func(c *config.Config, v bool) { c.MetricsRuntime = v }, "go_goroutines"},
		{"METRICS_HTTP", func(c *config.Config, v bool) { c.MetricsHTTP = v }, ""},
		{"METRICS_RENDEZVOUS", func(c *config.Config, v bool) { c.MetricsRendezvous = v }, "neodesk_rendezvous_"},
		{"METRICS_RELAY", func(c *config.Config, v bool) { c.MetricsRelay = v }, "neodesk_relay_bytes_total"},
		{"METRICS_DB", func(c *config.Config, v bool) { c.MetricsDB = v }, "neodesk_db_"},
		{"METRICS_AUTH", func(c *config.Config, v bool) { c.MetricsAuth = v }, "neodesk_auth_"},
		{"METRICS_EVENTS", func(c *config.Config, v bool) { c.MetricsEvents = v }, "neodesk_events_"},
		{"METRICS_JOBS", func(c *config.Config, v bool) { c.MetricsJobs = v }, "neodesk_job_"},
	}
	for _, g := range groups {
		t.Run(g.env, func(t *testing.T) {
			cfg := config.DefaultConfig()
			g.set(cfg, false)
			mc := newMetricsCollector(cfg)
			exercise(mc)
			out := families(t, mc)
			if g.env == "METRICS_HTTP" {
				if mc.HTTP() != nil {
					t.Error("METRICS_HTTP=off still has an HTTP recorder")
				}
			} else if strings.Contains(out, "\n"+g.prefix) {
				t.Errorf("%s=off still writes %s", g.env, g.prefix)
			}
			for _, other := range groups {
				if other.env == g.env || other.prefix == "" {
					continue
				}
				if !strings.Contains(out, "\n"+other.prefix) {
					t.Errorf("%s=off also took away %s", g.env, other.prefix)
				}
			}
		})
	}
	cfg := config.DefaultConfig()
	if newMetricsCollector(cfg).HTTP() == nil {
		t.Error("METRICS_HTTP on has no HTTP recorder")
	}
	cfg.MetricsEnabled = false
	if newMetricsCollector(cfg) != nil {
		t.Error("METRICS_ENABLED=off still makes a collector")
	}
}

type failingCleanup struct{ cleanupCounter }

func (f *failingCleanup) CleanupOldPeerConnectionSessions(time.Duration) (int64, error) {
	return 0, errors.New("disk full")
}

// The cleanup jobs report their runs: success, failure, and nothing for
// an instance that skips the run for want of the lease.
func TestCleanupJobsReportTheirRuns(t *testing.T) {
	mc := metrics.New(metrics.Settings{Jobs: true})
	cleanupAvailabilityHistory(&cleanupCounter{}, cluster.Solo{}, mc.Jobs())
	cleanupConnectionSessions(&failingCleanup{}, cluster.Solo{}, mc.Jobs())
	cleanupConnectionSessions(&cleanupCounter{}, noLease{}, mc.Jobs())
	out := families(t, mc)
	for _, want := range []string{
		`neodesk_job_last_run_success{name="availability_history_cleanup"} 1`,
		`neodesk_job_runs_total{name="availability_history_cleanup",result="success"} 1`,
		`neodesk_job_last_run_success{name="connection_session_cleanup"} 0`,
		`neodesk_job_runs_total{name="connection_session_cleanup",result="failure"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("metrics lack %s:\n%s", want, out)
		}
	}
	if strings.Contains(out, `neodesk_job_last_success_timestamp_seconds{name="connection_session_cleanup"}`) {
		t.Error("a failed job has a last success")
	}
}

// A relay node serves /metrics only on NODE_METRICS_PORT, off by default,
// and only to the callers the allowlist or the token let in.
func TestRelayNodeMetricsEndpoint(t *testing.T) {
	cfg := config.DefaultConfig()
	env := map[string]string{}
	getenv := func(k string) string { return env[k] }
	if addr, err := nodeMetricsAddr(cfg, getenv); addr != "" || err != nil {
		t.Fatalf("without NODE_METRICS_PORT: %q %v, want off", addr, err)
	}
	env["NODE_METRICS_PORT"] = "nope"
	if _, err := nodeMetricsAddr(cfg, getenv); err == nil {
		t.Error("NODE_METRICS_PORT=nope is taken")
	}
	env["NODE_METRICS_PORT"] = "21130"
	cfg.MetricsEnabled = false
	if addr, _ := nodeMetricsAddr(cfg, getenv); addr != "" {
		t.Errorf("METRICS_ENABLED=off still opens %q", addr)
	}
	cfg.MetricsEnabled = true
	if addr, _ := nodeMetricsAddr(cfg, getenv); addr != ":21130" {
		t.Errorf("NODE_METRICS_PORT=21130 opens %q", addr)
	}

	mc := newNodeMetrics(cfg)
	mc.SetNodeState(func() metrics.NodeState { return metrics.NodeState{RelayActiveSessions: 3, Connected: true} })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	stop, err := serveNodeMetrics(t.Context(), addr, mc, metrics.Access{Allowlist: []string{"192.0.2.1"}, Token: "node-scrape-1"})
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	get := func(path, token string) (int, string) {
		req, _ := http.NewRequest(http.MethodGet, "http://"+addr+path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, _ := get("/metrics", ""); code != http.StatusUnauthorized {
		t.Errorf("/metrics from outside the allowlist without the token = %d, want 401", code)
	}
	if code, _ := get("/metrics", "wrong"); code != http.StatusUnauthorized {
		t.Errorf("/metrics with a wrong token = %d, want 401", code)
	}
	code, body := get("/metrics", "node-scrape-1")
	if code != http.StatusOK || !strings.Contains(body, "neodesk_node_connected 1\n") || !strings.Contains(body, "neodesk_relay_active_sessions 3\n") {
		t.Errorf("/metrics with the token = %d:\n%s", code, body)
	}
	if strings.Contains(body, "neodesk_peers_total") {
		t.Error("a relay node offers the server's device metrics")
	}
	if code, _ := get("/other", "node-scrape-1"); code != http.StatusNotFound {
		t.Errorf("/other on the metrics port = %d, want 404", code)
	}
}

// The settings page's metrics settings are what the configuration took
// from the environment: groups turned off and the listener, buckets and
// token named as set there, a value the server refused as the default,
// and the token only as set.
func TestConsoleMetricsSettingsFollowTheEnvironment(t *testing.T) {
	for _, name := range []string{"METRICS_ENABLED", "METRICS_RUNTIME", "METRICS_HTTP", "METRICS_RENDEZVOUS",
		"METRICS_RELAY", "METRICS_DB", "METRICS_AUTH", "METRICS_EVENTS", "METRICS_JOBS", "METRICS_CONSOLE",
		"METRICS_HTTP_BUCKETS", "METRICS_LISTEN", "METRICS_PUBLIC", "METRICS_IP_ALLOWLIST", "METRICS_TOKEN"} {
		t.Setenv(name, "")
	}
	const token = "tok-8d1e-not-for-the-page"
	t.Setenv("METRICS_DB", "off")
	t.Setenv("METRICS_JOBS", "N")
	t.Setenv("METRICS_RUNTIME", "maybe")
	t.Setenv("METRICS_LISTEN", "21130")
	t.Setenv("METRICS_HTTP_BUCKETS", "0.1, 0.5,2")
	t.Setenv("METRICS_IP_ALLOWLIST", "10.0.0.0/8, 192.0.2.7")
	t.Setenv("METRICS_TOKEN", token)
	cfg := config.DefaultConfig()
	cfg.LoadEnv()
	got := consoleMetricsSettings(cfg, os.Getenv)

	if !got.Enabled || !got.Console || got.Listen != ":21130" || got.APIPort != cfg.APIPort {
		t.Errorf("enabled %v, console %v, listen %q, API port %d", got.Enabled, got.Console, got.Listen, got.APIPort)
	}
	type row struct {
		Key, EnvVar    string
		Value, Default any
		FromEnv        bool
	}
	defaultBuckets := config.DefaultMetricsHTTPBuckets
	want := []row{
		{"enabled", "METRICS_ENABLED", true, true, false},
		{"runtime", "METRICS_RUNTIME", true, true, false},
		{"http", "METRICS_HTTP", true, true, false},
		{"rendezvous", "METRICS_RENDEZVOUS", true, true, false},
		{"relay", "METRICS_RELAY", true, true, false},
		{"db", "METRICS_DB", false, true, true},
		{"auth", "METRICS_AUTH", true, true, false},
		{"events", "METRICS_EVENTS", true, true, false},
		{"jobs", "METRICS_JOBS", false, true, true},
		{"console", "METRICS_CONSOLE", true, true, false},
		{"http_buckets", "METRICS_HTTP_BUCKETS", []float64{0.1, 0.5, 2}, defaultBuckets, true},
		{"listen", "METRICS_LISTEN", ":21130", "", true},
		{"public", "METRICS_PUBLIC", false, false, false},
		{"ip_allowlist", "METRICS_IP_ALLOWLIST", []string{"10.0.0.0/8", "192.0.2.7"}, []string{}, true},
		{"token", "METRICS_TOKEN", true, false, true},
	}
	if len(got.Settings) != len(want) {
		t.Fatalf("%d settings, want %d", len(got.Settings), len(want))
	}
	for i, w := range want {
		s := got.Settings[i]
		if g := (row{s.Key, s.EnvVar, s.Value, s.Default, s.FromEnv}); !reflect.DeepEqual(g, w) {
			t.Errorf("setting %d: %+v, want %+v", i, g, w)
		}
	}
	raw, err := json.Marshal(got.Settings)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), token) {
		t.Errorf("the settings hold the token: %s", raw)
	}

	// Buckets the server refused leave the default in force
	t.Setenv("METRICS_HTTP_BUCKETS", "1,0.5")
	t.Setenv("METRICS_TOKEN", "")
	cfg = config.DefaultConfig()
	cfg.LoadEnv()
	got = consoleMetricsSettings(cfg, os.Getenv)
	if b := got.Settings[10]; b.FromEnv || !reflect.DeepEqual(b.Value, defaultBuckets) {
		t.Errorf("refused buckets: %+v", b)
	}
	if tok := got.Settings[14]; tok.Value != false || tok.FromEnv {
		t.Errorf("no token: %+v", tok)
	}
}
