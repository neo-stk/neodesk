package console

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	consoleconfig "github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
)

// serverClientIP is the server's rule for a client's address with
// TRUST_PROXY on and trusted, the proxies TRUSTED_PROXIES names.
func serverClientIP(t *testing.T, trusted string) func(*http.Request) string {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.TrustProxy = true
	if trusted != "" {
		nets, err := config.ParseTrustedProxies(trusted)
		if err != nil {
			t.Fatal(err)
		}
		cfg.TrustedProxies = nets
	}
	return cfg.ClientIP
}

// apiCall is a request as the server's API got it.
type apiCall struct {
	method, target, body, remote string
}

// TestDeviceCallsOnTheConsolePort: an app installed with API=https://<the
// console's host> sends its calls to the console's port. The calls only the
// server's API answers reach it there, without a CSRF token, with their
// body and with the client's address behind a proxy in TRUSTED_PROXIES: enrollment,
// its status, deploy, pairing, the branding, the sealed heartbeat and the
// sealed audit records. The console's own calls stay with the console: a
// plain heartbeat, an audit record that is not sealed, other methods.
func TestDeviceCallsOnTheConsolePort(t *testing.T) {
	seen := make(chan apiCall, 16)
	w := newWorld(t, setup{
		trustProxy: "1",
		listener: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			seen <- apiCall{r.Method, r.URL.RequestURI(), string(body), r.RemoteAddr}
			rw.WriteHeader(http.StatusTeapot)
		}),
		options: func(o *Options) { o.ClientIP = serverClientIP(t, "127.0.0.1") },
	})
	reached := func() *apiCall {
		select {
		case got := <-seen:
			return &got
		default:
			return nil
		}
	}
	const sealed = `{"id":"900100001","uuid":"dXVpZA==","neodesk_envelope":{"v":1,"box":"x"}}`

	for _, c := range []struct {
		method, target, body string
		header               []string
	}{
		{http.MethodPost, "/api/devices/register", `{"device_id":"900100001","uuid":"u","token":"t"}`, nil},
		{http.MethodGet, "/api/devices/register/status?device_id=900100001", "", nil},
		{http.MethodPost, "/api/devices/deploy", `{"id":"900100001"}`, nil},
		{http.MethodPost, "/api/pairing/redeem", `{"code":"123456"}`, nil},
		{http.MethodGet, "/api/branding", "", nil},
		{http.MethodPost, "/api/heartbeat", sealed, nil},
		// with the output of a script
		{http.MethodPost, "/api/heartbeat", `{"id":"900100001","neodesk_envelope":{"v":1,"box":"` + strings.Repeat("x", 300_000) + `"},"uuid":"dXVpZA=="}`, nil},
		{http.MethodPost, "/api/audit/conn", `{"neodesk_envelope":{"v":1}}`, []string{"X-NeoDesk-Envelope", "1", "X-NeoDesk-Device", "900100001"}},
		{http.MethodPost, "/api/audit/alarm", `{"neodesk_envelope":{"v":1}}`, []string{"X-NeoDesk-Envelope", "1"}},
	} {
		header := append([]string{"Content-Type", "application/json", "X-Forwarded-For", "203.0.113.9"}, c.header...)
		got := w.agent().do(c.method, c.target, c.body, header...)
		call := reached()
		if call == nil {
			t.Errorf("%s %s did not reach the API: %d %s", c.method, c.target, got.status, got.body)
			continue
		}
		if got.status != http.StatusTeapot {
			t.Errorf("%s %s answered %d, want the API's 418", c.method, c.target, got.status)
		}
		if call.method != c.method || call.target != c.target || call.body != c.body {
			t.Errorf("%s %s reached the API as %s %s %q", c.method, c.target, call.method, call.target, call.body)
		}
		if call.remote != "203.0.113.9:0" {
			t.Errorf("%s %s reached the API from %q, want the client behind the proxy", c.method, c.target, call.remote)
		}
	}

	for _, c := range []struct {
		method, target, body string
		header               []string
	}{
		{http.MethodPost, "/api/heartbeat", `{"id":"900100001","uuid":"u","cpu":5}`, nil},
		{http.MethodPost, "/api/heartbeat", `{"id":"900100001","neodesk_envelope":null}`, nil},
		{http.MethodPost, "/api/heartbeat", `not json`, nil},
		{http.MethodPost, "/api/heartbeat", `{"id":"900100001","note":"` + strings.Repeat("x", 9000) + `"}`, nil},
		{http.MethodPost, "/api/audit/conn", `{"host_id":"900100001","conn_type":0}`, nil},
		{http.MethodPost, "/api/sysinfo", `{"id":"900100001"}`, []string{"X-NeoDesk-Envelope", "1"}},
		{http.MethodGet, "/api/devices/register", "", nil},
		{http.MethodPost, "/api/devices%2Fregister", `{"device_id":"900100001"}`, nil},
		{http.MethodPost, "/api/branding", `{"company_name":"x"}`, nil},
		{http.MethodGet, "/api/devices", "", nil},
		{http.MethodGet, "/api/health", "", nil},
	} {
		header := append([]string{"Content-Type", "application/json"}, c.header...)
		got := w.agent().do(c.method, c.target, c.body, header...)
		if call := reached(); call != nil {
			t.Errorf("%s %s %s reached the API (%d), want the console to answer it", c.method, c.target, c.body, got.status)
		}
	}

	// The console still answers a plain heartbeat itself
	got := w.agent().do(http.MethodPost, "/api/heartbeat", `{"id":"900100001","uuid":"u"}`, "Content-Type", "application/json")
	if got.status != http.StatusOK || got.json(t)["modified_at"] == nil {
		t.Errorf("plain heartbeat: %d %s, want the console's answer", got.status, got.body)
	}
}

