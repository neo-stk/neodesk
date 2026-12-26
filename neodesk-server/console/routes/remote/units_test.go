package remote

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// refusedTokens are the requests of testdata/crashes.json whose guest or
// share token is no text: the Go console refuses them with 400 (MC1), as
// the guest and MeshCentral routes refuse such a token; and a transport
// that is no text, refused with 400 as well (RM13).
var refusedTokens = map[string]string{
	"/api/remote/viewer/dev-1?guest[toString]=1":      `{"error":"Invalid guest token"}`,
	"/api/remote/viewer/dev-1?t[toString]=1":          `{"error":"Invalid guest token"}`,
	"/api/remote/viewer/dev-1?mesh_share[toString]=1": `{"error":"Invalid share token"}`,
	"/api/remote/guest-info?t[toString]=1":            `{"error":"Invalid guest token"}`,
	"/api/remote/guest-info?guest[toString]=1":        `{"error":"Invalid guest token"}`,
	"/api/remote/viewer/dev-1?transport[toString]=1":  `{"success":false,"code":"invalid_query","error":"Invalid transport"}`,
}

// TestRequestsThatEndedNode sends the requests that ended the Node
// process (testdata/crashes.json, recorded from the Node console): a
// query value with a member toString where the route needed text. Every
// one of them is refused with 400 (refusedTokens). The requests Node
// still answered get Node's status.
func TestRequestsThatEndedNode(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "crashes.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Path     string `json:"path"`
		SignedIn bool   `json:"signedIn"`
		Ended    bool   `json:"ended"`
		Status   int    `json:"status"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	w := newWorld(t, storetest.Migrated(t), "1.0.0", false)
	operator := &account{UserID: 5}
	operator.User.ID, operator.User.Username, operator.User.Role = 5, "e2e_operator", "operator"
	ended := 0
	for _, c := range cases {
		v := &vector{Request: request{Method: "GET", Path: c.Path}}
		if c.SignedIn {
			v.Request.Session = operator
		}
		var rec *httptest.ResponseRecorder
		aborted := func() (aborted bool) {
			defer func() {
				if p := recover(); p != nil {
					if err, ok := p.(error); !ok || !errors.Is(err, http.ErrAbortHandler) {
						panic(p)
					}
					aborted = true
				}
			}()
			rec = w.do(v)
			return false
		}()
		refusal, refused := refusedTokens[c.Path]
		switch {
		case c.Ended && refused:
			if aborted || rec.Code != http.StatusBadRequest || strings.TrimSpace(rec.Body.String()) != refusal {
				t.Errorf("%s (signed in %v): aborted %v; want 400 %s", c.Path, c.SignedIn, aborted, refusal)
			}
		case c.Ended:
			t.Errorf("%s (signed in %v) aborted %v; Node ended there and no answer is planned", c.Path, c.SignedIn, aborted)
		case !c.Ended && aborted:
			t.Errorf("%s (signed in %v) dropped the connection; Node answered %d", c.Path, c.SignedIn, c.Status)
		case !c.Ended && rec.Code != c.Status:
			t.Errorf("%s (signed in %v) answered %d, Node %d", c.Path, c.SignedIn, rec.Code, c.Status)
		}
		if c.Ended {
			ended++
		}
	}
	if ended < 8 {
		t.Fatalf("only %d requests ended Node in the recording, want 8", ended)
	}
}

// TestDevMockQueryThatIsNoTextIsRefused: with the dev mock on, a ?mock or
// ?scenario that is no text is refused with 400, where the old route
// ended the process (RM13).
func TestDevMockQueryThatIsNoTextIsRefused(t *testing.T) {
	on := newWorld(t, storetest.Migrated(t), "1.0.0", true)
	operator := &account{UserID: 5}
	operator.User.ID, operator.User.Username, operator.User.Role = 5, "e2e_operator", "operator"
	for path, want := range map[string]string{
		"/api/remote/viewer/dev-1?mock[toString]=1":            `{"success":false,"code":"invalid_query","error":"Invalid mock"}`,
		"/api/remote/viewer/dev-1?mock=1&scenario[toString]=1": `{"success":false,"code":"invalid_query","error":"Invalid scenario"}`,
	} {
		var rec *httptest.ResponseRecorder
		aborted := func() (aborted bool) {
			defer func() {
				if p := recover(); p != nil {
					aborted = true
				}
			}()
			rec = on.do(&vector{Request: request{Method: "GET", Path: path, Session: operator}})
			return false
		}()
		if aborted || rec.Code != http.StatusBadRequest || strings.TrimSpace(rec.Body.String()) != want {
			got := "the connection was dropped"
			if !aborted {
				got = rec.Body.String()
			}
			t.Errorf("%s: %s, want 400 %s", path, got, want)
		}
	}
}

// TestDevMockSwitch checks that the viewer's data may turn the dev mock
// on only when ND_DEV_MOCK_REMOTE is 1 (after trimming), as
// lib/devMockRemote did.
func TestDevMockSwitch(t *testing.T) {
	for _, tc := range []struct {
		env string
		on  bool
	}{{"", false}, {"1", true}, {" 1 ", true}, {"\t1\n", true}, {"0", false}, {"true", false}, {"11", false}, {"yes", false}} {
		d := &kit.Deps{Router: kit.NewRouter(), Config: &config.Config{Getenv: func(key string) string {
			if key == "ND_DEV_MOCK_REMOTE" {
				return tc.env
			}
			return ""
		}}}
		src := defaultSources(d)
		if got := src.mockOn; got != tc.on {
			t.Errorf("ND_DEV_MOCK_REMOTE=%q: mock on %v, want %v", tc.env, got, tc.on)
		}
	}
	if src := defaultSources(&kit.Deps{}); src.mockOn {
		t.Error("without a configuration the mock is on")
	}
}

// TestNoDevMockScript: the dev mock is part of the web app (DECISIONS
// A176), so /dev/mock-remote.js is no route of the group, also with the
// mock on; the request goes on as for any other address.
func TestNoDevMockScript(t *testing.T) {
	for _, mockOn := range []bool{true, false} {
		w := newWorld(t, storetest.Migrated(t), "1.0.0", mockOn)
		rec := w.do(&vector{Request: request{Method: "GET", Path: "/dev/mock-remote.js"}})
		if rec.Code != http.StatusNotFound || rec.Body.String() != "no route" {
			t.Errorf("mock on %v: %d %q, want the request passed on", mockOn, rec.Code, rec.Body.String())
		}
	}
}

// TestWithoutTheRelay answers as the old routes did when the relay module
// could not be loaded: no sessions, 404 for a session, and 500 for a token.
func TestWithoutTheRelay(t *testing.T) {
	w := newWorld(t, storetest.Migrated(t), "1.0.0", false)
	w.deps.Router, w.deps.Early = kit.NewRouter(), kit.NewRouter()
	src := w.sources("1.0.0")
	src.relay = nil
	register(w.deps, src)
	registerAgentToken(w.deps, src)
	w.deps.Router.Get("/__test/signin", signIn(t))
	operator := &account{UserID: 5}
	operator.User.ID, operator.User.Username, operator.User.Role = 5, "e2e_operator", "operator"
	body := "{}"
	for _, c := range []struct {
		v      vector
		status int
		body   string
	}{
		{vector{Request: request{Path: "/api/remote/sessions", Session: operator}}, 200, `{"sessions":[]}`},
		{vector{Request: request{Path: "/api/remote/session/dev-1", Session: operator}}, 404, `{"error":"Remote relay not available"}`},
		{vector{Request: request{Method: "POST", Path: "/api/nd/remote-agent-token", Type: "application/json", Body: &body,
			Headers: map[string]string{"Authorization": "Bearer tok-device-a"}}}, 500, `{"error":"Token issuance failed"}`},
	} {
		rec := w.do(&c.v)
		if rec.Code != c.status || rec.Body.String() != c.body {
			t.Errorf("%s: %d %s, want %d %s", c.v.Request.Path, rec.Code, rec.Body.String(), c.status, c.body)
		}
	}
}

// TestNoComposeFileSwitchesTheMockOn keeps the dev mock out of every
// compose file at the top of the repository: only the local dev setup may
// set ND_DEV_MOCK_REMOTE.
func TestNoComposeFileSwitchesTheMockOn(t *testing.T) {
	root := repoRoot(t)
	files, err := filepath.Glob(filepath.Join(root, "install", "docker-compose*.y*ml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatalf("no compose files in %s", root)
	}
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(text), "ND_DEV_MOCK_REMOTE") {
			t.Errorf("%s switches the dev mock on", filepath.Base(file))
		}
	}
}

// repoRoot is the folder with the compose files: above the test, or the
// worktree in the dev image for a copy of the server folder.
func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if found, _ := filepath.Glob(filepath.Join(dir, "install", "docker-compose*.y*ml")); len(found) > 0 {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "/repo"
		}
		dir = parent
	}
}

// TestGuestCookieWithoutATextIsRefused: a guest cookie that holds no text
// is refused with 400 by the guest page and the viewer, as a query token
// of that kind is.
func TestGuestCookieWithoutATextIsRefused(t *testing.T) {
	w := newWorld(t, storetest.Migrated(t), "1.0.0", false)
	for _, path := range []string{"/api/remote/guest-info", "/api/remote/viewer/dev-1"} {
		v := &vector{Request: request{Method: "GET", Path: path, Headers: map[string]string{"Cookie": `nd.guest=j:{"toString":1}`}}}
		rec := w.do(v)
		if rec.Code != http.StatusBadRequest || strings.TrimSpace(rec.Body.String()) != `{"error":"Invalid guest token"}` {
			t.Errorf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
	}
}

// TestDevMockScenarios: ?scenario= picks a scenario the mock knows, the
// older device that switches its displays one at a time among them;
// another name gets "ok".
func TestDevMockScenarios(t *testing.T) {
	h := &handlers{src: sources{mockOn: true}}
	for query, want := range map[string]string{
		"mock=1&scenario=one-at-a-time": "one-at-a-time",
		"mock=1&scenario=One-At-A-Time": "one-at-a-time",
		// The desktop client 1.5 behaviours of L550, L551 and L556
		"mock=1&scenario=quick-support":         "quick-support",
		"mock=1&scenario=quick-support-decline": "quick-support-decline",
		"mock=1&scenario=quick-support-timeout": "quick-support-timeout",
		"mock=1&scenario=click":                 "click",
		"mock=1&scenario=revoked":               "revoked",
		"mock=1&scenario=dropped":               "dropped",
		"mock=1&scenario=two-at-once":           "ok",
	} {
		r := httptest.NewRequest("GET", "/api/remote/viewer/900100012?"+query, nil)
		got, bad := h.mockFor(r, "900100012")
		if s, ok := got.(mockSettings); bad != "" || !ok || s.Scenario != want {
			t.Errorf("%s: %#v (bad %q), want scenario %q", query, got, bad, want)
		}
	}
}
