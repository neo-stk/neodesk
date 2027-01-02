package jsjson

import (
	"reflect"
	"strings"
	"testing"
)

// pairs is an object as the keys and values it was given.
type pairs struct {
	set  []any
	done bool
}

func (p *pairs) Set(key string, value any) { p.set = append(p.set, key, value) }

func TestReader(t *testing.T) {
	r := Reader{Depth: 3, New: func() Members { return &pairs{} }, Done: func(o Members) { o.(*pairs).done = true }}
	got, err := r.Read(" {\"a\": [1, -2.5e1, 1e999], \"\\ud83d\": {}, \"a\": \"\\u00e9\\ud83d\\ude00\"}\n")
	list := got.(*pairs).set[1].([]any)
	want := &pairs{done: true, set: []any{"a", list, "\xed\xa0\xbd", &pairs{}, "a", "é😀"}}
	if err != nil || !reflect.DeepEqual(got, want) || len(list) != 3 || list[1] != -25.0 {
		t.Errorf("read %#v %v", got, err)
	}
	for text, message := range map[string]string{
		"":                            "Unexpected end of JSON input",
		"{\r\n \"a\": 1,\n  b: 2}":    "Expected double-quoted property name in JSON at position 14 (line 3 column 3)",
		`["😀" 1]`:                     "Expected ',' or ']' after array element in JSON at position 6 (line 1 column 7)",
		`[1, 2, 3, 4, x, 5, 6, 7, 8]`: `Unexpected token 'x', ..." 2, 3, 4, x, 5, 6, 7"... is not valid JSON`,
		"undefined":                   `"undefined" is not valid JSON`,
		"[1] 2":                       "Unexpected non-whitespace character after JSON at position 4 (line 1 column 5)",
		`[[[[1]]]]`:                   "Maximum call stack size exceeded",
	} {
		_, err := r.Read(text)
		if err == nil || err.Message != message || err.TooDeep != strings.HasPrefix(text, "[[[[") {
			t.Errorf("%q: %+v, want %q", text, err, message)
		}
	}
	if _, err := r.Read(`[[[1]]]`); err != nil {
		t.Errorf("at the limit: %v", err)
	}
}
