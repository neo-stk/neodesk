package console

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// TestClientAPIPathOnTheConsolePort: the console's port hands a request
// under /client-api to the client API with the prefix cut off, so one
// host name in front of the console carries the client API too. Paths
// without the prefix stay the console's.
func TestClientAPIPathOnTheConsolePort(t *testing.T) {
	seen := make(chan string, 4)
	w := newWorld(t, setup{
		listener: http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			seen <- r.Method + " " + r.URL.RequestURI()
			rw.WriteHeader(http.StatusTeapot)
		}),
		configure: func(cfg *config.Config) {
			cfg.APIEnabled, cfg.ClientAPIProxy, cfg.APIHost = true, true, "127.0.0.1:1"
		},
	})
	reached := func() string {
		select {
		case got := <-seen:
			return got
		default:
			return ""
		}
	}

	for _, c := range []struct{ method, target, want string }{
		{http.MethodGet, "/client-api/api/health?probe=1", "GET /api/health?probe=1"},
		{http.MethodGet, "/client-api/api/peer-key/ABC123", "GET /api/peer-key/ABC123"},
	} {
		rec := httptest.NewRecorder()
		w.s.ServeHTTP(rec, httptest.NewRequest(c.method, c.target, nil))
		if got := reached(); got != c.want {
			t.Errorf("%s %s reached the API as %q, want %q", c.method, c.target, got, c.want)
		}
		if rec.Code != http.StatusTeapot {
			t.Errorf("%s %s answered %d, want the API's 418", c.method, c.target, rec.Code)
		}
	}

	// The client API's path list still applies under the prefix
	rec := httptest.NewRecorder()
	w.s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/client-api/api/settings", nil))
	if got := reached(); got != "" || rec.Code != http.StatusNotFound {
		t.Errorf("a path off the client API's list: %d, reached the API as %q", rec.Code, got)
	}

	for _, target := range []string{"/api/health", "/client-apix/api/health", "/client-api"} {
		w.s.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, target, nil))
		if got := reached(); got != "" {
			t.Errorf("%s reached the client API as %q", target, got)
		}
	}
}

// Behind a proxy that TRUST_PROXY names by a hop count alone, the client's
// address under /client-api is the one the proxy forwards, as for the
// console's pages. The client API's port is open to everybody, so there it
// is the connection's.
func TestClientAddressAtTheClientAPI(t *testing.T) {
	var seen string
	trust, err := httpx.ParseTrustProxy("1")
	if err != nil {
		t.Fatal(err)
	}
	w := newWorld(t, setup{
		listener: http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = httpx.SocketIP(r) }),
		configure: func(cfg *config.Config) {
			cfg.APIEnabled, cfg.ClientAPIProxy, cfg.APIHost, cfg.TrustProxy = true, true, "127.0.0.1:1", trust
		},
	})
	for _, c := range []struct {
		name, target string
		handler      http.Handler
		want         string
	}{
		{"the console's port", "/client-api/api/health", w.s, "192.0.2.1"},
		{"the client API's port", "/api/health", w.s.ClientAPIHandler(), "203.0.113.9"},
	} {
		seen = ""
		r := httptest.NewRequest(http.MethodGet, c.target, nil)
		r.RemoteAddr = "203.0.113.9:40000"
		r.Header.Set("X-Forwarded-For", "192.0.2.1")
		c.handler.ServeHTTP(httptest.NewRecorder(), r)
		if seen != c.want {
			t.Errorf("%s: the client is %q, want %q", c.name, seen, c.want)
		}
	}

	// The limits count by the same address
	port, status := w.s.ClientAPIHandler(), 0
	for i := range w.s.Deps().Limits.Register.Max() + 1 {
		r := httptest.NewRequest(http.MethodPost, "/api/nd/register-request", strings.NewReader(fmt.Sprintf(`{"device_id":"limit-%d"}`, i)))
		r.Header.Set("Content-Type", "application/json")
		r.RemoteAddr = "203.0.113.9:40000"
		r.Header.Set("X-Forwarded-For", fmt.Sprintf("192.0.2.%d", i+1))
		rec := httptest.NewRecorder()
		port.ServeHTTP(rec, r)
		if status = rec.Code; status != http.StatusOK {
			break
		}
	}
	if status != http.StatusTooManyRequests {
		t.Errorf("one connection past the limit of registrations: %d, want 429", status)
	}
}

// TestClientAPIPathWithoutThePort: as in Docker (API_ENABLED=false), where
// the server's API has the client API port, the path still answers and the
// console opens no port for it.
func TestClientAPIPathWithoutThePort(t *testing.T) {
	seen := make(chan string, 1)
	w := newWorld(t, setup{
		listener:  http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { seen <- r.URL.Path }),
		configure: func(cfg *config.Config) { cfg.APIEnabled, cfg.ClientAPIProxy = false, true },
	})
	w.s.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/client-api/api/login-options", nil))
	select {
	case got := <-seen:
		if got != "/api/login-options" {
			t.Errorf("the request reached the API as %q", got)
		}
	default:
		t.Error("the request did not reach the API")
	}
	if w.s.net.clientAPI != nil {
		t.Error("the console has a client API port with API_ENABLED off")
	}

	// The server hands callers from other computers to this handler, so it
	// has to keep to the client API's path list
	h := w.s.ClientAPIHandler()
	if h == nil {
		t.Fatal("no client API for callers from other computers")
	}
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/login-options", nil))
	if len(seen) != 1 {
		t.Error("a client API request did not reach the API")
	} else {
		<-seen
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/keys", nil))
	if rec.Code != http.StatusNotFound || len(seen) != 0 {
		t.Errorf("GET /api/keys answered %d, want 404 without reaching the API", rec.Code)
	}
}

