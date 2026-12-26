package console

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// TestClientSocketsOnTheConsolePort: a client's WebSocket connection to the
// console's address reaches the ID server or the relay with the client's own
// address, and a browser's stays the Viewer's (#1262).
func TestClientSocketsOnTheConsolePort(t *testing.T) {
	endpoint := func(name string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer c.CloseNow()
			host, _, _ := net.SplitHostPort(r.RemoteAddr)
			_ = c.Write(r.Context(), websocket.MessageText, []byte(name+" "+host+" "+r.Header.Get("X-Forwarded-For")))
			_, _, _ = c.Read(r.Context())
		})
	}
	w := newWorld(t, setup{options: func(o *Options) {
		o.ClientSockets = ClientSockets{Signal: endpoint("signal"), Relay: endpoint("relay")}
		o.ClientIP = serverClientIP(t, "127.0.0.1")
	}})
	srv := httptest.NewServer(w.s)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	dial := func(path string, header http.Header) (string, int) {
		t.Helper()
		if header == nil {
			header = http.Header{}
		}
		header.Set("X-Forwarded-For", "192.0.2.7")
		c, res, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+path, &websocket.DialOptions{HTTPHeader: header})
		if err != nil {
			if res == nil {
				t.Fatalf("%s: %v", path, err)
			}
			return "", res.StatusCode
		}
		defer c.CloseNow()
		_, message, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		return string(message), res.StatusCode
	}

	for path, want := range map[string]string{"/ws/id": "signal 192.0.2.7 ", "/ws/relay": "relay 192.0.2.7 "} {
		if got, status := dial(path, nil); got != want {
			t.Errorf("%s reached %q (%d), want %q", path, got, status, want)
		}
	}
	for name, header := range map[string]http.Header{
		"a browser's origin":  {"Origin": {srv.URL}},
		"a session's cookie":  {"Cookie": {"nd.sid=x"}},
		"another site's page": {"Origin": {"https://elsewhere.example"}},
	} {
		if got, status := dial("/ws/relay", header); got != "" || status < 400 {
			t.Errorf("/ws/relay with %s: reached %q, %d", name, got, status)
		}
	}
	res, err := http.Get(srv.URL + "/ws/id")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("/ws/id without an upgrade: %d, want 404", res.StatusCode)
	}
}

// TestTheClientSocketPassesTheSubprotocolOn: the subprotocol an app asks for
// at the console's address reaches the ID server, and its answer the app.
func TestTheClientSocketPassesTheSubprotocolOn(t *testing.T) {
	w := newWorld(t, setup{options: func(o *Options) {
		o.ClientSockets = ClientSockets{Signal: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"neodesk-kx"}}); err == nil {
				c.CloseNow()
			}
		})}
	}})
	srv := httptest.NewServer(w.s)
	defer srv.Close()
	for asked, want := range map[string]string{"neodesk-kx": "neodesk-kx", "": ""} {
		var opts websocket.DialOptions
		if asked != "" {
			opts.Subprotocols = []string{asked}
		}
		c, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http")+"/ws/id", &opts)
		if err != nil {
			t.Fatalf("asked for %q: %v", asked, err)
		}
		if got := c.Subprotocol(); got != want {
			t.Errorf("asked for %q: the answer names %q", asked, got)
		}
		c.CloseNow()
	}
}
