package httpx

import (
	"math"
	"strings"
	"testing"
)

// The expected values come from Node.
func TestJavaScriptText(t *testing.T) {
	for in, want := range map[string]string{
		"a": "a", "\t\n   x y\u00a0 \r": "x y", "\u00a0 a \ufeff\u2028": "a", "\u3000\u2003a\u1680\u205f\u202f": "a",
		// No white space in JavaScript: NUL, NEL and the zero width space
		"\x00a": "\x00a", "\u0085a": "\u0085a", "\u200ba": "\u200ba",
	} {
		if got := TrimJS(in); got != want {
			t.Errorf("TrimJS(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]int{"": 0, "a\u00fc": 2, "a\U0001F600\u00e9": 4, "\xff\xfe": 2} {
		if got := JSLength(in); got != want {
			t.Errorf("JSLength(%q) = %d, want %d", in, got, want)
		}
	}
	for in, want := range map[string]string{"": "", "abc": "abc", "aBZ[@\u00c9\u212a": "abz[@\u00c9\u212a", "A\xffB": "a\xffb"} {
		if got := LowerASCII(in); got != want {
			t.Errorf("LowerASCII(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestJavaScriptNumbers(t *testing.T) {
	nan := math.NaN()
	for in, want := range map[string]float64{
		"42": 42, "  -7x": -7, "+3": 3, "\u00a05": 5, "1e5": 1, "0x10": 0, "5,6": 5, "-0": 0,
		"9007199254740993": 9007199254740992, "118446744073709551617": 118446744073709551617, strings.Repeat("7", 400): math.Inf(1),
		"": nan, "x": nan, "+": nan, "- 1": nan, "NaN": nan, "Infinity": nan,
	} {
		got, ok := ParseJSInt(in)
		if ok == math.IsNaN(want) || ok && got != want || !ok && !math.IsNaN(got) {
			t.Errorf("ParseJSInt(%q) = %v, %v, want %v", in, got, ok, want)
		}
	}
	for in, want := range map[string]float64{"5x": 5, "-2": -2, "0": 7, "": 7, "x": 7} {
		if got := ParseJSIntOr(in, 7); got != want {
			t.Errorf("ParseJSIntOr(%q, 7) = %v, want %v", in, got, want)
		}
	}
	for in, want := range map[float64]string{
		0: "0", math.Copysign(0, -1): "0", 1: "1", -17: "-17", 0.1: "0.1", -1.5: "-1.5", 1e-6: "0.000001", 1e-7: "1e-7", 1.5e-10: "1.5e-10",
		123456789012345680000: "123456789012345680000", 1e20: "100000000000000000000", 1e21: "1e+21", -1e21: "-1e+21", 1.5e300: "1.5e+300",
		5e-324: "5e-324", math.MaxFloat64: "1.7976931348623157e+308", math.Inf(1): "Infinity", math.Inf(-1): "-Infinity", nan: "NaN",
	} {
		if got := JSNumberString(in); got != want {
			t.Errorf("JSNumberString(%v) = %q, want %q", in, got, want)
		}
	}
}

func TestParseJSInt64(t *testing.T) {
	for text, want := range map[string]int64{
		" \t\ufeff+42px":                     42,
		"-7.9":                               -7,
		"0x10":                               0,
		"9007199254740991":                   1<<53 - 1,
		"9007199254740992":                   1 << 53,
		"9223372036854775808":                1 << 53,
		"-" + strings.Repeat("9", 400) + "s": -1 << 53,
	} {
		if got, ok := ParseJSInt64(text); !ok || got != want {
			t.Errorf("%.30q: %d %v, want %d", text, got, ok, want)
		}
	}
	for _, text := range []string{"", "px", "+-1", "٣", "- 1"} {
		if got, ok := ParseJSInt64(text); ok || got != 0 {
			t.Errorf("%q: %d %v, want none", text, got, ok)
		}
	}
}

func TestTextCutByJavaScriptLength(t *testing.T) {
	for _, c := range []struct {
		text        string
		n           int
		first, last string
	}{
		{"Büro", 4, "Büro", "Büro"},
		{"Büro", 2, "Bü", "ro"},
		{"Büro", 0, "", ""},
		{"a😀b", 2, "a\ufffd", "\ufffdb"},
		{"a😀b", 3, "a😀", "😀b"},
		{"a\xffb\xffc", 2, "a\ufffd", "\ufffdc"},
		{"a\xff", 2, "a\xff", "a\xff"},
	} {
		if got := JSFirst(c.text, c.n); got != c.first {
			t.Errorf("JSFirst(%q, %d) = %q, want %q", c.text, c.n, got, c.first)
		}
		if got := JSLast(c.text, c.n); got != c.last {
			t.Errorf("JSLast(%q, %d) = %q, want %q", c.text, c.n, got, c.last)
		}
	}
}
