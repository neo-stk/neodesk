package httpx

import (
	"net/url"
	"strings"
	"unicode/utf8"
)

// DecodeComponent undoes percent-encoding as JavaScript's decodeURIComponent
// does. It fails on a % without two hex digits, and on escapes that are not
// UTF-8 by themselves. What isn't escaped stays as it is, also bytes that are
// no UTF-8.
func DecodeComponent(s string) (string, bool) {
	if !strings.Contains(s, "%") {
		return s, true
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] != '%' {
			b.WriteByte(s[i])
			i++
			continue
		}
		end := i
		for end < len(s) && s[end] == '%' {
			end += 3
		}
		escaped, err := url.PathUnescape(s[i:min(end, len(s))])
		if err != nil || !utf8.ValidString(escaped) {
			return "", false
		}
		b.WriteString(escaped)
		i = end
	}
	return b.String(), true
}
