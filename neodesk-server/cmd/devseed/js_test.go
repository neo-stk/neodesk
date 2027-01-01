package main

import (
	"math"
	"testing"
)

// The expected values come from the seed's own functions in Node.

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
}

func TestNumbersAndJSONAsJavaScriptWritesThem(t *testing.T) {
	got := mustStringify(object{{"a", "<&>"}, {"b", undefined}, {"c", []any{undefined, 1.5, 1e21, 1e-7, math.Copysign(0, -1)}}})
	if want := `{"a":"<&>","c":[null,1.5,1e+21,1e-7,0]}`; got != want {
		t.Errorf("stringify: %s, want %s", got, want)
	}
}
