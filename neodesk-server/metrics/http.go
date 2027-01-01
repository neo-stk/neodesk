package metrics

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// HTTPMetrics are neodesk_http_requests_total and
// neodesk_http_request_duration_seconds. The route label is the pattern
// that answered (the mux pattern without its method, /api/peers/{id}),
// never the path, so device IDs and tokens do not become label values.
type HTTPMetrics struct {
	requests *prometheus.CounterVec
	duration *prometheus.HistogramVec
}

func newHTTPMetrics(reg prometheus.Registerer, buckets []float64) *HTTPMetrics {
	if len(buckets) == 0 {
		buckets = prometheus.DefBuckets
	}
	h := &HTTPMetrics{
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "neodesk_http_requests_total",
			Help: "HTTP requests by method, route pattern and status class",
		}, []string{"method", "route", "status"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "neodesk_http_request_duration_seconds",
			Help:    "Time to answer an HTTP request, by method and route pattern (upgraded connections are left out)",
			Buckets: buckets,
		}, []string{"method", "route"}),
	}
	reg.MustRegister(h.requests, h.duration)
	return h
}

// HTTP is the HTTP recorder, nil while METRICS_HTTP is off.
func (c *Collector) HTTP() *HTTPMetrics {
	if c == nil {
		return nil
	}
	return c.http
}

// RouteUnmatched is the route label of a request no pattern answered.
const RouteUnmatched = "unmatched"

type routeKey struct{}

// routeHolder carries the pattern that answered back up to Middleware.
// Handlers in between may copy the request (WithContext); the holder in
// the context is shared by every copy.
type routeHolder struct{ route string }

// SetRoute records the pattern that answers the request, for the route
// label. A router calls it when it picks a route; the last call wins. A
// leading method ("GET /api/x") is dropped. Without Middleware in front
// it does nothing.
func SetRoute(ctx context.Context, pattern string) {
	h, _ := ctx.Value(routeKey{}).(*routeHolder)
	if h == nil {
		return
	}
	if i := strings.IndexByte(pattern, ' '); i >= 0 {
		pattern = strings.TrimSpace(pattern[i+1:])
	}
	h.route = pattern
}

// RecordPattern wraps a http.ServeMux: after the mux served the request,
// its pattern (Request.Pattern, which the mux sets on the request it was
// handed) becomes the route label.
func RecordPattern(mux http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r)
		if r.Pattern != "" {
			SetRoute(r.Context(), r.Pattern)
		}
	})
}

// methodLabel keeps the method label to a fixed set.
func methodLabel(m string) string {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return m
	}
	return "other"
}

// statusClass is 1xx..5xx.
func statusClass(code int) string {
	switch {
	case code >= 500:
		return "5xx"
	case code >= 400:
		return "4xx"
	case code >= 300:
		return "3xx"
	case code >= 200:
		return "2xx"
	}
	return "1xx"
}

// MiddlewareWithLookup counts and times every request next answers. Put it
// in front of everything else, and RecordPattern (or a router that calls
// SetRoute) around the route table. A nil recorder returns next. For a
// request that doesn't reach the table (a middleware in front of it
// answered, such as a refused sign-in) lookup, nil for none, names the
// pattern that would have answered.
func (h *HTTPMetrics) MiddlewareWithLookup(next http.Handler, lookup func(*http.Request) string) http.Handler {
	if h == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		holder := &routeHolder{}
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r.WithContext(context.WithValue(r.Context(), routeKey{}, holder)))
		route := holder.route
		if route == "" && lookup != nil {
			SetRoute(context.WithValue(r.Context(), routeKey{}, holder), lookup(r))
			route = holder.route
		}
		if route == "" {
			route = RouteUnmatched
		}
		method := methodLabel(r.Method)
		code := sw.status
		if code == 0 {
			code = http.StatusOK
		}
		if sw.hijacked {
			code = http.StatusSwitchingProtocols
		}
		h.requests.WithLabelValues(method, route, statusClass(code)).Inc()
		if !sw.hijacked {
			h.duration.WithLabelValues(method, route).Observe(time.Since(start).Seconds())
		}
	})
}

// statusWriter remembers the status of the answer.
type statusWriter struct {
	http.ResponseWriter
	status   int
	hijacked bool
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		if w.status == 0 {
			w.status = http.StatusOK
		}
		f.Flush()
	}
}

func (w *statusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hj, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("metrics: the connection cannot be hijacked")
	}
	conn, rw, err := hj.Hijack()
	if err == nil {
		w.hijacked = true
	}
	return conn, rw, err
}

// Unwrap lets http.ResponseController reach the connection's writer.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
