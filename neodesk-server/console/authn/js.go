package authn

import (
	"math"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// The helpers in this file give text the meaning it has in JavaScript,
// where the stored formats and the checks on them were defined: lengths
// count UTF-16 units, white space is JavaScript's, and numbers and hex
// text are read leniently.

func hexValue(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

// lenientHex is Buffer.from(text, 'hex'): it decodes pairs of hex digits
// and stops without an error at the first pair that is not hex. A single
// digit at the end is dropped.
func lenientHex(s string) []byte {
	out := make([]byte, 0, len(s)/2)
	for i := 0; i+1 < len(s); i += 2 {
		hi, ok1 := hexValue(s[i])
		lo, ok2 := hexValue(s[i+1])
		if !ok1 || !ok2 {
			break
		}
		out = append(out, hi<<4|lo)
	}
	return out
}

// isHexRun reports whether s is exactly n hex digits.
func isHexRun(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		if _, ok := hexValue(s[i]); !ok {
			return false
		}
	}
	return true
}

// intOr is "parseInt(text, 10) || fallback": the fallback stands in for
// text that is not a number and for 0.
func intOr(s string, fallback int) int {
	n, ok := httpx.ParseJSInt(s)
	if !ok || n == 0 || math.IsInf(n, 0) {
		return fallback
	}
	if n > math.MaxInt32 {
		return math.MaxInt32
	}
	if n < math.MinInt32 {
		return math.MinInt32
	}
	return int(n)
}

// toWellFormed returns s with every byte that is not UTF-8 replaced by
// U+FFFD, the text JavaScript holds after decoding such bytes.
func toWellFormed(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return string([]rune(s))
}
