package jsjson

import (
	"math"
	"strings"
	"testing"
)

func TestWriteQuoted(t *testing.T) {
	for text, want := range map[string]string{
		"":                       `""`,
		"plain / text":           `"plain / text"`,
		"a\"b\\c\n\t\x01":        `"a\"b\\c\n\t\u0001"`,
		"Büro \u2028 😀\x7f":      "\"Büro \u2028 😀\x7f\"",
		"half \xed\xa0\xbd \xff": "\"half \\ud83d \ufffd\"",
	} {
		var b strings.Builder
		b.WriteString("x")
		WriteQuoted(&b, text)
		if b.String() != "x"+want || string(AppendQuoted([]byte("x"), text)) != "x"+want {
			t.Errorf("%q: %s and %s, want %s", text, b.String(), AppendQuoted([]byte("x"), text), want)
		}
	}
}

func TestWrite(t *testing.T) {
	type pair struct{ key, value any }
	var other func(b *strings.Builder, v any)
	other = func(b *strings.Builder, v any) {
		if p, ok := v.(pair); ok {
			WriteObject(b, []string{"k", "v"}, func(key string) any { return map[string]any{"k": p.key, "v": p.value}[key] }, other)
			return
		}
		b.WriteString("null")
	}
	var b strings.Builder
	Write(&b, []any{nil, true, 1e21, -0.5, math.NaN(), "a\"<", []any{}, pair{"x", pair{2.0, []any{pair{}}}}, struct{}{}}, other)
	if want := `[null,true,1e+21,-0.5,null,"a\"<",[],{"k":"x","v":{"k":2,"v":[{"k":null,"v":null}]}},null]`; b.String() != want {
		t.Errorf("%s, want %s", b.String(), want)
	}
}
