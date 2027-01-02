package goapipath

import (
	"math"
	"math/big"
	"strings"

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
