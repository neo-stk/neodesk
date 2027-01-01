package avatars

import (
	"net/netip"
	"net/url"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath"
	"github.com/neodeskapp/neodesk/neodesk-server/console/weburl"
)

// requestURL is a picture address as the value an HTTP request is made
// from. The path and the query go out as they are escaped there.
func requestURL(t *weburl.URL) *url.URL {
	host := hostPort(t)
	query := strings.TrimPrefix(t.Search, "?")
	scheme := strings.TrimSuffix(t.Protocol, ":")
	if strings.HasPrefix(t.Pathname, "//") {
		// An opaque part that starts with two slashes would read as a
		// host. Such a path goes out as it is when it is escaped the way
		// net/url escapes, and as part of the whole address otherwise.
		if plain, err := url.PathUnescape(t.Pathname); err == nil {
			exact := &url.URL{Scheme: scheme, Host: host, Path: plain, RawPath: t.Pathname, RawQuery: query}
			if exact.EscapedPath() == t.Pathname {
				return exact
			}
		}
		return &url.URL{Scheme: scheme, Host: host, Opaque: "//" + host + t.Pathname, RawQuery: query}
	}
	return &url.URL{Scheme: scheme, Host: host, Opaque: t.Pathname, RawQuery: query}
}

func hostPort(t *weburl.URL) string {
	if t.Port != "" {
		return t.Hostname + ":" + t.Port
	}
	return t.Hostname
}

func invalidURL(message string) *Error { return refuse("invalid_url", message) }

// checkURL refuses a picture address the console never fetches: anything
// but http and https, credentials in the address, the names of this
// machine and refused addresses written as literals, private ones too with
// private set. A name is judged again when it has been resolved
// (guardedDial). t and ok are what package weburl read.
func checkURL(t *weburl.URL, ok, private bool) error {
	if !ok {
		return invalidURL("Not a valid URL")
	}
	if t.Protocol != "http:" && t.Protocol != "https:" {
		return invalidURL("Only http and https URLs")
	}
	if t.Username != "" || t.Password != "" {
		return invalidURL("Credentials in the URL are not allowed")
	}
	host := strings.Trim(t.Hostname, "[]")
	if refusedHostnames[host] || strings.HasSuffix(host, ".localhost") {
		return refuse("address_refused", "Host "+host+" is refused")
	}
	if addr, err := netip.ParseAddr(host); err == nil && refusedAddr(addr, private) {
		return refuse("address_refused", "Address "+host+" is refused")
	}
	return nil
}

// addressForLog is what a log line may show of a picture address: its
// scheme, host and path, cut to 200 characters. The query, the fragment
// and credentials are left out, because identity providers put signed
// tokens there. Text that is no http or https address loses what follows
// the first "?" or "#" and what comes before an "@" after "://".
func addressForLog(address string) string {
	if t, ok := weburl.Parse(address); ok && (t.Protocol == "http:" || t.Protocol == "https:") {
		return goapipath.Slice(t.Protocol+"//"+hostPort(t)+t.Pathname, 200)
	}
	if i := strings.IndexAny(address, "?#"); i >= 0 {
		address = address[:i]
	}
	if scheme, rest, ok := strings.Cut(address, "://"); ok {
		authority, _, _ := strings.Cut(rest, "/")
		if i := strings.LastIndexByte(authority, '@'); i >= 0 {
			address = scheme + "://" + rest[i+1:]
		}
	}
	return goapipath.Slice(address, 200)
}
