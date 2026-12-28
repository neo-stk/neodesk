package console

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// ClientAPIPath is where the console's own port answers the client API
// as well: a request to ClientAPIPath + "/api/login" gets what the client
// API port (API_PORT, 21121) answers to "/api/login", through the same
// path list, limits and routes. The console's pages use /api/ for
// themselves, so a reverse proxy cannot tell the two apart by path; with
// this, one host name in front of the console carries both, and clients
// get "https://<host>/client-api" as their API address.
const ClientAPIPath = "/client-api"

// viaClientAPIPath marks a request that came to ClientAPIPath.
type viaClientAPIPath struct{}

// clientAPITrust says whose word counts for a client's address at the
// client API. Under ClientAPIPath that is the console's rule, whose port
// the reverse proxy stands before. The client API port, and the server's
// API port for outside callers, are open to everybody: there a forwarded
// address counts only from a proxy in TRUSTED_PROXIES, as in deviceapi.go.
func (s *Server) clientAPITrust(r *http.Request) httpx.TrustProxy {
	if via, _ := r.Context().Value(viaClientAPIPath{}).(bool); via {
		return s.cfg.TrustProxy
	}
	port := s.cfg.TrustProxy.OnlyFrom()
	s.clientAPIHint.noteClientAPI(r, s.cfg.TrustProxy, port)
	return port
}

// serveClientAPIPath answers a request under ClientAPIPath as the client
// API port does, the prefix cut from its path. It also does so when the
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
	inner := r.WithContext(context.WithValue(r.Context(), viaClientAPIPath{}, true))
	clean := *r.URL
	clean.Path, clean.RawPath, clean.RawQuery, clean.ForceQuery = u.Path, u.RawPath, u.RawQuery, u.ForceQuery
	inner.URL, inner.RequestURI = &clean, rest
	s.net.pathAPI.Handler().ServeHTTP(w, inner)
	return true
}
