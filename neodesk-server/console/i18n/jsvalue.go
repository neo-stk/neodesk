package i18n

import (
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"
)

// The language files are JSON that the web console reads back as JSON, so
// the values are kept the way a JavaScript engine holds them:
//
//	nil            null
//	bool           true, false
//	float64        a number
//	string         a string; a lone surrogate is kept as its three WTF-8 bytes
//	[]any          an array
//	*Object        an object with its keys in JavaScript order
//	undefined      a missing value (never inside parsed JSON)
type undefinedType struct{}

var undefined = undefinedType{}

// Object is a JSON object that keeps its keys in the order JavaScript
// lists them: array indexes ascending, then the other keys as inserted.
//
// An object is built by one goroutine and then only read, by many at once
// (the loaded languages). Keys therefore never writes: the order of an
// object with array indexes among its keys is worked out by sortKeys when
// it is complete (the parser and clone call it), and worked out afresh on
// every call to Keys when nothing called sortKeys.
type Object struct {
	m       map[string]any
	order   []string
	indexes int
	// sorted is the keys in JavaScript order, nil when sortKeys has not
	// run since the last new key
	sorted []string
}

// NewObject returns an empty object.
func NewObject() *Object {
	return &Object{m: map[string]any{}}
}

// Get returns the value of an own key.
func (o *Object) Get(key string) (any, bool) {
	v, ok := o.m[key]
	return v, ok
}

// Set adds a key or replaces its value; a replaced key keeps its place.
func (o *Object) Set(key string, value any) {
	if _, ok := o.m[key]; !ok {
		o.order = append(o.order, key)
		if _, index := jsjson.ArrayIndex(key); index {
			o.indexes++
		}
		o.sorted = nil
	}
	o.m[key] = value
}

// Len is the number of keys.
func (o *Object) Len() int { return len(o.order) }

// Keys lists the keys in JavaScript order. The slice must not be changed.
func (o *Object) Keys() []string {
	if o.indexes == 0 {
		return o.order
	}
	if o.sorted != nil {
		return o.sorted
	}
	return jsjson.PropertyOrder(o.order)
}

// sortKeys works out the order Keys gives once, for an object that gets no
// more keys.
func (o *Object) sortKeys() {
	if o.indexes > 0 && o.sorted == nil {
		o.sorted = jsjson.PropertyOrder(o.order)
	}
}

// MarshalJSON writes the object as JSON.stringify would.
func (o *Object) MarshalJSON() ([]byte, error) {
	return []byte(stringify(o, "")), nil
}

func (o *Object) clone() *Object {
	c := &Object{m: make(map[string]any, len(o.m)), order: append([]string(nil), o.order...), indexes: o.indexes}
	for k, v := range o.m {
		c.m[k] = v
	}
	c.sortKeys()
	return c
}

// --- strings as UTF-16 ---

// --- conversions ---

// truthy is JavaScript's truthiness.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil, undefinedType:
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

// jsString is String(v). ok is false where JavaScript throws a TypeError:
// an object whose own toString key hides the method.
func jsString(v any) (text string, ok bool) {
	switch x := v.(type) {
	case nil:
		return "null", true
	case undefinedType:
		return "undefined", true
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
			if e == nil || e == undefined {
				continue
			}
			s, ok := jsString(e)
			if !ok {
				return "", false
			}
			parts[i] = s
		}
		return strings.Join(parts, ","), true
	case *Object:
		if _, own := x.Get("toString"); own {
			return "", false
		}
		return "[object Object]", true
	}
	return "", false
}

// toFixed1 is Number.prototype.toFixed(1): the exact value rounded to one
// decimal, halves up.
func toFixed1(f float64) string {
	if math.IsNaN(f) {
		return "NaN"
	}
	if math.IsInf(f, 0) || math.Abs(f) >= 1e21 {
		return httpx.JSNumberString(f)
	}
	neg := f < 0
	if neg {
		f = -f
	}
	r := new(big.Rat).SetFloat64(f)
	r.Mul(r, big.NewRat(10, 1))
	r.Add(r, big.NewRat(1, 2))
	n := new(big.Int).Quo(r.Num(), r.Denom())
	text := n.String()
	if len(text) < 2 {
		text = "0" + text
	}
	out := text[:len(text)-1] + "." + text[len(text)-1:]
	if neg {
		return "-" + out
	}
	return out
}

// round1 rounds a percent to one decimal as toFixed1 does, as a number:
// NaN stays NaN.
func round1(f float64) float64 {
	if math.IsNaN(f) {
		return f
	}
	v, err := strconv.ParseFloat(toFixed1(f), 64)
	if err != nil {
		return f
	}
	return v
}

// entries is Object.entries: the own keys of an object, the indexes of an
// array, the code units of a string, nothing for anything else.
func entries(v any, each func(key string, value any)) {
	switch x := v.(type) {
	case *Object:
		for _, k := range x.Keys() {
			each(k, x.m[k])
		}
	case []any:
		for i, e := range x {
			each(strconv.Itoa(i), e)
		}
	case string:
		for i, u := range jsjson.Units(x) {
			each(strconv.Itoa(i), jsjson.FromUnits([]uint16{u}))
		}
	}
}

// property is v[key] for the keys data can have: own keys of objects,
// indexes and length of arrays and strings. Methods that JavaScript finds
// on the prototypes are not modelled and read as undefined.
func property(v any, key string) any {
	switch x := v.(type) {
	case *Object:
		if value, ok := x.Get(key); ok {
			return value
		}
	case []any:
		if key == "length" {
			return float64(len(x))
		}
		if n, index := jsjson.ArrayIndex(key); index && n < uint64(len(x)) {
			return x[n]
		}
	case string:
		if key == "length" {
			return float64(jsjson.Length(x))
		}
		if n, index := jsjson.ArrayIndex(key); index {
			if u := jsjson.Units(x); n < uint64(len(u)) {
				return jsjson.FromUnits(u[n : n+1])
			}
		}
	}
	return undefined
}

// --- JSON.stringify ---

// stringify is JSON.stringify(v, null, indent) for parsed JSON.
func stringify(v any, indent string) string {
	var b strings.Builder
	writeJSON(&b, v, indent, "")
	return b.String()
}

func writeJSON(b *strings.Builder, v any, indent, current string) {
	switch x := v.(type) {
	case nil, undefinedType:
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
		if len(x) == 0 {
			b.WriteString("[]")
			return
		}
		inner := current + indent
		b.WriteByte('[')
		for i, e := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			if indent != "" {
				b.WriteByte('\n')
				b.WriteString(inner)
			}
			writeJSON(b, e, indent, inner)
		}
		if indent != "" {
			b.WriteByte('\n')
			b.WriteString(current)
		}
		b.WriteByte(']')
	case *Object:
		keys := x.Keys()
		if len(keys) == 0 {
			b.WriteString("{}")
			return
		}
		inner := current + indent
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			if indent != "" {
				b.WriteByte('\n')
				b.WriteString(inner)
			}
			jsjson.WriteQuoted(b, k)
			b.WriteByte(':')
			if indent != "" {
				b.WriteByte(' ')
			}
			writeJSON(b, x.m[k], indent, inner)
		}
		if indent != "" {
			b.WriteByte('\n')
			b.WriteString(current)
		}
		b.WriteByte('}')
	default:
		b.WriteString("null")
	}
}

const hexDigits = "0123456789abcdef"
