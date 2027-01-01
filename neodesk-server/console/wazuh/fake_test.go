package wazuh

import (
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// load reads a recorded answer of testdata/v4.
func load(t *testing.T, name string) recorded {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(recordDir, name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var r recorded
	if err := json.Unmarshal(raw, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// fake is a Wazuh API and indexer in one TLS server that replays the
// recorded answers: routes maps "METHOD /path" to an answer's name, and
// handle, when set, answers first.
type fake struct {
	t      *testing.T
	srv    *httptest.Server
	mu     sync.Mutex
	routes map[string]string
	calls  []string
	bodies map[string][]string
	handle func(w http.ResponseWriter, r *http.Request, body []byte) bool
	// answers replaces a recorded answer of that name for this test
	answers map[string]recorded
}

// recordedRoutes are the answers of a server where the setup ran.
func recordedRoutes() map[string]string {
	return map[string]string{
		"POST /security/user/authenticate": "authenticate",
		"GET /":                            "root",
		"GET /cluster/status":              "cluster_status",
		"GET /cluster/local/info":          "cluster_local_info_disabled",
		"GET /security/users/me/policies":  "me_policies",
		"GET /agents":                      "agents",
		"GET /security/actions":            "actions",
		"GET /_plugins/_security/authinfo": "indexer_authinfo",
		"GET /_cluster/health":             "indexer_health",
		"GET /wazuh-alerts-*,wazuh-alerts-4.x-neodesk-access-check/_search":                             "indexer_search",
		"GET /wazuh-states-vulnerabilities-*,wazuh-states-vulnerabilities-neodesk-access-check/_search": "indexer_search",
		"GET /wazuh-states-inventory-*,wazuh-states-inventory-neodesk-access-check/_search":             "indexer_search",
	}
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, routes: recordedRoutes(), bodies: map[string][]string{}}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	key := r.Method + " " + r.URL.Path
	f.mu.Lock()
	f.calls = append(f.calls, key)
	f.bodies[key] = append(f.bodies[key], string(body))
	handle := f.handle
	name := f.routes[key]
	answer, replaced := f.answers[name]
	f.mu.Unlock()
	if handle != nil && handle(w, r, body) {
		return
	}
	if name == "" {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"title":"Not Found","detail":"no recorded answer for `+key+`"}`)
		return
	}
	if replaced {
		f.reply(w, answer)
		return
	}
	f.reply(w, load(f.t, name))
}

func (f *fake) reply(w http.ResponseWriter, rec recorded) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(rec.Status)
	var s string
	if json.Unmarshal(rec.Body, &s) == nil {
		_, _ = io.WriteString(w, s)
		return
	}
	_, _ = w.Write(rec.Body)
}

// count is how many requests reached key.
func (f *fake) count(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == key {
			n++
		}
	}
	return n
}

func (f *fake) caPEM() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: f.srv.Certificate().Raw}))
}

// testService is a service on a migrated SQLite database whose guard lets
// the fake's loopback address through.
func testService(t *testing.T, db *store.DB) *Service {
	t.Helper()
	if db == nil {
		db = storetest.Migrated(t)
	}
	if err := Ensure(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	box, err := integrations.BoxFromKey([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatal(err)
	}
	guard := &integrations.Guard{AllowLoopback: true}
	return New(Options{DB: db, Box: box, Guard: func() *integrations.Guard { return guard }, Now: time.Now})
}

// connect makes a connection to the fake with users and passwords.
func connect(t *testing.T, s *Service, f *fake) *Connection {
	t.Helper()
	c, err := s.Create(t.Context(), Input{
		Name: new("Fake"), APIURL: new(f.srv.URL), IndexerURL: new(f.srv.URL), CACerts: new(f.caPEM()),
		APIUser: new("neodesk"), APIPassword: new("api-Passw0rd."), IndexerUser: new("neodesk"), IndexerPassword: new("indexer-Passw0rd."),
	}, "test")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func clientOf(t *testing.T, s *Service, c *Connection) *v4 {
	t.Helper()
	cl, err := s.Client(c)
	if err != nil {
		t.Fatal(err)
	}
	return cl.(*v4)
}