// TestSealedCallsOnTheConsolePort: the requests an app seals and the console
// answers itself reach its routes opened, and the whole answer goes back
// through what sealed it. Pages and other requests pass by it.
func TestSealedCallsOnTheConsolePort(t *testing.T) {
	const content = `{"opened":true}`
	w := goOnly(t, setup{options: func(o *Options) {
		o.Sealed = func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-NeoDesk-Envelope") != "1" {
					next.ServeHTTP(rw, r)
					return
				}
				r.Body = io.NopCloser(strings.NewReader(content))
				r.ContentLength = int64(len(content))
				rec := httptest.NewRecorder()
				next.ServeHTTP(rec, r)
				_, _ = fmt.Fprintf(rw, "sealed %d %s", rec.Code, rec.Body)
			})
		}
	}})
	w.s.Early().Post("/api/echo", func(rw http.ResponseWriter, r *http.Request) {
		kit.JSON(rw, r, http.StatusOK, map[string]any{"opened": middleware.Body(r).Has("opened")})
	})
	sealed := []string{"Content-Type", "application/json", "X-NeoDesk-Envelope", "1"}
	if got := w.agent().do(http.MethodPost, "/api/echo", `{"neodesk_envelope":{}}`, sealed...); got.body != `sealed 200 {"opened":true}` {
		t.Errorf("a sealed call: %d %s", got.status, got.body)
	}
	if got := w.agent().do(http.MethodPost, "/api/echo", `{"neodesk_envelope":{}}`, sealed[:2]...); got.body != `{"opened":false}` {
		t.Errorf("a call that is not sealed: %d %s", got.status, got.body)
	}
	// The console's own checks stay in front of its routes
	if got := w.agent().do(http.MethodGet, "/api/users", "", sealed...); !strings.HasPrefix(got.body, "sealed 401 ") {
		t.Errorf("without a sign-in: %d %s", got.status, got.body)
	}
	if got := w.agent().do(http.MethodGet, "/page/probe", "", sealed...); strings.HasPrefix(got.body, "sealed") {
		t.Errorf("a page was sealed: %s", got.body)
	}
}

