package phase45

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/companionreleases"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// trickle sends nothing until open is closed: a large installer on a slow
// line.
type trickle struct {
	open  chan struct{}
	asked chan struct{}
	once  sync.Once
	body  io.Reader
}

func (t *trickle) Read(p []byte) (int, error) {
	t.once.Do(func() { close(t.asked) })
	<-t.open
	return t.body.Read(p)
}

func (t *trickle) Close() error { return nil }

// slowRelease is a signed release companion-v1.0.0 on a made-up GitHub
// whose Windows installer trickles until open is closed.
func slowRelease(t *testing.T) (companionreleases.Options, *trickle) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var zipped bytes.Buffer
	zw := zip.NewWriter(&zipped)
	w, _ := zw.Create("agent/NeoDesk.exe")
	_, _ = w.Write([]byte("x"))
	_ = zw.Close()
	files := map[string][]byte{"agent-windows.zip": zipped.Bytes(), "agent-linux.tar.gz": []byte("tar.gz bytes")}
	var sums strings.Builder
	var assets []any
	for _, name := range []string{"agent-windows.zip", "agent-linux.tar.gz"} {
		sum := sha256.Sum256(files[name])
		digest := hex.EncodeToString(sum[:])
		sums.WriteString(digest + "  " + name + "\n")
		assets = append(assets, map[string]any{"name": name, "platform": "p", "sha256": digest, "size": len(files[name])})
	}
	manifest, _ := json.Marshal(map[string]any{"schema_version": 1, "sku": "neodesk-companion", "generic": true, "external_config": false, "assets": assets})
	files["manifest.json"] = manifest
	files["manifest.sig"] = []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(key, manifest)))
	files["SHA256SUMS"] = []byte(sums.String())
	slow := &trickle{open: make(chan struct{}), asked: make(chan struct{}), body: bytes.NewReader(files["agent-windows.zip"])}
	var listed []any
	for name := range files {
		listed = append(listed, map[string]any{"name": name, "browser_download_url": "https://github.com/neo-stk/neodesk-client/releases/download/companion-v1.0.0/" + name})
	}
	release := map[string]any{"tag_name": "companion-v1.0.0", "assets": listed}
	list, _ := json.Marshal([]any{release})
	single, _ := json.Marshal(release)
	transport := roundTrip(func(r *http.Request) (*http.Response, error) {
		ok := func(body io.ReadCloser) *http.Response {
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: body}
		}
		if strings.HasPrefix(r.URL.Host, "api.github.com") {
			// open fetches the chosen release by tag; the list has no assets.
			if strings.Contains(r.URL.Path, "/releases/tags/") {
				return ok(io.NopCloser(bytes.NewReader(single))), nil
			}
			return ok(io.NopCloser(bytes.NewReader(list))), nil
		}
		name := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		if name == "agent-windows.zip" {
			return ok(slow), nil
		}
		return ok(io.NopCloser(bytes.NewReader(files[name]))), nil
	})
	return companionreleases.Options{DataDir: t.TempDir(), PublicKey: base64.StdEncoding.EncodeToString(pub), HTTP: transport,
		ListTar: func(context.Context, []byte) (string, error) { return "agent/\nagent/neodesk\n", nil }}, slow
}

// An import that takes minutes answers at once that it runs: no request is
// held open until a write deadline or a proxy cuts it (EOF). A second
// Import while it runs is told so in a sentence, with no file system
// error, and the state says importing until the import has ended with its
// real result: the release imported, an audit entry.
func TestASlowImportAnswersThatItRuns(t *testing.T) {
	db := storetest.Migrated(t)
	opts, slow := slowRelease(t)
	h := &handlers{d: &kit.Deps{Audit: auditlog.New(db), Store: db}, releases: companionreleases.New(opts)}
	post := func() *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		h.syncRelease(rec, httptest.NewRequest(http.MethodPost, "/api/companion-releases/sync", nil))
		return rec
	}
	state := func() map[string]any {
		rec := httptest.NewRecorder()
		h.autoImport(rec, httptest.NewRequest(http.MethodGet, "/api/companion-releases/auto-import", nil))
		var got map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &got)
		return got
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- post() }()
	var first *httptest.ResponseRecorder
	select {
	case first = <-answered:
	case <-time.After(10 * time.Second):
		close(slow.open)
		t.Fatal("the request waits for the download")
	}
	if first.Code != http.StatusAccepted || first.Body.String() != `{"success":true,"tag":"companion-v1.0.0","running":true}` {
		t.Errorf("the first import: %d %s", first.Code, first.Body.String())
	}
	<-slow.asked
	if got := state(); got["importing"] != true {
		t.Errorf("the state while the import runs: %v", got)
	}
	second := post()
	if second.Code != http.StatusConflict ||
		second.Body.String() != `{"success":false,"error":"An import of the Companion release is already running. Try again when it has ended.","code":"import_running"}` {
		t.Errorf("a second import while one runs: %d %s", second.Code, second.Body.String())
	}
	close(slow.open)
	var got map[string]any
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if got = state(); got["importing"] == false {
			break
		}
	}
	if got["importing"] != false || got["last_result"] != "imported" || got["last_import"] != "companion-v1.0.0" || got["last_error"] != nil {
		t.Errorf("the state after the import: %v", got)
	}
	if cached := h.releases.ListCached(); len(cached) != 1 || cached[0].Tag != "companion-v1.0.0" {
		t.Errorf("the cache after the import: %+v", cached)
	}
	var n int
	if err := db.QueryRow(context.Background(), "SELECT COUNT(*) FROM audit_log WHERE action = 'generic_agent_release_imported'").Scan(&n); err != nil || n != 1 {
		t.Errorf("%d audit entries of the import (%v)", n, err)
	}
}
