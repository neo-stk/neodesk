package limits

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// The vectors in testdata are a fixed record of the Node console's own
// limiters (middleware/rateLimiter.js and middleware/wanSecurity.js on
// express-rate-limit 7.5.1), mounted the way server.js mounts them, with a
// clock the recorder moved by hand. "at" is that clock in milliseconds.

type step struct {
	ID      string      `json:"id"`
	At      int64       `json:"at"`
	Method  string      `json:"method"`
	Path    string      `json:"path"`
	Headers [][2]string `json:"headers"`
	Body    *string     `json:"body"`
	Fill    *struct {
		Fill      int `json:"fill"`
		ChunkSize int `json:"chunkSize"`
	} `json:"fill"`
	Answer struct {
		Status  int         `json:"status"`
		Headers [][2]string `json:"headers"`
		Body    string      `json:"body"`
	} `json:"answer"`
	Trace [][]any `json:"trace"`
}

type consoleVectors struct {
	Base      int64 `json:"base"`
	Scenarios []struct {
		Name  string            `json:"name"`
		Env   map[string]string `json:"env"`
		Steps []step            `json:"steps"`
	} `json:"scenarios"`
}

func loadJSON(t testing.TB, name string, v any) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatal(err)
	}
}

// request builds the step's request as a handler sees it behind the
// console's listener: the socket is the local proxy the script used.
func (s step) request() *http.Request {
	r := &http.Request{Method: s.Method, RequestURI: s.Path, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1,
		Header: http.Header{}, Host: "vectors.test", RemoteAddr: "127.0.0.1:40000", Body: http.NoBody}
	if u, err := url.ParseRequestURI(s.Path); err == nil {
		r.URL = u
	} else {
		r.URL = &url.URL{Path: "/"}
	}
	for _, h := range s.Headers {
		r.Header.Add(h[0], h[1])
	}
	var body []byte
	switch {
	case s.Body != nil:
		body, _ = base64.StdEncoding.DecodeString(*s.Body)
	case s.Fill != nil:
		body = bytes.Repeat([]byte("a"), s.Fill.Fill)
	default:
		return r
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	if s.Fill != nil && s.Fill.ChunkSize > 0 {
		r.ContentLength = -1
		r.TransferEncoding = []string{"chunked"}
	} else {
		r.Header.Set("Content-Length", fmt.Sprint(len(body)))
	}
	return r
}

func headersOf(pairs [][2]string, keep func(name string) bool) map[string]string {
	out := map[string]string{}
	for _, h := range pairs {
		name := strings.ToLower(h[0])
		if keep(name) {
			out[name] = h[1]
		}
	}
	return out
}

func recorded(h http.Header, keep func(name string) bool) map[string]string {
	out := map[string]string{}
	for name, values := range h {
		if lower := strings.ToLower(name); keep(lower) {
			out[lower] = strings.Join(values, ", ")
		}
	}
	return out
}

func diff(want, got map[string]string) string {
	var lines []string
	for name, w := range want {
		if g, ok := got[name]; !ok {
			lines = append(lines, "missing "+name+": "+w)
		} else if g != w {
			lines = append(lines, fmt.Sprintf("%s: got %q want %q", name, g, w))
		}
	}
	for name, g := range got {
		if _, ok := want[name]; !ok {
			lines = append(lines, "extra "+name+": "+g)
		}
	}
	sort.Strings(lines)
	return strings.Join(lines, "; ")
}

var loopback, _ = httpx.ParseTrustProxy("loopback")

// testUser is the fake session of the recording app: a header names the
// signed-in user.
func testUser(r *http.Request) string {
	if r.Header.Get("X-Test-No-Session") != "" {
		return ""
	}
	if user := r.Header.Get("X-Test-User"); user != "" {
		return user
	}
	return r.Header.Get("X-Test-User-Obj")
}

var (
	avatarRoute = regexp.MustCompile(`^/api/users/[^/]+/avatar$`)
	fileRoute   = regexp.MustCompile(`^/api/files/[^/]+$`)
	remoteRoute = regexp.MustCompile(`^/remote/[^/]+$`)
)

// sampleRoutes are the routes of the recording app with the limiters the
// console's route files put on them.
func sampleRoutes(set *Set) http.Handler {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteJSON(w, r, http.StatusOK, struct {
			OK bool `json:"ok"`
		}{true})
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := strings.ToLower(httpx.RawPath(r))
		if len(route) > 1 {
			route = strings.TrimSuffix(route, "/")
		}
		get := r.Method == http.MethodGet || r.Method == http.MethodHead
		post := r.Method == http.MethodPost
		var limiter *Limiter
		switch {
		case post && (route == "/api/auth/login" || route == "/api/auth/totp/verify"):
			limiter = set.Login
		case post && (route == "/api/auth/password" || route == "/api/users"):
			limiter = set.PasswordChange
		case get && (route == "/api/users/avatars" || avatarRoute.MatchString(route)):
			limiter = set.PanelRead
		case get && remoteRoute.MatchString(route):
			limiter = set.ViewerPage
		case post && route == "/api/files/upload":
			limiter = set.Upload
		case get && fileRoute.MatchString(route):
			limiter = set.FileAccess
		case get && route == "/api/logs/recent":
			limiter = set.API
		case post && route == "/api/nd/register":
			limiter = set.Register
		}
		if limiter != nil {
			limiter.Middleware(ok).ServeHTTP(w, r)
			return
		}
		ok.ServeHTTP(w, r)
	})
}

