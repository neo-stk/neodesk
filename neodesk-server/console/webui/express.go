package webui

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// request is the address of a request as the console's routing reads it.
type request struct {
	original string // path and query as sent, not decoded
	path     string // the path, not decoded
	query    string // what follows the "?"
}

func parseRequest(r *http.Request) request {
	original := httpx.OriginalURL(r)
	target := original
	if !strings.HasPrefix(target, "/") && r.URL != nil {
		target = httpx.Latin1(r.URL.RequestURI())
	}
	if i := strings.IndexByte(target, '#'); i >= 0 {
		target = target[:i]
	}
	path, query, _ := strings.Cut(target, "?")
	if path == "" {
		path = "/"
	}
	return request{original: original, path: path, query: query}
}

// reservedEscape is an escape of a character decodeURI leaves percent-encoded:
// one of ;/?:@&=+$,#
var reservedEscape = regexp.MustCompile(`%(3[ABDFabdf]|2[346BCFbcf]|40)`)

// decodeURI decodes percent escapes as JavaScript's decodeURI does: an
// escape of a reserved character stays as written.
func decodeURI(s string) (string, bool) {
	return httpx.DecodeComponent(reservedEscape.ReplaceAllString(s, "%25$1"))
}

// Extname is the extension of the last name in a slash-separated path, as
// Node's path.extname gives it: from the last dot to the end, and nothing
// when the name starts with that dot.
func Extname(path string) string {
	startDot, startPart, end := -1, 0, -1
	matchedSlash := true
	preDotState := 0
	for i := len(path) - 1; i >= 0; i-- {
		c := path[i]
		if c == '/' {
			if !matchedSlash {
				startPart = i + 1
				break
			}
			continue
		}
		if end == -1 {
			matchedSlash = false
			end = i + 1
		}
		if c == '.' {
			if startDot == -1 {
				startDot = i
			} else if preDotState != 1 {
				preDotState = 1
			}
		} else if startDot != -1 {
			preDotState = -1
		}
	}
	if startDot == -1 || end == -1 || preDotState == 0 ||
		(preDotState == 1 && startDot == end-1 && startDot == startPart+1) {
		return ""
	}
	return path[startDot:end]
}

// jsSpaceChars is what JavaScript's \s matches, for use inside a character
// class; jsSpace is that class.
const (
	jsSpaceChars = `\t\n\v\f\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}`
	jsSpace      = `[` + jsSpaceChars + `]`
)

func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if x >= 'A' && x <= 'Z' {
			x += 'a' - 'A'
		}
		if y >= 'A' && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// hasPrefixFold reports whether s starts with an ASCII prefix in any
// letter case.
func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && asciiEqualFold(s[:len(prefix)], prefix)
}
