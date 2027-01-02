package httpx

import (
	"math"
	"strconv"
	"strings"
	"unicode/utf8"
)

// The rules JavaScript has for text and numbers, once for every package.
// The console's stored values, settings and requests were written for them,
// and the browser still counts and prints this way.

// IsJSSpace reports the white space and line ends JavaScript's trim removes
// and its \s matches.
func IsJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xA0, 0x1680, 0x2028, 0x2029, 0x202F, 0x205F, 0x3000, 0xFEFF:
		return true
	}
	return r >= 0x2000 && r <= 0x200A
}

// TrimJS is s.trim().
func TrimJS(s string) string { return strings.TrimFunc(s, IsJSSpace) }

// JSLength is s.length: the UTF-16 units of s, with a byte that is no UTF-8
// as one.
func JSLength(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r >= 0x10000 {
			n++
		}
	}
	return n
}

// JSFirst is s.slice(0, n): the first n UTF-16 units of s. A character that
// takes two and has room for one becomes U+FFFD, which is what half of it turns
// into in a URL, in JSON and in a database; in a text that is cut, so does a
// byte that is no UTF-8.
func JSFirst(s string, n int) string {
	units := 0
	for i, r := range s {
		width := 1
		if r >= 0x10000 {
			width = 2
		}
		if units+width > n {
			if units < n {
				return string([]rune(s[:i])) + string(utf8.RuneError)
			}
			return string([]rune(s[:i]))
		}
		units += width
	}
	return s
}

// JSLast is s.slice(-n): the last n UTF-16 units of s, cut like JSFirst.
func JSLast(s string, n int) string {
	units := 0
	for i := len(s); i > 0; {
		r, size := utf8.DecodeLastRuneInString(s[:i])
		width := 1
		if r >= 0x10000 {
			width = 2
		}
		if units+width > n {
			if units < n {
				return string(utf8.RuneError) + string([]rune(s[i:]))
			}
			return string([]rune(s[i:]))
		}
		units += width
		i -= size
	}
	return s
}

// LowerASCII lowers the letters A to Z and leaves every other byte as it is.
func LowerASCII(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			b := []byte(s)
			for j := i; j < len(b); j++ {
				if b[j] >= 'A' && b[j] <= 'Z' {
					b[j] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

// ParseJSInt is parseInt(s, 10): white space, a sign and the digits after
// it, whatever follows them. Without a digit it is NaN and not ok. More
// digits than a double holds round to the nearest one, and past its range
// they are an infinity.
func ParseJSInt(s string) (value float64, ok bool) {
	s = strings.TrimLeftFunc(s, IsJSSpace)
	end := 0
	if s != "" && (s[0] == '+' || s[0] == '-') {
		end = 1
	}
	digits := end
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == digits {
		return math.NaN(), false
	}
	value, _ = strconv.ParseFloat(s[:end], 64)
	return value, true
}

// ParseJSInt64 is ParseJSInt as a whole number of Go. One beyond 2^53, from
// where on a double leaves numbers out, is held there.
func ParseJSInt64(s string) (value int64, ok bool) {
	f, ok := ParseJSInt(s)
	if !ok {
		return 0, false
	}
	return int64(max(-1<<53, min(f, 1<<53))), true
}

// ParseJSIntOr is parseInt(s, 10) || fallback.
func ParseJSIntOr(s string, fallback float64) float64 {
	if value, ok := ParseJSInt(s); ok && value != 0 {
		return value
	}
	return fallback
}

// JSNumberString is String(f): the shortest digits that read back as f,
// plain from a millionth up to 21 digits, with an exponent beyond.
func JSNumberString(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 0):
		if f < 0 {
			return "-Infinity"
		}
		return "Infinity"
	case f == 0:
		return "0"
	}
	if size := math.Abs(f); size >= 1e-6 && size < 1e21 {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	// Go writes an exponent with two digits at least
	mantissa, exponent, _ := strings.Cut(strconv.FormatFloat(f, 'e', -1, 64), "e")
	return mantissa + "e" + exponent[:1] + strings.TrimLeft(exponent[1:], "0")
}
