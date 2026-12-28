package console

import (
	"net/http"
	"sync/atomic"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/logging"
)

// untrustedProxyHint logs once when requests carry X-Forwarded-For or
// X-Forwarded-Proto from a hop TRUST_PROXY does not trust: the console is
// then behind a proxy it ignores, so its cookies are not Secure and the
// activity log shows the proxy's address.
type untrustedProxyHint struct{ logged atomic.Bool }

func (h *untrustedProxyHint) note(r *http.Request, trust httpx.TrustProxy) {
	if h.logged.Load() {
		return
	}
	proto := r.Header.Get("X-Forwarded-Proto")
	if proto == "" && r.Header.Get("X-Forwarded-For") == "" {
		return
	}
	if trust.TrustsSocket(r) || !h.logged.CompareAndSwap(false, true) {
		return
	}
	what := "X-Forwarded-For"
	if proto != "" {
		what = "X-Forwarded-Proto: " + proto
	}
	setting := "TRUST_PROXY does not trust that address"
	fix := "set TRUST_PROXY (for example TRUST_PROXY=1, or the proxy's address)"
	if trust.Enabled() {
		setting = "TRUST_PROXY and TRUSTED_PROXIES do not trust that address"
		fix = "add its address to them"
	}
	logging.Logf("console", "WARN: requests from %s carry %s, but %s: the console's cookies are not Secure and the activity log shows the proxy's address. Behind a reverse proxy, %s", httpx.SocketIP(r), what, setting, fix)
}

// noteClientAPI logs once when requests at the client API's port carry
// X-Forwarded-For and TRUST_PROXY is on, but the address they come from
// is not one that may speak for the client there: behind a reverse proxy
// all apps then count as one.
func (h *untrustedProxyHint) noteClientAPI(r *http.Request, console, port httpx.TrustProxy) {
	if h.logged.Load() || !console.Enabled() || r.Header.Get("X-Forwarded-For") == "" ||
		port.TrustsSocket(r) || !h.logged.CompareAndSwap(false, true) {
		return
	}
	logging.Logf("client-api", "WARN: requests from %s carry X-Forwarded-For, but TRUSTED_PROXIES does not name that address: all apps behind it count as one client. If your own reverse proxy has this address, add it to TRUSTED_PROXIES", httpx.SocketIP(r))
}
