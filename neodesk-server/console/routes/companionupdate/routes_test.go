package companionupdate

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/companionreleases"
	"github.com/neo-stk/neodesk/neodesk-server/console/companionupdates"
	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
	"github.com/neo-stk/neodesk/neodesk-server/console/listen"
)

// The client API port answers the update files itself, in proxy mode too,
// where everything else goes to the server's API.
func TestClientAPIPortServesUpdateFiles(t *testing.T) {
	data := t.TempDir()
	releases := companionreleases.New(companionreleases.Options{DataDir: data})
	dir := filepath.Join(releases.Root(), "companion-v0.0.15")
	files := map[string]string{
		"manifest.json":                    `{"assets":[]}`,
		"signed-manifest.json":             `{"assets":[{"name":"NeoDesk-Companion-0.0.15-x64.msi"}]}`,
		"manifest.sig":                     "sig\n",
		"NeoDesk-Companion-0.0.15-x64.msi": "msi bytes",
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	updates := companionupdates.New(companionupdates.Options{Releases: releases, DataDir: data})
	forwarded := 0
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { forwarded++; w.WriteHeader(599) })
	port := listen.NewClientAPI(listen.ClientAPIOptions{
		Deps: &kit.Deps{CompanionUpdates: updates}, Shared: []func(*kit.Deps){ClientAPI},
		Proxy: true, APIOrigin: &url.URL{Scheme: "http", Host: "127.0.0.1:1"}, API: api,
	})
	get := func(path string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "203.0.113.7:4000"
		rec := httptest.NewRecorder()
		port.Handler().ServeHTTP(rec, req)
		body, _ := io.ReadAll(rec.Body)
		return rec.Code, string(body)
	}
	for path, want := range map[string]string{
		"/api/companion-update/generic/companion-v0.0.15/manifest.json":                    files["signed-manifest.json"],
		"/api/companion-update/generic/companion-v0.0.15/manifest.sig":                     "sig\n",
		"/api/companion-update/generic/companion-v0.0.15/NeoDesk-Companion-0.0.15-x64.msi": "msi bytes",
	} {
		if code, body := get(path); code != 200 || body != want {
			t.Errorf("%s: %d %q", path, code, body)
		}
	}
	if code, _ := get("/api/companion-update/generic/companion-v0.0.14/manifest.json"); code != http.StatusNotFound {
		t.Errorf("unknown release: %d", code)
	}
	if forwarded != 0 {
		t.Errorf("%d update requests went to the server's API", forwarded)
	}
}
