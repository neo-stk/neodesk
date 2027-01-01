package httpx

import "unicode/utf8"

// CutBytes is s cut to at most n bytes, at the start of a character. The
// bytes it keeps are not touched.
func CutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