// TestEnrollmentOnTheConsolePort: a new computer enrolls through the
// console's port with the server's API on the same database, and reads the
// company's branding there.
func TestEnrollmentOnTheConsolePort(t *testing.T) {
	db := storetest.Migrated(t)
	gdb := storetest.GoServer(t, db)
	cfg := config.DefaultConfig()
	cfg.EnrollmentMode = config.EnrollmentModeOpen
	apiSrv := api.New(cfg, gdb, peer.NewMap(), nil, "test")
	w := newWorld(t, setup{db: db, api: apiSrv.InternalHandler(), listener: apiSrv.ListenerHandler()})

	got := w.agent().do(http.MethodPost, "/api/devices/register",
		`{"device_id":"900100077","uuid":"machine-900100077","hostname":"front-desk","platform":"windows","device_type":"neodesk"}`,
		"Content-Type", "application/json")
	if got.status != http.StatusOK || got.json(t)["status"] != "approved" {
		t.Fatalf("register on the console's port: %d %s", got.status, got.body)
	}
	if p, err := gdb.GetPeer("900100077"); err != nil || p == nil {
		t.Fatalf("the enrolled computer has no peer row: %v %v", p, err)
	}

	got = w.agent().do(http.MethodGet, "/api/branding", "")
	var branding map[string]any
	if err := json.Unmarshal([]byte(got.body), &branding); got.status != http.StatusOK || err != nil {
		t.Fatalf("branding on the console's port: %d %s", got.status, got.body)
	}
	if _, ok := branding["company_name"]; !ok {
		t.Errorf("branding without company_name: %s", got.body)
	}
}

// TestDeviceCallsTrustOnlyTheServersProxies: TRUST_PROXY=1 lets the
// console's pages take X-Forwarded-For from any socket, but the calls the
// console's port hands to the server's API count the client as the API's
// port does, by TRUSTED_PROXIES. A caller that reaches the console's port
// without the proxy and names a new address in X-Forwarded-For for each
// try is still one address: the API sees its socket, and the per-address
// limit stops it after 60 calls a minute.
func TestDeviceCallsTrustOnlyTheServersProxies(t *testing.T) {
	var calls atomic.Int64
	var remote atomic.Value
	w := newWorld(t, setup{
		trustProxy: "1",
		listener: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			remote.Store(r.RemoteAddr)
			rw.WriteHeader(http.StatusTeapot)
		}),
		// The proxy the server trusts is elsewhere; the test's client is not it
		options: func(o *Options) { o.ClientIP = serverClientIP(t, "192.0.2.10") },
	})
	limited := 0
	for i := 0; i < 61; i++ {
		got := w.agent().do(http.MethodPost, "/api/pairing/redeem", `{"code":"123456"}`,
			"Content-Type", "application/json", "X-Forwarded-For", fmt.Sprintf("198.51.100.%d", i+1))
		if got.status == http.StatusTooManyRequests {
			limited++
		}
	}
	if limited != 1 || calls.Load() != 60 {
		t.Errorf("61 calls with a new X-Forwarded-For each: %d reached the API, %d refused, want 60 and 1", calls.Load(), limited)
	}
	if host, _, _ := net.SplitHostPort(remote.Load().(string)); host != "127.0.0.1" {
		t.Errorf("the API saw the client at %q, want the socket's address", remote.Load())
	}
}

// TestSealedCallsAreLimitedBeforeTheyAreOpened: checking a sealed request's
// signature costs work, so the console's port counts requests and bounds their
// size before it, whether they turn out right or not.
func TestSealedCallsAreLimitedBeforeTheyAreOpened(t *testing.T) {
	checked, read := 0, 0
	w := goOnly(t, setup{options: func(o *Options) {
		o.Sealed = func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				checked++
				body, err := io.ReadAll(r.Body)
				if read = len(body); err != nil {
					rw.WriteHeader(http.StatusRequestEntityTooLarge)
					return
				}
				rw.WriteHeader(http.StatusUnauthorized)
			})
		}
	}})
	sealed := []string{"Content-Type", "application/json", "X-NeoDesk-Envelope", "1"}
	send := func(size int) int {
		return w.agent().do(http.MethodPost, "/api/peers", strings.Repeat("x", size), sealed...).status
	}
	// docs/hybrid-encryption.md, Sizes
	if got := send(5462); got != http.StatusUnauthorized || read != 5462 {
		t.Errorf("a request of 5462 bytes: %d, %d read", got, read)
	}
	if got := send(5463); got != http.StatusRequestEntityTooLarge || read > 5462 {
		t.Errorf("a longer one: %d, %d read", got, read)
	}
	last := 0
	for range 650 {
		last = send(1)
	}
	if last != http.StatusTooManyRequests || checked != 600 {
		t.Errorf("652 requests of one address: %d checked, the last answer %d; want 600 and 429", checked, last)
	}
}

