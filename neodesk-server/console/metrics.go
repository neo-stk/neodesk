package console

import (
	"io"
	"net"
	"net/http"
	"strconv"

	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
	"github.com/neo-stk/neodesk/neodesk-server/metrics"
)

// The console's own /metrics (Options.Metrics): the console's HTTP
// requests, its sign-ins and its background jobs, plus the runtime and
// build metrics of the process. It answers on the console's port only,
// never on the client API port.
//
// Callers that METRICS_PUBLIC, METRICS_IP_ALLOWLIST or METRICS_TOKEN let
// in get it before the pipeline (serveOpenMetrics); everyone else goes
// through the pipeline to the route, which needs a sign-in or an API
// token with metrics.view.

// metricsPath is where the console serves its metrics.
const metricsPath = "/metrics"

// registerMetrics adds the /metrics route and gives the jobs and the
// sign-ins their recorders. Without a collector it does nothing.
func (s *Server) registerMetrics(c *metrics.Collector, access metrics.Access) {
	if c == nil {
		return
	}
	s.metrics, s.metricsAccess = c, access
	s.jobs.SetMetrics(c.Jobs())
	if s.deps.Authn != nil {
		s.deps.Authn.SetMetrics(c.Auth())
	}
	// held alerts per maintenance window, running windows, paused rules
	if s.deps.Maintenance != nil {
		c.Registry().MustRegister(s.deps.Maintenance.Collector())
	}
	// requests to Wazuh by connection and result, waiting for the budget
	if s.deps.Wazuh != nil {
		c.Registry().MustRegister(s.deps.Wazuh.Collector())
	}
	d := s.deps
	s.router.NoSection().Get(metricsPath, s.serveMetrics, metricsSignIn, d.RequireAuth, d.RequirePermission("metrics.view"))
}

// metricsSignIn answers a scraper without a session or API token with 401
// and how to sign in, where the console's pages would send it to the
// sign-in page: Prometheus then reports an authentication error instead
// of a parse error of the sign-in page (#635).
func metricsSignIn(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if kit.Access(r).UserID != 0 {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="NeoDesk metrics"`)
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, "Sign-in required: send an API token with metrics.view as a bearer token\n")
	})
}

func (s *Server) serveMetrics(w http.ResponseWriter, r *http.Request) {
	s.metrics.Handler().ServeHTTP(w, r)
}

// serveOpenMetrics answers /metrics for the callers that need no account
// and reports whether it did.
func (s *Server) serveOpenMetrics(w http.ResponseWriter, r *http.Request) bool {
	if s.metrics == nil || r.URL.Path != metricsPath || (r.Method != http.MethodGet && r.Method != http.MethodHead) {
		return false
	}
	if !s.metricsAccess.Allows(r, s.cfg.TrustProxy.ClientIP(r)) {
		return false
	}
	s.serveMetrics(w, r)
	return true
}

// measured is the console's handler with the HTTP metrics in front: the
// route label is the pattern of the console's route that answered.
func (s *Server) measured() http.Handler {
	if s.metrics == nil {
		return s
	}
	return s.metrics.HTTP().MiddlewareWithLookup(s, func(r *http.Request) string {
		if route, ok := s.router.Find(r); ok {
			return route.Path
		}
		if route, ok := s.early.Find(r); ok {
			return route.Path
		}
		return ""
	})
}

// metricsSettings are the server's metrics settings with the console's
// own address (unless the caller named one), for the settings page; nil
// without settings.
func (s *Server) metricsSettings(in *kit.MetricsSettings) *kit.MetricsSettings {
	if in == nil {
		return nil
	}
	out := *in
	if out.ConsoleAddr != nil {
		return &out
	}
	out.ConsoleAddr = func() (int, bool) {
		_, port, err := net.SplitHostPort(s.net.addr)
		if err != nil {
			return 0, false
		}
		n, _ := strconv.Atoi(port)
		return n, s.net.cert != nil
	}
	return &out
}