func limitHeader(name string) bool {
	return strings.HasPrefix(name, "ratelimit") || name == "retry-after" || name == "content-type" || name == "content-length" || name == "etag"
}

// intendedCounts are the recorded steps the console counts otherwise than
// Node on purpose, by scenario and step: the status and the limiters that
// count the request with their counts. The headers and the body follow
// from them.
var intendedCounts = map[string]struct {
	status int
	trace  string
}{
	// Each limiter counts a request once, PanelRead counts only reads, and
	// /api/logs/recent is no poll path, so API counts it (BUGS S16)
	"small: poll paths/s6-37":          {200, "[[apiLimiter 1 5 passed]]"},
	"small: poll paths/s6-38":          {200, "[[apiLimiter 2 5 passed]]"},
	"small: settings read paths/s7-8":  {200, "[[panelReadLimiter 1 6 passed]]"},
	"small: settings read paths/s7-9":  {200, "[[panelReadLimiter 2 6 passed]]"},
	"small: settings read paths/s7-10": {200, "[[panelReadLimiter 3 6 passed]]"},
	"small: settings read paths/s7-11": {200, "[[panelReadLimiter 4 6 passed]]"},
	"small: settings read paths/s7-12": {200, "[[panelReadLimiter 1 6 passed]]"},
	"small: settings read paths/s7-13": {200, "[[panelReadLimiter 2 6 passed]]"},
	"small: settings read paths/s7-14": {200, "[[panelReadLimiter 3 6 passed]]"},
	"small: settings read paths/s7-15": {200, "[[panelReadLimiter 4 6 passed]]"},
	"small: settings read paths/s7-16": {200, "[[panelReadLimiter 1 6 passed]]"},
	"small: settings read paths/s7-17": {200, "[[panelReadLimiter 2 6 passed]]"},
	"small: settings read paths/s7-18": {200, "[[panelReadLimiter 3 6 passed] [apiLimiter 1 5 passed]]"},
	"small: settings read paths/s7-19": {200, "[[panelReadLimiter 4 6 passed] [apiLimiter 2 5 passed]]"},
	"small: settings read paths/s7-30": {200, "[[apiLimiter 1 5 passed]]"},
	"small: settings read paths/s7-31": {200, "[[apiLimiter 2 5 passed]]"},
	"small: settings read paths/s7-32": {200, "[[apiLimiter 3 5 passed]]"},
	"small: settings read paths/s7-33": {200, "[[apiLimiter 4 5 passed]]"},
	"small: settings read paths/s7-34": {200, "[[apiLimiter 1 5 passed]]"},
	"small: settings read paths/s7-35": {200, "[[apiLimiter 2 5 passed]]"},
	"small: settings read paths/s7-36": {200, "[[apiLimiter 3 5 passed]]"},
	// Widget counts everything below /api/dashboard, whose reads API
	// skips, and /api//devices is no poll path, so API counts it (BUGS M3)
	"small: poll paths/s6-19": {200, "[[widgetLimiter 1 4 passed]]"},
	"small: poll paths/s6-20": {200, "[[widgetLimiter 2 4 passed]]"},
	"small: poll paths/s6-21": {200, "[[widgetLimiter 3 4 passed]]"},
	"small: poll paths/s6-22": {200, "[[widgetLimiter 4 4 passed] [apiLimiter 1 5 passed]]"},
	"small: poll paths/s6-23": {429, "[[widgetLimiter 5 4 refused]]"},
	"small: poll paths/s6-44": {200, "[[apiLimiter 2 5 passed]]"},
	// The password change budget belongs to the signed-in account, not to
	// the address (BUGS C4)
	"defaults: password change limit, five minutes/s1-4": {200, "[[widgetLimiter 1 600 passed] [apiLimiter 5 100 passed] [passwordChangeLimiter 1 3 passed]]"},
	"defaults: password change limit, five minutes/s1-5": {429, "[[apiLimiter 1 100 passed] [passwordChangeLimiter 5 3 refused]]"},
}

