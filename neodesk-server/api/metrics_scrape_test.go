package api

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/metrics"
	"github.com/neo-stk/neodesk/neodesk-server/peer"
)

// bannedCounting counts the banned-count queries a scrape makes.
type bannedCounting struct {
	db.Database
	calls atomic.Int64
}

func (b *bannedCounting) GetBannedPeerCount() (int, error) {
	b.calls.Add(1)
	return b.Database.GetBannedPeerCount()
}

func scrapeMetrics(t *testing.T, h http.Handler) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.RemoteAddr = "203.0.113.9:4000"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics = %d: %s", rec.Code, rec.Body.String())
	}
	return rec.Body.String()
}

// A scrape reads the device counts from the map and does not query the
// database every time: the banned count is cached for bannedCountTTL.
func TestMetricsScrapeDoesNotQueryTheDatabaseEachTime(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.MetricsPublic = true
	base := testSetupDB(t)
	defer base.Close()
	counting := &bannedCounting{Database: base}

	peers := peer.NewMap()
	peers.Put(&peer.Entry{ID: "ON1", LastReg: time.Now()})
	peers.Put(&peer.Entry{ID: "ON2", LastReg: time.Now()})
	peers.Put(&peer.Entry{ID: "OLD", LastReg: time.Now(), MissedBeats: config.CriticalThreshold})
	srv := New(cfg, counting, peers, nil, "1.0.0-test")
	srv.SetMetrics(metrics.NewCollector())
	h := srv.ListenerHandler()

	var body string
	for range 5 {
		body = scrapeMetrics(t, h)
	}
	if n := counting.calls.Load(); n != 1 {
		t.Errorf("5 scrapes queried the banned count %d times, want 1", n)
	}
	for _, want := range []string{"neodesk_peers_total 3", "neodesk_peers_online 2", "neodesk_peers_critical 1", "neodesk_peers_offline 0"} {
		if !strings.Contains(body, want+"\n") {
			t.Errorf("scrape lacks %q:\n%s", want, body)
		}
	}
}

// Without a collector (METRICS_ENABLED=off) /metrics is not found.
func TestMetricsOffIsNotFound(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.MetricsPublic = true
	database := testSetupDB(t)
	defer database.Close()
	srv := New(cfg, database, peer.NewMap(), nil, "1.0.0-test")
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.RemoteAddr = "203.0.113.9:4000"
	rec := httptest.NewRecorder()
	srv.ListenerHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /metrics without a collector = %d, want 404", rec.Code)
	}
}

// The API's listener lets METRICS_IP_ALLOWLIST reach /metrics without
// credentials and asks everyone else for them (401), on all three routes
// behind metricsGuard.
func TestMetricsAllowlistReachesTheGuard(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.MetricsAllowlist = "198.51.100.0/24"
	database := testSetupDB(t)
	defer database.Close()
	srv := New(cfg, database, peer.NewMap(), nil, "1.0.0-test")
	srv.SetMetrics(metrics.NewCollector())
	h := srv.ListenerHandler()
	for _, path := range []string{"/metrics", "/api/health/detail", "/api/server/stats"} {
		for _, c := range []struct {
			from string
			want int
		}{{"198.51.100.7:5000", http.StatusOK}, {"203.0.113.9:5000", http.StatusUnauthorized}} {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.RemoteAddr = c.from
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Errorf("GET %s from %s = %d, want %d", path, c.from, rec.Code, c.want)
			}
		}
	}
}

// The API's listener counts requests by route pattern: requests for many
// device IDs, answered or refused, make one series of /api/peers/{id}.
func TestAPIHTTPMetricsUseTheRoutePattern(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.APIPort = 19961
	cfg.MetricsPublic = true
	database := testSetupDB(t)
	defer database.Close()
	srv := New(cfg, database, peer.NewMap(), nil, "1.0.0-test")
	srv.SetMetrics(metrics.NewCollector())
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	time.Sleep(100 * time.Millisecond)
	base := fmt.Sprintf("http://127.0.0.1:%d", cfg.APIPort)
	for _, id := range []string{"DEVICE111", "DEVICE222", "DEVICE333"} {
		if resp, err := http.Get(base + "/api/peers/" + id); err == nil {
			resp.Body.Close()
		}
		if resp, err := testAuthGet(base + "/api/peers/" + id); err == nil {
			resp.Body.Close()
		}
	}
	resp, err := http.Get(base + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	body := string(raw)
	if strings.Contains(body, "DEVICE111") {
		t.Errorf("a device ID is in the metrics:\n%s", body)
	}
	for _, want := range []string{
		`neodesk_http_requests_total{method="GET",route="/api/peers/{id}",status="4xx"} 6`,
		`neodesk_http_request_duration_seconds_count{method="GET",route="/api/peers/{id}"} 6`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %s:\n%s", want, grepLines(body, "neodesk_http_"))
		}
	}
}

