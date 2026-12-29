package companionupdate

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/clientrelease"
	"github.com/neodeskapp/neodesk/neodesk-server/console/companionreleases"
	"github.com/neodeskapp/neodesk/neodesk-server/console/companionupdates"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/listen"
)

// The client API port serves NeoDesk Headless the files of the release that
// was checked, and nothing else that lies beside them.
func TestClientAPIPortServesHeadlessUpdate(t *testing.T) {
	dir := t.TempDir()
	hash := func(text string) string { sum := sha256.Sum256([]byte(text)); return hex.EncodeToString(sum[:]) }
	const tar = "neodesk-headless-1.7.3-linux-x86_64.tar.gz"
	manifest := `{"schema_version":1,"sku":"neodesk-headless","version":"1.7.3","assets":[{"name":"` + tar + `","sha256":"` + hash("tar bytes") + `","size":9}]}`
	desktop := "neodesk-1.7.3-linux-x86_64.deb"
	sums := hash("tar bytes") + "  " + tar + "\n" + hash("deb bytes") + "  " + desktop + "\n" + hash(manifest) + "  " + clientrelease.HeadlessManifestFile + "\n"
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signature := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(sums)))
	for name, body := range map[string]string{
		tar: "tar bytes", desktop: "deb bytes", "notes.txt": "not signed", clientrelease.HeadlessManifestFile: manifest,
		clientrelease.SumsFile: sums, clientrelease.SignatureFile: signature,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{clientrelease.EnvLocalDir: dir, clientrelease.EnvPublicKey: base64.StdEncoding.EncodeToString(pub)}
	data := t.TempDir()
	client := clientrelease.New(clientrelease.Options{DataDir: data, Getenv: func(k string) string { return env[k] }})
	updates := companionupdates.New(companionupdates.Options{
		Releases: companionreleases.New(companionreleases.Options{DataDir: data}), DataDir: data, Headless: client.Headless,
	})
	port := listen.NewClientAPI(listen.ClientAPIOptions{
		Deps: &kit.Deps{CompanionUpdates: updates}, Shared: []func(*kit.Deps){ClientAPI},
		Proxy: true, APIOrigin: &url.URL{Scheme: "http", Host: "127.0.0.1:1"},
		API: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(599) }),
	})
	// Both ways in: the client API port and the server's API port
	get := func(handler http.Handler, path string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "203.0.113.7:4000"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		body, _ := io.ReadAll(rec.Body)
		return rec.Code, string(body)
	}
	const base = "/api/headless-update/"
	for _, handler := range []http.Handler{port.Handler(), updates.Handler()} {
		if code, _ := get(handler, base+"latest/"+companionupdates.HeadlessListFile); code != http.StatusNotFound {
			t.Errorf("a list before the release was checked: %d", code)
		}
	}
	if err := client.PrepareHeadless(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, handler := range []http.Handler{port.Handler(), updates.Handler()} {
		for path, want := range map[string]string{
			"latest/neodesk-desktop-releases.json":                 `[{"draft":false,"prerelease":false,"tag_name":"desktop-v1.7.3"}]`,
			"desktop-v1.7.3/SHA256SUMS":                            sums,
			"desktop-v1.7.3/SHA256SUMS.sig":                        signature,
			"desktop-v1.7.3/" + clientrelease.HeadlessManifestFile: manifest,
			"desktop-v1.7.3/" + tar:                                "tar bytes",
		} {
			if code, body := get(handler, base+path); code != 200 || body != want {
				t.Errorf("%s: %d %q", path, code, body)
			}
		}
		for _, path := range []string{
			"desktop-v1.7.3/" + desktop, "desktop-v1.7.3/notes.txt", "desktop-v1.7.2/" + tar, "latest/" + tar,
			"latest/SHA256SUMS", "desktop-v1.7.3/neodesk-desktop-releases.json", "desktop-v1.7.3/..%2fnotes.txt",
			"desktop-v1.7.3/%2e%2e/notes.txt",
		} {
			if code, body := get(handler, base+path); code < 300 || body == "not signed" {
				t.Errorf("%s: %d %q", path, code, body)
			}
		}
	}
}
