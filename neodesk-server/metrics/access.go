package metrics

import (
	"crypto/subtle"
	"net"
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/clientaddr"
)

// Access is the part of the metrics endpoints' rules that needs no
// account: METRICS_PUBLIC, METRICS_IP_ALLOWLIST and METRICS_TOKEN. The
// server and the console then ask everyone else for an API key or a
// sign-in with metrics.view; a relay node, which has no accounts, refuses
// them.
type Access struct {
	Public    bool     // METRICS_PUBLIC: everyone
	Allowlist []string // METRICS_IP_ALLOWLIST: IPs and CIDRs
	Token     string   // METRICS_TOKEN: "Authorization: Bearer <token>" ("" for none)
}

// Allows reports whether a caller at ip (the client address as the
// endpoint trusts it) with request r passes without an account.
func (a Access) Allows(r *http.Request, ip string) bool {
	if a.Public {
		return true
	}
	if len(a.Allowlist) > 0 && InAllowlist(ip, a.Allowlist) {
		return true
	}
	return a.TokenMatches(r)
}

// TokenMatches reports whether r carries METRICS_TOKEN as its bearer
// token. Without a token set nothing matches.
func (a Access) TokenMatches(r *http.Request) bool {
	if a.Token == "" || r == nil {
		return false
	}
	h := r.Header.Get("Authorization")
	const prefix = "bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return false
	}
	got := strings.TrimSpace(h[len(prefix):])
	return subtle.ConstantTimeCompare([]byte(got), []byte(a.Token)) == 1
}

// InAllowlist reports whether ip matches a literal IP or a CIDR of list.
func InAllowlist(ip string, list []string) bool {
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return false
	}
	for _, entry := range list {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if strings.Contains(entry, "/") {
			if _, n, err := net.ParseCIDR(entry); err == nil && n.Contains(parsed) {
				return true
			}
			continue
		}
		if other := net.ParseIP(entry); other != nil && other.Equal(parsed) {
			return true
		}
	}
	return false
}

// RemoteIP is the address of r's connection, without the port.
func RemoteIP(r *http.Request) string {
	return clientaddr.Host(r.RemoteAddr)
}

// Guard serves h to the callers Access allows and answers everyone else
// 401: the guard of an endpoint without accounts (a relay node).
func (a Access) Guard(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.Allows(r, RemoteIP(r)) {
			h.ServeHTTP(w, r)
			return
		}
		w.Header().Set("WWW-Authenticate", `Bearer realm="metrics"`)
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	})
}
