package jsjson

import (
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
