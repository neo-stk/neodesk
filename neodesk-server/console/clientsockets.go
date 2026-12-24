package console

import (
	"net"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ws"
)

// ClientSockets are the WebSocket endpoints of the ID server and the relay
// in this process, as their own ports (21118 and 21119) serve them.
type ClientSockets struct {
	Signal http.Handler
	Relay  http.Handler
}

// serveClientSocket answers the WebSocket connection of a RustDesk client or
// NeoDesk app at the console's address. With "Use WebSocket" on and a host
// name as ID server, they connect to /ws/id and /ws/relay on that name, so a
// proxy that sends every path to the console brings them here. The ID
// server's and the relay's handlers take them, with their own limits, checks
// and the client's real address.
//
// Browsers name their origin with every WebSocket connection, the apps send
// neither an origin nor a cookie. So /ws/relay with one of them stays the
// Viewer's (console/wsrelay), which needs a session.
func (s *Server) serveClientSocket(w http.ResponseWriter, r *http.Request) bool {
	var h http.Handler
	switch r.URL.Path {
	case "/ws/id":
		h = s.clientSockets.Signal
	case "/ws/relay":
		h = s.clientSockets.Relay
	}
	if h == nil || !ws.IsUpgrade(r) || r.URL.RawQuery != "" ||
		len(r.Header.Values("Origin")) > 0 || len(r.Header.Values("Cookie")) > 0 {
		return false
	}
	clientIP := s.apiClientIP
	if clientIP == nil {
		clientIP = httpx.SocketIP
	}
	inner := r.Clone(r.Context())
	// The address is settled here, by the rule for trusted proxies
	for _, header := range []string{"X-Forwarded-For", "X-Real-IP", "Forwarded"} {
		inner.Header.Del(header)
	}
	if _, port, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		inner.RemoteAddr = net.JoinHostPort(clientIP(r), port)
	}
	h.ServeHTTP(w, inner)
	return true
}