func TestConsoleLimitersAgainstNode(t *testing.T) {
	var file consoleVectors
	loadJSON(t, "console.json", &file)
	total, intended := 0, 0
	for _, scenario := range file.Scenarios {
		now := file.Base
		var trace [][]any
		set := NewSet(Options{
			ClientIP: loopback.ClientIP,
			UserKey:  testUser,
			Getenv:   func(name string) string { return scenario.Env[name] },
			Now:      func() time.Time { return time.UnixMilli(now) },
		})
		for _, l := range set.All() {
			l.counted = func(_ *http.Request, name string, hits, limit int64, refused bool) {
				outcome := "passed"
				if refused {
					outcome = "refused"
				}
				trace = append(trace, []any{name, float64(hits), float64(limit), outcome})
			}
		}
		handler := set.AppLevel()(sampleRoutes(set))
		for _, s := range scenario.Steps {
			total++
			now = file.Base + s.At
			trace = nil
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, s.request())
			name := fmt.Sprintf("%s: %s at %d %s %s", scenario.Name, s.ID, s.At, s.Method, s.Path)

			if want, ok := intendedCounts[scenario.Name+"/"+s.ID]; ok {
				intended++
				if rec.Code != want.status || fmt.Sprint(trace) != want.trace {
					t.Errorf("%s: status %d, counted %v; want %d, %s (Node: %d, %v)", name, rec.Code, trace, want.status, want.trace, s.Answer.Status, s.Trace)
				}
				continue
			}
			if rec.Code != s.Answer.Status {
				t.Errorf("%s: status %d, want %d", name, rec.Code, s.Answer.Status)
			}
			if d := diff(headersOf(s.Answer.Headers, limitHeader), recorded(rec.Header(), limitHeader)); d != "" {
				t.Errorf("%s: headers: %s", name, d)
			}
			wantBody, _ := base64.StdEncoding.DecodeString(s.Answer.Body)
			if s.Method != http.MethodHead && rec.Body.String() != string(wantBody) {
				t.Errorf("%s: body %q, want %q", name, rec.Body.String(), wantBody)
			}
			if fmt.Sprint(trace) != fmt.Sprint(s.Trace) {
				t.Errorf("%s: counted %v, want %v", name, trace, s.Trace)
			}
		}
	}
	if total < 900 {
		t.Errorf("%d steps replayed, expected the recorded 1023", total)
	}
	if intended != len(intendedCounts) {
		t.Errorf("%d of the %d intended differences met a recorded step", intended, len(intendedCounts))
	}
}

