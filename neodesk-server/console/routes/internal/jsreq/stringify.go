package jsreq

import (
	"math"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"
)

// Stringify is JSON.stringify(v) for a value from Body or goapi.Parse: no
// white space, the keys of an object in JavaScript's order, numbers in
// their shortest form, and only the characters escaped that JSON requires.
// A number that is not finite is written as null.
func Stringify(v any) string {
	var b strings.Builder
	stringify(&b, v)
	return b.String()
}

func stringify(b *strings.Builder, v any) {
	switch t := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if t {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			b.WriteString("null")
			return
		}
		b.WriteString(httpx.JSNumberString(t))
	case string:
		jsjson.WriteQuoted(b, t)
	case []any:
		b.WriteByte('[')
		for i, el := range t {
			if i > 0 {
				b.WriteByte(',')
			}
			stringify(b, el)
		}
		b.WriteByte(']')
	case *goapi.Object:
		if t == nil {
			b.WriteString("null")
			return
		}
		b.WriteByte('{')
		for i, key := range t.Keys() {
			if i > 0 {
				b.WriteByte(',')
			}
			jsjson.WriteQuoted(b, key)
			b.WriteByte(':')
			stringify(b, t.Get(key))
		}
		b.WriteByte('}')
	default:
		b.WriteString("null")
	}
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
