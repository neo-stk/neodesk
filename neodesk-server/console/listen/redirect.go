package listen

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/poweredby"
)

// Redirect is the plain port of a console in HTTPS mode: every request,
// whatever its method, is answered 307 to https://<host>:<httpsPort>
// (the port left out when it is 443) and the request target when that is
// a path (redirectOrigin and samePath). host is the one RedirectHost chose when
// the listener was made, unless the request was sent to this machine
// itself (ownHost): then the browser stays on the address it used, such
// as the LAN address or localhost of a server whose public host only
// works from outside. Any other Host header never reaches the answer.
// The answer is res.redirect(307) of a bare Express app without its
// X-Powered-By: Cache-Control: no-store, a short body in the type the
// Accept header prefers. CONNECT is closed without an answer.
func Redirect(host string, httpsPort int) http.Handler {
	origin := redirectOrigin(host, httpsPort)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Served(r)
		if r.Method == http.MethodConnect {
			closeUnanswered(w)
			return
		}
		if nonASCII(r.RequestURI) || r.ProtoMajor != 1 {
			badRequest(w)
			return
		}
		to := origin
		if own, ok := ownHost(r); ok {
			to = redirectOrigin(own, httpsPort)
		}
		location := httpx.EncodeURL(to + samePath(r.RequestURI))
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Location", location)
		httpx.AddVary(h, "Accept")
		body := ""
		switch httpx.Accepts(r, "text/plain", "text/html") {
		case "text/plain":
			h.Set("Content-Type", "text/plain; charset=utf-8")
			body = "Temporary Redirect. Redirecting to " + location
		case "text/html":
			h.Set("Content-Type", "text/html; charset=utf-8")
			body = "<p>Temporary Redirect. Redirecting to " + httpx.EscapeHTML(location) + "</p>"
		}
		h.Set("Content-Length", strconv.Itoa(len(body)))
		w.WriteHeader(http.StatusTemporaryRedirect)
		if r.Method != http.MethodHead {
			_, _ = io.WriteString(w, body)
		}
	})
}

// ownHost is the host of the request's Host header when it names the
// address the connection came in on: that IP address itself, or
// "localhost" on a loopback connection. Every other host, a name above
// all, is false: a Host header is the client's to write, and the address
// the connection reached is the one thing it cannot make up, so the
// redirect never leaves this machine.
func ownHost(r *http.Request) (string, bool) {
	local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok || local == nil {
		return "", false
	}
	at, err := netip.ParseAddrPort(local.String())
	if err != nil {
		return "", false
	}
	reached := at.Addr().Unmap().WithZone("")
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.ToLower(stripBrackets(host))
	if host == "localhost" && reached.IsLoopback() {
		return host, true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || addr.Zone() != "" || addr.Unmap() != reached {
		return "", false
	}
	return addr.Unmap().String(), true
}

// PublicHostPage is the plain port of a console in HTTPS mode that has no
// public host (PANEL_PUBLIC_HOST names none) and binds every address: with
// nothing to name the HTTPS address, every request gets a short page that
// says to open the console with https:// and asks the administrator to
// set PANEL_PUBLIC_HOST, instead of a redirect to a host the console would
// have to guess. The page is plain HTML in English, with no script and
// nothing of the request in it. A server in custom branding mode ends it
// with the "Powered by NeoDesk" line; the page's policy allows no image. CONNECT is closed without an answer, and
// a target the redirect refuses is refused the same way.
func PublicHostPage(httpsPort int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		shown, _ := poweredby.Shown()
		page := publicHostPage(httpsPort, shown)
		Served(r)
		if r.Method == http.MethodConnect {
			closeUnanswered(w)
			return
		}
		if nonASCII(r.RequestURI) || r.ProtoMajor != 1 {
			badRequest(w)
			return
		}
		h := w.Header()
		h.Set("Cache-Control", "no-store")
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", "default-src 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Length", strconv.Itoa(len(page)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = io.WriteString(w, page)
		}
	})
}

// publicHostPage is the page of PublicHostPage. poweredBy is the server's
// answer to whether its pages carry the badge.
func publicHostPage(httpsPort int, poweredBy bool) string {
	open := "Open it with https:// at the address you use for this server."
	if httpsPort > 0 && httpsPort != 443 {
		open = "Open it with https:// and port " + strconv.Itoa(httpsPort) + " at the address you use for this server."
	}
	return `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>NeoDesk: use HTTPS</title>
</head>
<body>
<h1>This console uses HTTPS</h1>
<p>` + open + `</p>
<p>Administrators: set PANEL_PUBLIC_HOST to the host name or address of this console and restart it. This port then sends browsers to HTTPS.</p>
` + poweredby.TextHTML(poweredBy, "") + `
</body>
</html>
`
}

// PublicHostWarning is the start log's warning for a console in HTTPS mode
// whose plain port answers PublicHostPage: configured is the value of
// PANEL_PUBLIC_HOST, which names no host. It is "" when configured names
// one.
func PublicHostWarning(configured string, plainPort int) string {
	if _, ok := normalizeConfiguredHost(configured); ok {
		return ""
	}
	what := "is not set"
	if httpx.TrimJS(configured) != "" {
		what = fmt.Sprintf("%q names no host (write the host name or address alone, without a port or path)", configured)
	}
	return fmt.Sprintf("HTTPS is on and PANEL_PUBLIC_HOST %s: the plain HTTP port %d answers a page that asks to set it instead of redirecting to HTTPS", what, plainPort)
}

// nonASCII reports a request target with a byte above 0x7f, which Node's
// HTTP parser refused with 400.
func nonASCII(target string) bool {
	return strings.IndexFunc(target, func(r rune) bool { return r >= utf8.RuneSelf }) >= 0
}

// badRequest is the 400 Node's HTTP parser answered a request it could
// not read with.
func badRequest(w http.ResponseWriter) {
	w.Header().Set("Connection", "close")
	w.WriteHeader(http.StatusBadRequest)
}