func grepLines(body, prefix string) string {
	var out []string
	for _, l := range strings.Split(body, "\n") {
		if strings.HasPrefix(l, prefix) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// METRICS_TOKEN lets a scraper in with "Authorization: Bearer <token>";
// a wrong token, or none, is asked for credentials.
func TestMetricsTokenReachesTheMetrics(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.MetricsToken = "scrape-secret-1"
	database := testSetupDB(t)
	defer database.Close()
	srv := New(cfg, database, peer.NewMap(), nil, "1.0.0-test")
	srv.SetMetrics(metrics.NewCollector())
	h := srv.ListenerHandler()
	for _, c := range []struct {
		auth string
		want int
	}{{"Bearer scrape-secret-1", http.StatusOK}, {"bearer scrape-secret-1", http.StatusOK}, {"Bearer scrape-secret-2", http.StatusUnauthorized}, {"", http.StatusUnauthorized}} {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.RemoteAddr = "203.0.113.9:5000"
		if c.auth != "" {
			req.Header.Set("Authorization", c.auth)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("GET /metrics with %q = %d, want %d", c.auth, rec.Code, c.want)
		}
	}
}

// METRICS_LISTEN moves /metrics to its own listener: the API port no
// longer answers it, the listener answers it behind the same rules and
// nothing else, and health detail stays on the API port.
func TestMetricsListenMovesMetricsOffTheAPIPort(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.APIPort = freePort(t)
	metricsPort := freePort(t)
	cfg.MetricsListen = fmt.Sprint(metricsPort)
	cfg.MetricsAllowlist = "127.0.0.1"
	database := testSetupDB(t)
	defer database.Close()
	srv := New(cfg, database, peer.NewMap(), nil, "1.0.0-test")
	srv.SetMetrics(metrics.NewCollector())
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	time.Sleep(100 * time.Millisecond)
	get := func(port int, path string) int {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d%s", port, path))
		if err != nil {
			t.Fatalf("GET :%d%s: %v", port, path, err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := get(cfg.APIPort, "/metrics"); got != http.StatusNotFound {
		t.Errorf("/metrics on the API port = %d, want 404", got)
	}
	if got := get(metricsPort, "/metrics"); got != http.StatusOK {
		t.Errorf("/metrics on the metrics listener = %d, want 200", got)
	}
	if got := get(metricsPort, "/api/peers"); got != http.StatusNotFound {
		t.Errorf("/api/peers on the metrics listener = %d, want 404", got)
	}
	if got := get(cfg.APIPort, "/api/health/detail"); got != http.StatusOK {
		t.Errorf("/api/health/detail on the API port = %d, want 200", got)
	}

	// From an address the rules do not let in, the listener asks for credentials
	h := srv.MetricsHandler()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.RemoteAddr = "203.0.113.9:5000"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("/metrics on the listener from outside the allowlist = %d, want 401", rec.Code)
	}
}

// Behind a trusted proxy the metrics rules check the forwarded client, as
// the outside gate does: an allowlisted client gets in, the proxy's own
// address does not let every client in, and an untrusted host cannot
// claim an allowlisted address.
func TestMetricsAllowlistBehindATrustedProxy(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.TrustProxy = true
	nets, err := config.ParseTrustedProxies("10.0.0.5")
	if err != nil {
		t.Fatal(err)
	}
	cfg.TrustedProxies = nets
	cfg.MetricsAllowlist = "198.51.100.7,10.0.0.5"
	database := testSetupDB(t)
	defer database.Close()
	srv := New(cfg, database, peer.NewMap(), nil, "1.0.0-test")
	srv.SetMetrics(metrics.NewCollector())
	h := srv.ListenerHandler()
	for _, c := range []struct {
		remote, forwarded string
		want              int
	}{
		{"10.0.0.5:4000", "198.51.100.7", http.StatusOK},
		{"10.0.0.5:4000", "203.0.113.9", http.StatusUnauthorized},
		{"203.0.113.20:4000", "198.51.100.7", http.StatusUnauthorized},
	} {
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		req.RemoteAddr = c.remote
		req.Header.Set("X-Forwarded-For", c.forwarded)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("GET /metrics from %s for %s = %d, want %d", c.remote, c.forwarded, rec.Code, c.want)
		}
	}
}
