package jsreq

import (
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/neo-stk/neodesk/neodesk-server/console/goapi"
	"github.com/neo-stk/neodesk/neodesk-server/console/jsjson"
)

// Stringify is JSON.stringify(v) for a value from Body or goapi.Parse: no
// white space, the keys of an object in JavaScript's order, numbers in
// their shortest form, and only the characters escaped that JSON requires.
// A number that is not finite is written as null.
func Stringify(v any) string {
	var b strings.Builder
	WriteJSON(&b, v, nil)
	return b.String()
}

// WriteJSON writes what Stringify returns. other writes a value of a type that
// JSON has none for; nil writes null.
func WriteJSON(b *strings.Builder, v any, other func(b *strings.Builder, v any)) {
	var object func(b *strings.Builder, v any)
	object = func(b *strings.Builder, v any) {
		switch o, ok := v.(*goapi.Object); {
		case ok && o != nil:
			jsjson.WriteObject(b, o.Keys(), o.Get, object)
		case ok || other == nil:
			b.WriteString("null")
		default:
			other(b, v)
		}
	}
	jsjson.Write(b, v, object)
}

// Length is s.length in JavaScript: the number of UTF-16 code units.
func Length(s string) int {
	n := 0
	for _, r := range s {
		if r == utf8.RuneError {
			n++
			continue
		}
		n += utf16.RuneLen(r)
	}
	return n
}