// TestSealedReadsCountAsTheirSenders: the general limit of an address, 100 a
// minute, doesn't end the reads of the signed-in people behind it, sealed or
// not.
func TestSealedReadsCountAsTheirSenders(t *testing.T) {
	w := goOnly(t, setup{options: func(o *Options) {
		o.Sealed = func(next http.Handler) http.Handler { return next }
	}})
	a := w.agent()
	a.signIn("admin")
	for i := 1; i <= 250; i++ {
		if got := a.do(http.MethodGet, "/api/probe", "", "X-NeoDesk-Envelope", "1"); got.status != http.StatusOK || got.header.Get("RateLimit-Limit") != "600" {
			t.Fatalf("read %d: %d, limit %s", i, got.status, got.header.Get("RateLimit-Limit"))
		}
	}
}

// TestSealedCallsAndClientSocketsKeepApart: on the console's port an app's
// WebSocket connection goes to the ID server and its sealed calls to what opens
// them, whatever headers the other one has.
func TestSealedCallsAndClientSocketsKeepApart(t *testing.T) {
	answer := func(name string) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(rw, name) })
	}
	w := goOnly(t, setup{options: func(o *Options) {
		o.ClientSockets = ClientSockets{Signal: answer("signal"), Relay: answer("relay")}
		o.Sealed = func(http.Handler) http.Handler { return answer("sealed") }
	}})
	envelope := []string{"X-NeoDesk-Envelope", "1"}
	upgrade := []string{"Connection", "Upgrade", "Upgrade", "websocket"}
	for _, c := range []struct {
		target, want string
		header       []string
	}{
		{"/ws/id", "signal", upgrade},
		{"/ws/id", "signal", append(envelope, upgrade...)},
		{"/ws/relay", "relay", upgrade},
		{"/api/peers", "sealed", envelope},
		{"/api/peers", "sealed", append(envelope, upgrade...)},
	} {
		if got := w.agent().do(http.MethodGet, c.target, "", c.header...); got.body != c.want {
			t.Errorf("%s with %v: %d %s, want %s", c.target, c.header, got.status, got.body, c.want)
		}
	}
}

// The client API port asks for a recording upload's device token before it
// reads the upload, and passes one with a live token on whole.
func TestRecordingUploadOnTheClientPort(t *testing.T) {
	seen := make(chan string, 4)
	db := storetest.Migrated(t)
	storetest.GoServer(t, db)
	w := newWorld(t, setup{
		db:        db,
		configure: func(cfg *consoleconfig.Config) { cfg.APIEnabled, cfg.ClientAPIProxy = true, true },
		listener: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			seen <- string(body)
		}),
	})
	const token = "a-devices-token"
	if _, err := w.db.Exec(context.Background(), `INSERT INTO peers (id) VALUES ('900100001')`); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Exec(context.Background(), `INSERT INTO device_tokens (token_hash, peer_id, status, max_uses, use_count, created_by) VALUES (?, '900100001', 'active', 0, 0, 'system')`,
		authn.HashDeviceToken(token)); err != nil {
		t.Fatal(err)
	}
	send := func(authorization string) (int, int) {
		body := strings.NewReader("part")
		r := httptest.NewRequest(http.MethodPost, "/api/record?type=part", body)
		r.Header.Set("Content-Type", "application/octet-stream")
		r.Header.Set("Content-Length", "4")
		if authorization != "" {
			r.Header.Set("Authorization", authorization)
		}
		rec := httptest.NewRecorder()
		w.s.net.clientAPI.Handler().ServeHTTP(rec, r)
		return rec.Code, 4 - body.Len()
	}
	for _, authorization := range []string{"", "Bearer unknown"} {
		if code, read := send(authorization); code != http.StatusUnauthorized || read != 0 {
			t.Errorf("Authorization %q: %d after %d bytes, want 401 unread", authorization, code, read)
		}
	}
	if code, _ := send("Bearer " + token); code != http.StatusOK {
		t.Fatalf("with the device's token: %d", code)
	}
	if got := <-seen; got != "part" {
		t.Errorf("the API got %q", got)
	}
}
