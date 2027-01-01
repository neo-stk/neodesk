package metrics

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
)

// testMux is a route table behind a middleware that copies the request,
// as the API's auth middleware does.
func testMux(h *HTTPMetrics) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/peers/{id}", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("POST /api/peers/{id}/ban", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "no", http.StatusForbidden)
	})
	mux.HandleFunc("GET /boom", func(w http.ResponseWriter, r *http.Request) { http.Error(w, "x", http.StatusInternalServerError) })
	copying := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		RecordPattern(mux).ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), struct{}{}, 1)))
	})
	return h.MiddlewareWithLookup(copying, nil)
}

func serve(h http.Handler, method, path string) {
	req := httptest.NewRequest(method, path, nil)
	h.ServeHTTP(httptest.NewRecorder(), req)
}

func series(f *dto.MetricFamily) []map[string]string {
	var out []map[string]string
	for _, m := range f.GetMetric() {
		labels := map[string]string{}
		for _, l := range m.GetLabel() {
			labels[l.GetName()] = l.GetValue()
		}
		out = append(out, labels)
	}
	return out
}

// The route label is the pattern, never the path: many device IDs make
// one series, and a path no route knows is "unmatched".
func TestHTTPRouteLabelIsThePattern(t *testing.T) {
	c := New(Settings{HTTP: true})
	h := testMux(c.HTTP())
	for _, id := range []string{"ABC123", "DEF456", "secret-token-1", "GHI789"} {
		serve(h, http.MethodGet, "/api/peers/"+id)
	}
	serve(h, http.MethodPost, "/api/peers/ABC123/ban")
	serve(h, http.MethodGet, "/no/such/path/ABC123")
	serve(h, "BREW", "/boom")
	serve(h, http.MethodGet, "/boom")

	families := scrape(t, c)
	reqs := families["neodesk_http_requests_total"]
	if reqs == nil {
		t.Fatal("neodesk_http_requests_total is missing")
	}
	want := map[string]float64{
		"GET /api/peers/{id} 2xx":      4,
		"POST /api/peers/{id}/ban 4xx": 1,
		"GET unmatched 4xx":            1,
		"other unmatched 4xx":          1,
		"GET /boom 5xx":                1,
	}
	got := map[string]float64{}
	for _, m := range reqs.GetMetric() {
		l := map[string]string{}
		for _, p := range m.GetLabel() {
			l[p.GetName()] = p.GetValue()
		}
		got[l["method"]+" "+l["route"]+" "+l["status"]] = m.GetCounter().GetValue()
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v (all: %v)", k, got[k], v, got)
		}
	}
	if len(got) != len(want) {
		t.Errorf("series %v, want exactly %v", got, want)
	}
	for _, name := range []string{"neodesk_http_requests_total", "neodesk_http_request_duration_seconds"} {
		for _, labels := range series(families[name]) {
			for _, v := range labels {
				if strings.Contains(v, "ABC123") || strings.Contains(v, "secret") || strings.Contains(v, "/no/such") {
					t.Errorf("%s has a raw path in its labels: %v", name, labels)
				}
			}
		}
	}
}

// METRICS_HTTP_BUCKETS sets the histogram's bounds.
func TestHTTPBucketsAreConfigurable(t *testing.T) {
	c := New(Settings{HTTP: true, HTTPBuckets: []float64{0.2, 3, 42}})
	serve(testMux(c.HTTP()), http.MethodGet, "/api/peers/X1")
	f := scrape(t, c)["neodesk_http_request_duration_seconds"]
	var bounds []float64
	for _, b := range f.GetMetric()[0].GetHistogram().GetBucket() {
		if !math.IsInf(b.GetUpperBound(), 1) {
			bounds = append(bounds, b.GetUpperBound())
		}
	}
	if len(bounds) != 3 || bounds[0] != 0.2 || bounds[1] != 3 || bounds[2] != 42 {
		t.Errorf("bounds %v, want [0.2 3 42]", bounds)
	}
}

// METRICS_HTTP=off: no recorder, the middleware is the handler itself and
// no neodesk_http_* metric is written.
func TestHTTPSwitchOff(t *testing.T) {
	c := New(Settings{})
	if c.HTTP() != nil {
		t.Fatal("HTTP off still has a recorder")
	}
	serve(testMux(c.HTTP()), http.MethodGet, "/api/peers/X1")
	if hasPrefix(scrape(t, c), "neodesk_http_") {
		t.Error("HTTP off still writes neodesk_http_* metrics")
	}
	var nilCollector *Collector
	if nilCollector.HTTP() != nil {
		t.Error("a nil collector has an HTTP recorder")
	}
}

// An upgraded connection counts as 1xx and stays out of the latency
// histogram, which would otherwise hold the socket's whole life.
func TestHTTPHijackedRequestsStayOutOfTheHistogram(t *testing.T) {
	c := New(Settings{HTTP: true})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /ws", func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		conn.Close()
	})
	srv := httptest.NewServer(c.HTTP().MiddlewareWithLookup(RecordPattern(mux), nil))
	defer srv.Close()
	if resp, err := http.Get(srv.URL + "/ws"); err == nil {
		resp.Body.Close()
	}
	// The client sees the closed connection before the server's handler
	// has returned and the middleware has counted the request: wait for it
	families := scrape(t, c)
	reqs := series(families["neodesk_http_requests_total"])
	for deadline := time.Now().Add(15 * time.Second); len(reqs) == 0 && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
		families = scrape(t, c)
		reqs = series(families["neodesk_http_requests_total"])
	}
	if len(reqs) != 1 || reqs[0]["status"] != "1xx" || reqs[0]["route"] != "/ws" {
		t.Errorf("requests %v, want one /ws 1xx", reqs)
	}
	if f := families["neodesk_http_request_duration_seconds"]; f != nil && len(f.GetMetric()) > 0 {
		t.Errorf("the hijacked request is in the histogram: %v", series(f))
	}
}
