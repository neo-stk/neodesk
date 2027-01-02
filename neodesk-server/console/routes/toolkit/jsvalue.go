package toolkit

import (
	"math"
	"strings"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
)

// The text tools take text from a JSON body and hand text back, and what
// they answer depends on how JavaScript holds text: as UTF-16 code units,
// where half of a surrogate pair can stand alone. A text is kept here as
// a Go string in which such a lone half is written as its three bytes
// (WTF-8), so a text can be counted, cut and written out as the old
// routes did. Parsed JSON is held as
//
//	nil            null
//	bool           true, false
//	float64        a number
//	string         a string
//	[]any          an array
//	*object        an object with its keys in JavaScript order

// isLoneHalf reports the three bytes of a lone surrogate half at s[i:].
func isLoneHalf(s string, i int) bool {
	return s[i] == 0xED && i+2 < len(s) && s[i+1] >= 0xA0 && s[i+1] <= 0xBF && s[i+2] >= 0x80 && s[i+2] <= 0xBF
}

// utf8Bytes is Buffer.from(text, 'utf8'): a lone surrogate half becomes
// the replacement character.
func utf8Bytes(s string) []byte {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); {
		if s[i] >= utf8.RuneSelf && isLoneHalf(s, i) {
			out = append(out, 0xEF, 0xBF, 0xBD)
			i += 3
			continue
		}
		out = append(out, s[i])
		i++
	}
	return out
}

// bodyText is body[key] when typeof body[key] === 'string', as JavaScript
// read it: an escaped lone surrogate half stays one.
func bodyText(body middleware.JSONObject, key string) (string, bool) {
	raw := body.Raw(key)
	if len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	v, err := parseJSON(string(raw))
	if err != nil {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

// jsText is a text that goes into a JSON answer the way JSON.stringify
// writes it.
type jsText string

// MarshalJSON writes the text as JSON.stringify would.
func (t jsText) MarshalJSON() ([]byte, error) {
	var b strings.Builder
	jsjson.WriteQuoted(&b, string(t))
	return []byte(b.String()), nil
}

// jsJSON is a parsed JSON value that goes into a JSON answer the way
// JSON.stringify writes it.
type jsJSON struct{ v any }

// MarshalJSON writes the value as JSON.stringify would.
func (j jsJSON) MarshalJSON() ([]byte, error) {
	var b strings.Builder
	writeJSON(&b, j.v)
	return []byte(b.String()), nil
}

// echo is a body value sent back in an answer: res.json of what
// JSON.parse made of it.
func echo(v middleware.Value) jsJSON {
	parsed, err := parseJSON(string(v.Raw()))
	if err != nil {
		return jsJSON{nil}
	}
	return jsJSON{parsed}
}

// object is a JSON object that keeps its keys in the order JavaScript
// lists them: array indexes ascending, then the other keys as they were
// added.
type object struct {
	m     map[string]any
	order []string
}

func newObject() *object { return &object{m: map[string]any{}} }

func (o *object) get(key string) (any, bool) {
	v, ok := o.m[key]
	return v, ok
}

// set adds a key or replaces its value; a replaced key keeps its place.
func (o *object) Set(key string, value any) {
	if _, ok := o.m[key]; !ok {
		o.order = append(o.order, key)
	}
	o.m[key] = value
}

func (o *object) keys() []string { return jsjson.PropertyOrder(o.order) }

// truthy is JavaScript's truthiness of a parsed JSON value.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0 && !math.IsNaN(x)
	case string:
		return x != ""
	}
	return true
}

// jsString is String(v) for a parsed JSON value. ok is false where
// JavaScript throws "Cannot convert object to primitive value": an object
// whose own toString key hides the method.
func jsString(v any) (text string, ok bool) {
	switch x := v.(type) {
	case nil:
		return "null", true
	case bool:
		if x {
			return "true", true
		}
		return "false", true
	case float64:
		return httpx.JSNumberString(x), true
	case string:
		return x, true
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			if e == nil {
				continue
			}
			s, ok := jsString(e)
			if !ok {
				return "", false
			}
			parts[i] = s
		}
		return strings.Join(parts, ","), true
	case *object:
		if _, own := x.get("toString"); own {
			return "", false
		}
		return "[object Object]", true
	}
	return "", false
}

// toNumber is Number(v) for a parsed JSON value, with ok as in jsString.
func toNumber(v any) (n float64, ok bool) {
	switch x := v.(type) {
	case nil:
		return 0, true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case float64:
		return x, true
	case string:
		return jsbind.ParseNumber(x), true
	}
	text, ok := jsString(v)
	if !ok {
		return 0, false
	}
	return jsbind.ParseNumber(text), true
}

// parseInt is parseInt(String(v), 10) for a body value: white space, a
// sign and digits from the start of the text; NaN when there are none.
func parseInt(v middleware.Value) float64 {
	var text string
	switch v.Kind() {
	case middleware.KindUndefined:
		return math.NaN()
	case middleware.KindString:
		text, _ = v.Str()
	default:
		parsed, err := parseJSON(string(v.Raw()))
		if err != nil {
			return math.NaN()
		}
		var ok bool
		if text, ok = jsString(parsed); !ok {
			return math.NaN()
		}
	}
	n, _ := httpx.ParseJSInt(text)
	return n
}

// writeJSON is JSON.stringify(v) for a parsed JSON value.
func writeJSON(b *strings.Builder, v any) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			b.WriteString("null")
		} else {
			b.WriteString(httpx.JSNumberString(x))
		}
	case string:
		jsjson.WriteQuoted(b, x)
	case []any:
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSON(b, e)
		}
		b.WriteByte(']')
	case *object:
		b.WriteByte('{')
		for i, k := range x.keys() {
			if i > 0 {
				b.WriteByte(',')
			}
			jsjson.WriteQuoted(b, k)
			b.WriteByte(':')
			writeJSON(b, x.m[k])
		}
		b.WriteByte('}')
	default:
		b.WriteString("null")
	}
}

const hexDigits = "0123456789abcdef"
