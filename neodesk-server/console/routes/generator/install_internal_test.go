package generator

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	gen "github.com/neodeskapp/neodesk/neodesk-server/console/generator"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// contextProbe answers every request to GitHub with 404 and records
// whether the request's context was alive and when it ends.
type contextProbe struct {
	mu        sync.Mutex
	calls     int
	cancelled bool
	deadline  time.Time
}

func (p *contextProbe) RoundTrip(r *http.Request) (*http.Response, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if err := r.Context().Err(); err != nil {
		p.cancelled = true
		return nil, err
	}
	p.deadline, _ = r.Context().Deadline()
	return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader([]byte(`{}`))), Request: r}, nil
}

// TestInstallOutlivesTheRequest runs the source sync on a context that
// the request's end does not cancel, bounded by a deadline of its own
// (BUGS RV57: a closed tab or a proxy's read timeout killed git).
func TestInstallOutlivesTheRequest(t *testing.T) {
	seed := "BQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQU="
	probe := &contextProbe{}
	data := t.TempDir()
	env := []string{"NEODESK_CUSTOM_CLIENT_SIGNING_SEED=" + seed}
	service := gen.New(gen.Options{DataDir: data, Embedded: true, HTTP: probe, Env: func() []string { return env }})
	h := &handlers{gen: service, log: kit.NewLogger("error", false).Child("generator")}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r := httptest.NewRequest(http.MethodPost, "/api/generator/module/install", nil).WithContext(ctx)
	start := time.Now()
	h.install(httptest.NewRecorder(), r)
	if probe.calls == 0 || probe.cancelled || probe.deadline.Sub(start) < installDeadline-time.Minute || probe.deadline.Sub(start) > installDeadline+time.Minute {
		t.Errorf("%d requests, cancelled %v, deadline in %v", probe.calls, probe.cancelled, probe.deadline.Sub(start))
	}
}

// TestWithoutEmbeddedModeTheModuleIsUnavailable: without embedded mode
// the module routes install nothing and reach nothing outside. Install,
// the local install and the terms answer 409 embedded_builds_required,
// the status says that nothing can be built (#279: the download mode's
// templates trusted no console's key).
func TestWithoutEmbeddedModeTheModuleIsUnavailable(t *testing.T) {
	probe := &contextProbe{}
	data := t.TempDir()
	service := gen.New(gen.Options{DataDir: data, HTTP: probe, Env: func() []string { return nil }})
	h := &handlers{gen: service, log: kit.NewLogger("error", false).Child("generator")}
	for name, route := range map[string]http.HandlerFunc{"install": h.install, "install-local": h.installLocal, "accept-terms": h.acceptTerms} {
		w := httptest.NewRecorder()
		route(w, httptest.NewRequest(http.MethodPost, "/api/generator/module/"+name, bytes.NewReader([]byte("{}"))))
		if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), `"code":"embedded_builds_required"`) ||
			!strings.Contains(w.Body.String(), "NEODESK_CLIENT_GENERATOR_MODE=embedded") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body.String())
		}
	}
	w := httptest.NewRecorder()
	h.moduleStatus(w, httptest.NewRequest(http.MethodGet, "/api/generator/module/status", nil))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"status":"unavailable"`) || !strings.Contains(w.Body.String(), `"builds_possible":false`) {
		t.Errorf("status: %d %s", w.Code, w.Body.String())
	}
	if probe.calls != 0 {
		t.Errorf("%d requests to GitHub", probe.calls)
	}
	if entries, _ := os.ReadDir(data); len(entries) != 0 {
		t.Errorf("files written: %v", entries)
	}
}
