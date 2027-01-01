package netmonitor

import (
	"math"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// Number is a number as the JavaScript console held it: a float64 that can
// also be NaN or infinite. Timeouts, ports and intervals reach the checks
// as such numbers, because they come from parseInt of whatever the client
// sent.
type Number float64

// NaN is the number parseInt gives for text without digits.
func NaN() Number { return Number(math.NaN()) }

// IsNaN reports whether n is NaN.
func (n Number) IsNaN() bool { return math.IsNaN(float64(n)) }

// Truthy is !!n: false for 0 and NaN.
func (n Number) Truthy() bool { return n != 0 && !n.IsNaN() }

// Or is n || fallback.
func (n Number) Or(fallback Number) Number {
	if n.Truthy() {
		return n
	}
	return fallback
}

// String is String(n).
func (n Number) String() string {
	f := float64(n)
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	}
	return httpx.JSNumberString(f)
}

// MarshalJSON writes the number as JSON.stringify does: null for NaN and
// the infinities.
func (n Number) MarshalJSON() ([]byte, error) {
	f := float64(n)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return []byte("null"), nil
	}
	return []byte(httpx.JSNumberString(f)), nil
}

// isInteger is Number.isInteger(n).
func (n Number) isInteger() bool {
	f := float64(n)
	return !math.IsNaN(f) && !math.IsInf(f, 0) && f == math.Trunc(f)
}

// inspect is util.inspect(n): String(n), and "-0" for the negative zero.
func (n Number) inspect() string {
	if f := float64(n); f == 0 && math.Signbit(f) {
		return "-0"
	}
	return n.String()
}

// received is how Node prints the number at the end of a range error:
// like inspect, but a whole number beyond 2^32 gets an underscore before
// every third character from the end of String(n), whatever the
// characters are ("-5_000_000_000", "1e_+23").
func (n Number) received() string {
	if !n.isInteger() || math.Abs(float64(n)) <= 1<<32 {
		return n.inspect()
	}
	text := n.String()
	start := 0
	if text[0] == '-' {
		start = 1
	}
	rest := ""
	i := len(text)
	for ; i >= start+4; i -= 3 {
		rest = "_" + text[i-3:i] + rest
	}
	return text[:i] + rest
}

// ParseInt is parseInt(s, 10): white space, an optional sign, then the
// digits up to the first other character. Text without a digit there is
// NaN.
func ParseInt(s string) Number {
	n, _ := httpx.ParseJSInt(s)
	return Number(n)
}
