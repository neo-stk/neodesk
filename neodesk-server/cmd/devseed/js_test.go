package main

import (
	"math"
	"testing"
)

// The expected values come from the seed's own functions in Node.

// tenth is 0.1 as a variable, so tenth + 0.2 is computed in float64 and
// not folded exactly at compile time.
var tenth = 0.1

func TestTruthAndEquality(t *testing.T) {
	for _, v := range []any{nil, undefined, false, 0.0, math.NaN(), ""} {
		if truthy(v) {
			t.Errorf("%#v is truthy", v)
		}
	}
	for _, v := range []any{true, 1.0, -1.0, "0", map[string]any{}, []any{}} {
		if !truthy(v) {
			t.Errorf("%#v is falsy", v)
		}
	}
	if strictEqual(1.0, "1") || !strictEqual("a", "a") || strictEqual(nil, undefined) || !strictEqual(undefined, prop(nil, "x")) {
		t.Error("strictEqual does not follow ===")
	}
	if or(0.0, "x") != "x" || or("a", "x") != "a" || and(nil, "x") != nil || and(1.0, "x") != "x" {
		t.Error("|| or && does not return the deciding value")
	}
	if toNumber("42") != 42 || toNumber(" 7 ") != 7 || toNumber("") != 0 || !math.IsNaN(toNumber("12abc")) || toNumber("0x10") != 16 || toNumber(nil) != 0 || !math.IsNaN(toNumber(undefined)) {
		t.Error("toNumber does not follow Number()")
	}
}

func TestNumbersAndJSONAsJavaScriptWritesThem(t *testing.T) {
	for _, c := range []struct {
		in   float64
		want string
	}{
		{1e21, "1e+21"}, {1e-7, "1e-7"}, {123456789012, "123456789012"}, {tenth + 0.2, "0.30000000000000004"},
		{math.Copysign(0, -1), "0"}, {5, "5"},
	} {
		if got := numberString(c.in); got != c.want {
			t.Errorf("numberString(%v) = %s, want %s", c.in, got, c.want)
		}
	}
	for _, c := range []struct{ in, want float64 }{{-2.5, -2}, {2.5, 3}, {0.49999999999999994, 0}, {1.5, 2}} {
		if got := round(c.in); got != c.want {
			t.Errorf("round(%v) = %v, want %v", c.in, got, c.want)
		}
	}
	got := mustStringify(object{{"a", "<&>"}, {"b", undefined}, {"c", []any{undefined, 1.5, 1e21, 1e-7, math.Copysign(0, -1)}}})
	if want := `{"a":"<&>","c":[null,1.5,1e+21,1e-7,0]}`; got != want {
		t.Errorf("stringify: %s, want %s", got, want)
	}
}
