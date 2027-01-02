package goapipath

import (
	"math"
	"math/big"
	"strings"
	"unicode/utf16"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// ParseInt is JavaScript's parseInt(text) without a radix: white space in
// front is skipped, a sign is read, "0x" starts a hexadecimal number, and
// the digits up to the first other character are the number. Text without
// a digit there is NaN. A number with more digits than a float64 holds is
// rounded like every JavaScript number, and one beyond its range is
// infinite.
func ParseInt(text string) float64 {
	s := strings.TrimLeftFunc(text, httpx.IsJSSpace)
	negative := strings.HasPrefix(s, "-")
	if negative || strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	if len(s) < 2 || s[0] != '0' || (s[1] != 'x' && s[1] != 'X') {
		value, _ := httpx.ParseJSInt(text)
		return value
	}
	end := 2
	for end < len(s) && httpx.IsHex(s[end]) {
		end++
	}
	whole, ok := new(big.Int).SetString(s[2:end], 16)
	if !ok {
		return math.NaN()
	}
	value, _ := new(big.Float).SetInt(whole).Float64()
	if negative {
		value = -value
	}
	return value
}

// Slice is text.slice(0, n): the first n UTF-16 code units of text. A
// character outside the basic plane counts as two; when the cut falls
// between them, the half that is left becomes U+FFFD, which is what
// such a half turns into when the text goes into a URL or into JSON.
func Slice(text string, n int) string {
	units := utf16.Encode([]rune(text))
	if len(units) <= n {
		return text
	}
	return string(utf16.Decode(units[:n]))
}
