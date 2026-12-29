package console

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/limits"
	"github.com/neodeskapp/neodesk/neodesk-server/console/listen"
)

// ClientAPIPath is where the console's own port answers the client API
// as well: a request to ClientAPIPath + "/api/login" gets what the client
// API port (API_PORT, 21121) answers to "/api/login", through the same
// path list, limits and routes. The console's pages use /api/ for
// themselves, so a reverse proxy cannot tell the two apart by path; with
// this, one host name in front of the console carries both, and clients
// get "https://<host>/client-api" as their API address.
const ClientAPIPath = httpx.ClientAPIPath

// clientAPITrust says whose word counts for a client's address at the
// client API. Under ClientAPIPath that is the console's rule, whose port
// the reverse proxy stands before. The client API port, and the server's
// API port for outside callers, are open to everybody: there a forwarded
// address counts only from a proxy in TRUSTED_PROXIES, as in deviceapi.go.
func (s *Server) clientAPITrust(r *http.Request) httpx.TrustProxy {
	if httpx.UnderClientAPIPath(r) {
		return s.cfg.TrustProxy
	}
	port := s.cfg.TrustProxy.OnlyFrom()
	s.clientAPIHint.noteClientAPI(r, s.cfg.TrustProxy, port)
	return port
}

// serveClientAPIPath answers a request under ClientAPIPath as the client
// API port does, the prefix cut from its path. A computer's chat and tickets
// it answers as the console's own port does without the prefix, with the
// same address of the client. It also does so when the
// console doesn't listen on that port (API_ENABLED off, as in Docker). It
// does nothing and returns false for any other request, and when there is
// neither that port nor the server's API in this process.
func (s *Server) serveClientAPIPath(w http.ResponseWriter, r *http.Request) bool {
	if s.net.pathAPI == nil {
		return false
	}
	target := r.RequestURI
	if target == "" {
		target = r.URL.RequestURI()
	}
	rest, ok := strings.CutPrefix(target, ClientAPIPath)
	if !ok || !strings.HasPrefix(rest, "/") {
		return false
	}
	u, err := url.ParseRequestURI(rest)
	if err != nil {
		return false
	}
	inner := r.WithContext(httpx.WithClientAPIPath(r.Context()))
	clean := *r.URL
	clean.Path, clean.RawPath, clean.RawQuery, clean.ForceQuery = u.Path, u.RawPath, u.RawQuery, u.ForceQuery
	inner.URL, inner.RequestURI = &clean, rest
	if s.serveDeviceChat(w, inner, nil) {
		return true
	}
	s.net.pathAPI.Handler().ServeHTTP(w, inner)
	return true
}

// DeviceChatHandler is the console for what the server's API port hands to it
// of a computer (api.Server.SetDeviceChat). That port is open to everybody,
// so the client's address and scheme are those clientAPITrust gives.
func (s *Server) DeviceChatHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.ServeHTTP(w, listen.FromClient(r, s.clientAPITrust(r)))
	})
}

// serveDeviceChat answers what the client API's path list doesn't have but
// the server's API port hands to the console: a computer's chat with its
// socket, its tickets and its questions about a caller (api.DeviceChatCall,
// the one list of them). The console's own routes answer, with the device
// token, body limits, rate limits and origin rule they have on the
// console's port. before, when set, runs before they do. It returns false
// for any other request.
func (s *Server) serveDeviceChat(w http.ResponseWriter, r *http.Request, before func()) bool {
	chat, taken := api.DeviceChatCall(r)
	if !chat || limits.WANListed(httpx.RawPath(r)) {
		return false
	}
	if !taken {
		w.WriteHeader(http.StatusNotFound)
		return true
	}
	if before != nil {
		before()
	}
	s.ServeHTTP(w, r)
	return true
}