// clientAPIAddresses are the API addresses of the console besides the
// server's API port: /client-api on its own port, as in Docker without a
// port for it, and the client API port.
func clientAPIAddresses(t *testing.T, check func(t *testing.T, w *world, addr, prefix string)) {
	t.Run("client-api", func(t *testing.T) {
		w, _, _ := computerChatWorld(t, func(c *config.Config) { c.ClientAPIProxy = true })
		check(t, w, strings.TrimPrefix(w.front.URL, "http://"), ClientAPIPath)
	})
	t.Run("port", func(t *testing.T) {
		w, _, _ := computerChatWorld(t, func(c *config.Config) {
			c.APIEnabled, c.ClientAPIProxy, c.ClientAPIHost, c.ClientAPITLS = true, true, "127.0.0.1", "false"
		})
		if err := w.s.startClientAPI(context.Background()); err != nil {
			t.Fatal(err)
		}
		check(t, w, w.s.net.clientAPI.Addr(), "")
	})
}

// TestComputersCallsOnTheClientAPI: an app whose API address is
// https://<host>/client-api, or the client API port, gets there what the
// console answers at its root for a computer: chat, tickets and the
// questions about a caller. Nothing else of the console is there.
func TestComputersCallsOnTheClientAPI(t *testing.T) {
	clientAPIAddresses(t, func(t *testing.T, w *world, addr, prefix string) {
		status := func(method, url string) int {
			req, _ := http.NewRequest(method, url, nil)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			return res.StatusCode
		}
		for _, c := range []struct {
			method, path string
			want         int
		}{
			{"GET", "/api/tickets/nd", 401},
			{"GET", "/api/tickets/nd/12", 401},
			{"GET", "/api/chat/device/files/0123456789abcdef0123456789abcdef", 401},
			{"GET", "/api/chat/device/helper/picture", 401},
			{"GET", "/api/nd/device-policy", 401},
			{"POST", "/api/nd/unattended/caller", 415},
			{"POST", "/api/nd/shell/caller", 415},
			{"POST", "/api/nd/session/caller", 415},
		} {
			if got := status(c.method, "http://"+addr+prefix+c.path); got != c.want {
				t.Errorf("%s %s: %d, want %d", c.method, c.path, got, c.want)
			}
			if got := status(c.method, w.front.URL+c.path); got != c.want {
				t.Errorf("%s %s at the console's root: %d, want %d", c.method, c.path, got, c.want)
			}
		}
		for _, path := range []string{"/api/tickets", "/api/tickets/12", "/api/tickets/attachments/7", "/api/tickets/nd/12/delete",
			"/api/chat/inbox", "/api/chat/files/0123456789abcdef0123456789abcdef", "/api/settings", ClientAPIPath + "/api/tickets/nd"} {
			if got := status("GET", "http://"+addr+prefix+path); got != http.StatusNotFound {
				t.Errorf("%s: %d, want 404", path, got)
			}
		}
		admin := w.agent().signIn("admin")
		for _, path := range []string{"/ws/chat-operator/panel?v=3", "/ws/chat/" + chatDevice + "?token=" + chatDeviceToken} {
			if _, got := dialChat(t, addr, prefix+path, http.Header{"Cookie": {admin.cookieHeader()}, "Origin": {"http://" + addr}}); got != http.StatusNotFound {
				t.Errorf("the socket %s: %d, want 404", path, got)
			}
		}
		if _, got := dialChat(t, addr, prefix+"/ws/chat/"+chatDevice+"?v=3", nil); got != http.StatusForbidden {
			t.Errorf("the chat without a token: %d, want 403", got)
		}
	})
}

// TestTicketsAndChatOnTheClientAPI: a computer opens a ticket with a file
// there and its chat socket works both ways.
func TestTicketsAndChatOnTheClientAPI(t *testing.T) {
	clientAPIAddresses(t, func(t *testing.T, w *world, addr, prefix string) {
		file := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("log line\n", 200_000)))
		req, _ := http.NewRequest("POST", "http://"+addr+prefix+"/api/tickets/nd",
			strings.NewReader(`{"title":"Printer","body":"It stopped","files":[{"name":"log.txt","data_b64":"`+file+`"}]}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+chatDeviceToken)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		var files int
		if err := w.db.QueryRow(context.Background(), `SELECT COUNT(*) FROM ticket_attachments WHERE filename = 'log.txt' AND size_bytes = 1800000`).Scan(&files); err != nil {
			t.Fatal(err)
		}
		if res.StatusCode/100 != 2 || files != 1 {
			t.Errorf("a ticket of %d bytes: %d %s, %d files", len(file), res.StatusCode, body, files)
		}

		computer, status := dialChat(t, addr, prefix+"/ws/chat/"+chatDevice+"?v=3&token="+chatDeviceToken, nil)
		if computer == nil {
			t.Fatalf("the chat socket: %d, want 101", status)
		}
		if !waitText(computer, `"type":"welcome"`, `"v":3`) {
			t.Fatalf("no welcome: %v", computer.Frames())
		}
		if err := computer.Text(`{"type":"send","text":"my printer stopped","client_id":"c1"}`); err != nil {
			t.Fatal(err)
		}
		if !waitText(computer, `"client_id":"c1"`) {
			t.Errorf("the console did not take the message: %v", computer.Frames())
		}
	})
}
