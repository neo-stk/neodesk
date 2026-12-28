package generator

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	gen "github.com/neodeskapp/neodesk/neodesk-server/console/generator"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
)

// askedFor keeps the addresses a source sync asks for.
type askedFor struct{ urls []string }

func (a *askedFor) RoundTrip(r *http.Request) (*http.Response, error) {
	a.urls = append(a.urls, r.URL.String())
	return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`)), Request: r}, nil
}

// TestInstallTakesTheSourceTheHostSet: a sync of the client source asks
// GitHub for the repository and the ref the host set, and a request that
// names another one is refused before anything is asked or written.
func TestInstallTakesTheSourceTheHostSet(t *testing.T) {
	install := func(body string) (*httptest.ResponseRecorder, *askedFor, string) {
		asked, data := &askedFor{}, t.TempDir()
		env := []string{"NEODESK_CLIENT_REF=host-branch", "NEODESK_CUSTOM_CLIENT_SIGNING_SEED=BQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQUFBQU="}
		h := &handlers{gen: gen.New(gen.Options{DataDir: data, Embedded: true, HTTP: asked, Env: func() []string { return env }}),
			dataDir: data, log: kit.NewLogger("error", false).Child("generator")}
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/generator/module/install", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		middleware.RouteJSON(middleware.BodyOptions{Limit: 1 << 20})(http.HandlerFunc(h.install)).ServeHTTP(w, r)
		return w, asked, data
	}
	for _, body := range []string{`{"ref":"main"}`, `{"tag":"companion-v0.0.1"}`, `{"repo":"neo-stk/neodesk-client"}`, `{"ref":["main"]}`} {
		w, asked, data := install(body)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"code":"host_only_key"`) || len(asked.urls) != 0 {
			t.Errorf("%s: %d %s, asked for %v", body, w.Code, w.Body, asked.urls)
		}
		if entries, _ := os.ReadDir(data); len(entries) != 0 {
			t.Errorf("%s: files written: %v", body, entries)
		}
	}
	if _, asked, _ := install(`{}`); len(asked.urls) != 1 || !strings.HasSuffix(asked.urls[0], "/repos/neo-stk/neodesk-client/commits/host-branch") {
		t.Errorf("without a name: asked for %v", asked.urls)
	}
}
