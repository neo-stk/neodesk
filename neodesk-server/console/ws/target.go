package ws

import (
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/weburl"
)

// target is a request target as package weburl reads it. Path is the path
// and Query the query without its "?", both percent-encoded.
type target struct {
	Path  string
	Query string
}

// host stands for the address of the console itself.
var host, _ = weburl.Parse("http://host/")

// parseTarget reads a request target: a path ("/ws/x?y") or an absolute
// http address ("http://host/ws/x"). ok is false for an address that
// can't be read and for one of another scheme.
func parseTarget(raw string) (target, bool) {
	u, ok := host.Resolve(raw)
	if !ok || u.Href == "" {
		return target{}, false
	}
	return target{Path: u.Pathname, Query: strings.TrimPrefix(u.Search, "?")}, true
}

// searchParam is URLSearchParams.get(name) on an encoded query: the
// value of the first pair named name, "+" read as a space, escapes
// decoded and the bytes read as UTF-8 with U+FFFD for what is not. ok is
// false without such a pair (get returned null).
func searchParam(query, name string) (string, bool) {
	for _, pair := range strings.Split(query, "&") {
		if pair == "" {
			continue
		}
		key, value, _ := strings.Cut(pair, "=")
		if formDecode(key) == name {
			return formDecode(value), true
		}
	}
	return "", false
}

// formDecode decodes one name or value of
// application/x-www-form-urlencoded.
func formDecode(s string) string {
	return httpx.DecodeUTF8(weburl.Unescape(strings.ReplaceAll(s, "+", " ")))
}