// intendedWAN are the recorded steps of the client API port that Go
// answers otherwise than Node on purpose, with Go's status: the JSON rule
// reads the media type of a POST in any letter case, and application/json
// elsewhere in the header counts for nothing (BUGS M7); the sign-in poll
// counts against a limiter of its own, so its RateLimit headers differ.
// A device's assign route takes a POST, which the apps send, and no GET.
// A strategy takes the methods its routes serve, DELETE and a PUT of its
// status, where Node's list let GET alone through (#649). Registrations and
// audit records may be larger.
var intendedWAN = map[string]int{
	"wan-35":  http.StatusOK,                   // GET /api/oidc/auth-query
	"wan-63":  http.StatusOK,                   // GET /api/telemetry/key
	"wan-269": http.StatusOK,                   // DELETE /api/strategies/{guid}
	"wan-273": http.StatusMethodNotAllowed,     // GET /api/strategies/{guid}/status
	"wan-275": http.StatusOK,                   // PUT /api/strategies/{guid}/status
	"wan-280": http.StatusMethodNotAllowed,     // GET /api/devices/{guid}/assign
	"wan-281": http.StatusOK,                   // POST /api/devices/{guid}/assign
	"wan-412": http.StatusOK,                   // APPLICATION/JSON
	"wan-414": http.StatusUnsupportedMediaType, // text/plain; x=application/json
	"wan-416": http.StatusUnsupportedMediaType, // application/jsonx
	// Larger than Node took them, see wanBodyLimits
	"wan-459": http.StatusOK, // POST /api/audit/conn
	"wan-460": http.StatusOK,
	"wan-463": http.StatusOK, // POST /api/audit/file
	"wan-464": http.StatusOK,
	"wan-467": http.StatusOK, // POST /api/audit/alarm
	"wan-468": http.StatusOK,
	"wan-495": http.StatusOK, // POST /api/devices/register
	"wan-496": http.StatusOK,
}

type wanVectors struct {
	Base  int64  `json:"base"`
	Steps []step `json:"steps"`
}

func TestClientAPIStackAgainstNode(t *testing.T) {
	var file wanVectors
	loadJSON(t, "wan.json", &file)
	if len(file.Steps) < 600 {
		t.Fatalf("%d steps, expected the recorded 687", len(file.Steps))
	}
	intended := 0
	defer func() {
		if intended != len(intendedWAN) {
			t.Errorf("%d of the %d intended differences met a recorded step", intended, len(intendedWAN))
		}
	}()
	now := file.Base
	stack := WANStack(WANOptions{
		ClientIP: loopback.ClientIP,
		Now:      func() time.Time { return time.UnixMilli(now) },
		Log:      func(bool, string) {},
	})
	handler := stack(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		httpx.WriteJSON(w, r, http.StatusOK, struct {
			Reached bool   `json:"reached"`
			Method  string `json:"method"`
			Path    string `json:"path"`
			Bytes   int    `json:"bytes"`
		}{true, r.Method, httpx.RawPath(r), len(body)})
	}))
	keep := func(name string) bool {
		switch name {
		case "date", "connection", "keep-alive", "transfer-encoding":
			return false
		}
		return true
	}
	for _, s := range file.Steps {
		now = file.Base + s.At
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, s.request())
		name := fmt.Sprintf("%s at %d %s %s", s.ID, s.At, s.Method, s.Path)
		if want, ok := intendedWAN[s.ID]; ok {
			intended++
			if rec.Code != want {
				t.Errorf("%s: status %d, want %d (Node %d)", name, rec.Code, want, s.Answer.Status)
			}
			continue
		}
		if rec.Code != s.Answer.Status {
			t.Errorf("%s: status %d, want %d", name, rec.Code, s.Answer.Status)
			continue
		}
		wantBody, _ := base64.StdEncoding.DecodeString(s.Answer.Body)
		if s.Method != http.MethodHead && rec.Body.String() != string(wantBody) {
			t.Errorf("%s: body %q, want %q", name, rec.Body.String(), wantBody)
		}
		want, got := headersOf(s.Answer.Headers, keep), recorded(rec.Header(), keep)
		if len(wantBody) == 0 {
			// An answer without a body: the length header is the server's
			delete(want, "content-length")
			delete(got, "content-length")
		}
		if d := diff(want, got); d != "" {
			t.Errorf("%s: headers: %s", name, d)
		}
	}
}
