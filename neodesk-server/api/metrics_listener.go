package api

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/metrics"
)

// metricsAccess is the metrics endpoints' rules that need no account.
func (s *Server) metricsAccess() metrics.Access {
	return metrics.Access{Public: s.cfg.MetricsPublic, Allowlist: s.cfg.GetMetricsAllowlist(), Token: s.cfg.MetricsToken}
}

// metricsOnAPIPort reports whether /metrics answers on the API port:
// there is a collector and no separate metrics listener (METRICS_LISTEN).
func (s *Server) metricsOnAPIPort() bool {
	return s.metrics != nil && s.cfg.MetricsListenAddr() == ""
}

// MetricsHandler is what the separate metrics listener serves: GET
// /metrics behind metricsGuard, nothing else.
func (s *Server) MetricsHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", s.metricsGuard(s.handleMetrics))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not found", http.StatusNotFound)
	})
	return mux
}

// startMetricsListener opens METRICS_LISTEN for /metrics, with TLS when
// the API has it. Without a collector or an address it does nothing.
func (s *Server) startMetricsListener(ctx context.Context, useTLS bool) error {
	addr := s.cfg.MetricsListenAddr()
	if addr == "" || s.metrics == nil {
		return nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("api: metrics listener (METRICS_LISTEN) %s: %w", addr, err)
	}
	srv := &http.Server{
		Handler:           s.MetricsHandler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	if useTLS && s.httpSrv != nil {
		srv.TLSConfig = s.httpSrv.TLSConfig
	}
	s.metricsSrv = srv
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		log.Printf("[api] Prometheus metrics on %s/metrics", ln.Addr())
		var err error
		if srv.TLSConfig != nil {
			err = srv.ServeTLS(ln, "", "")
		} else {
			err = srv.Serve(ln)
		}
		if err != nil && err != http.ErrServerClosed {
			log.Printf("[api] metrics listener error: %v", err)
		}
	}()
	return nil
}
