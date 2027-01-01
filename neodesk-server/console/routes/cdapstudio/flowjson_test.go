package cdapstudio

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestParseDepth(t *testing.T) {
	deep := func(n int) string { return strings.Repeat("[", n) + strings.Repeat("]", n) }
	if _, err := parseJSON(deep(maxDepth)); err != nil {
		t.Errorf("%d levels: %v", maxDepth, err)
	}
	if _, err := parseJSON(deep(maxDepth + 1)); err == nil {
		t.Errorf("%d levels were read", maxDepth+1)
	}
	objects := strings.Repeat(`{"a":`, maxDepth+1) + "1" + strings.Repeat("}", maxDepth+1)
	if _, err := parseJSON(objects); err == nil {
		t.Errorf("%d levels of objects were read", maxDepth+1)
	}
}

// The counted length is the length the export has for the flow.
func TestIndentedLen(t *testing.T) {
	for _, text := range []string{`0`, `"a\"b\u00e9\n"`, `"\\"`, `"{[,:]}"`, `[]`, `{}`, `[1,[2,[3,{}]],{"a":[],"b":{"c":null}}]`, `{"x":{"y":[true,false,1e21,-0.5]}}`,
		`[[[[["€"]]]]]`, `{"a\\\"b":"\ud83d"}`} {
		v, err := parseJSON(text)
		if err != nil {
			t.Fatal(err)
		}
		var alone bytes.Buffer
		if err := json.Indent(&alone, []byte(stringify(v)), "", "  "); err != nil {
			t.Fatal(err)
		}
		if got := indentedLen(stringify(v), 0, 1<<30); got != alone.Len() {
			t.Errorf("%s: counted %d, written %d", text, got, alone.Len())
		}
		whole, err := indented(map[string]any{"flow": v})
		if err != nil {
			t.Fatal(err)
		}
		if got, want := indentedLen(stringify(v), 1, 1<<30), len(whole)-len("{\n  \"flow\": \n}"); got != want {
			t.Errorf("%s one level in: counted %d, written %d", text, got, want)
		}
	}
	// It doesn't go on counting beyond the limit
	if got := indentedLen(strings.Repeat("[", 100000)+strings.Repeat("]", 100000), 0, 5000); got > 6000 {
		t.Errorf("counted %d for a limit of 5000", got)
	}
}
