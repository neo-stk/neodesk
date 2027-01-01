package generator

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"
)

// The generator's bundle profiles are JavaScript objects that were built,
// stringified, hashed and stored by JavaScript code, and the bytes of the
// results count: the stored profile text, its hash, the signed client
// configuration. The values here are the ones JSON.parse makes: nil
// (null), bool, float64, string, []any and *goapi.Object, whose keys keep
// JavaScript's property order.
//
// A JavaScript string can hold half of a surrogate pair. Such a half
// comes from JSON text ("\ud83d") or from a slice that cuts a character
// outside the Basic Multilingual Plane. Here it is kept in the string as
// the three bytes UTF-8 would give the code unit (WTF-8), so that
// stringify writes it back as JSON.stringify does, "\ud83d", and
// jsjson.WellFormed stores it as the database drivers did, as U+FFFD.

// units returns the UTF-16 code units of s. A lone surrogate kept as
// WTF-8 is one unit; a byte that is no character is U+FFFD.
func units(s string) []uint16 {
	out := make([]uint16, 0, len(s))
	for i := 0; i < len(s); {
		if u, ok := loneSurrogateAt(s, i); ok {
			out = append(out, u)
			i += 3
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		if r >= 0x10000 {
			hi, lo := utf16.EncodeRune(r)
			out = append(out, uint16(hi), uint16(lo))
			continue
		}
		out = append(out, uint16(r))
	}
	return out
}

// loneSurrogateAt reports a surrogate code unit written as WTF-8 at s[i].
func loneSurrogateAt(s string, i int) (uint16, bool) {
	if i+2 >= len(s) || s[i] != 0xED || s[i+1] < 0xA0 || s[i+1] > 0xBF || s[i+2] < 0x80 || s[i+2] > 0xBF {
		return 0, false
	}
	return uint16(0xD000 | uint16(s[i+1]&0x3F)<<6 | uint16(s[i+2]&0x3F)), true
}

// truthy is JavaScript's truthiness of a parsed value.
func truthy(v any) bool { return goapi.Truthy(v) }

// nullish is a ?? b for values where a missing property reads as nil.
func nullish(a, b any) any {
	if a == nil {
		return b
	}
	return a
}

// prop is v.name for a parsed value: the member of an object, nil (which
// stands for undefined too) for anything else.
func prop(v any, name string) any {
	o, _ := v.(*goapi.Object)
	if o == nil {
		return nil
	}
	return o.Get(name)
}

// isObject is v && typeof v === 'object': an object or an array.
func isObject(v any) bool {
	switch t := v.(type) {
	case *goapi.Object:
		return t != nil
	case []any:
		return true
	}
	return false
}

// stringify is JSON.stringify(v): no white space, keys in property
// order, numbers in their shortest form, only what JSON requires
// escaped, lone surrogates as \u escapes.
func stringify(v any) string {
	var b strings.Builder
	writeJSON(&b, v, false)
	return b.String()
}

// stableStringify writes objects with their keys sorted by code unit at
// every level, as agentBundleService.stableStringify and
// customTxtBuilder.sortKeys did.
func stableStringify(v any) string {
	var b strings.Builder
	writeJSON(&b, v, true)
	return b.String()
}

func writeJSON(b *strings.Builder, v any, sorted bool) {
	switch t := v.(type) {
	case json.RawMessage:
		if len(t) == 0 {
			b.WriteString("null")
			return
		}
		b.Write(t)
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(t))
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			b.WriteString("null")
			return
		}
		b.WriteString(jsbind.NumberString(t))
	case string:
		b.Write(jsjson.AppendQuoted(nil, t))
	case []any:
		b.WriteByte('[')
		for i, el := range t {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSON(b, el, sorted)
		}
		b.WriteByte(']')
	case *goapi.Object:
		if t == nil {
			b.WriteString("null")
			return
		}
		keys := t.Keys()
		if sorted {
			sortKeys(keys)
		}
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			b.Write(jsjson.AppendQuoted(nil, k))
			b.WriteByte(':')
			writeJSON(b, t.Get(k), sorted)
		}
		b.WriteByte('}')
	default:
		b.WriteString("null")
	}
}

// stringifyIndent is JSON.stringify(v, null, 2).
func stringifyIndent(v any) string {
	var b bytes.Buffer
	if err := json.Indent(&b, []byte(stringify(v)), "", "  "); err != nil {
		return "null"
	}
	return b.String()
}

// jsNumber is Number(v).
func jsNumber(v any) float64 {
	switch t := v.(type) {
	case nil:
		return 0
	case bool:
		if t {
			return 1
		}
		return 0
	case float64:
		return t
	case string:
		return jsbind.ParseNumber(t)
	case []any:
		return jsbind.ParseNumber(goapi.String(t))
	}
	return math.NaN()
}

// spread is {...dst, ...src}: the own keys of src set on dst in order. A
// src that is no object adds nothing.
func spread(dst *goapi.Object, src any) *goapi.Object {
	if t, ok := src.(*goapi.Object); ok && t != nil {
		for _, k := range t.Keys() {
			dst.Set(k, t.Get(k))
		}
	}
	return dst
}

// sortKeys is Array.prototype.sort on strings: by UTF-16 code units.
func sortKeys(keys []string) {
	sort.SliceStable(keys, func(i, j int) bool { return lessUnits(keys[i], keys[j]) })
}

func lessUnits(a, b string) bool {
	ua, ub := units(a), units(b)
	for i := 0; i < len(ua) && i < len(ub); i++ {
		if ua[i] != ub[i] {
			return ua[i] < ub[i]
		}
	}
	return len(ua) < len(ub)
}

// JSON is a value that goes into an answer as JSON.stringify wrote it.
type JSON struct{ V any }

// MarshalJSON implements json.Marshaler.
func (j JSON) MarshalJSON() ([]byte, error) { return []byte(stringify(j.V)), nil }

// errJSON is the SyntaxError of JSON.parse.
var errJSON = errors.New("Unexpected token in JSON")

// parseJSON is JSON.parse(text): the whole text one JSON value with white
// space around it. Escapes of lone surrogates are kept (see above); a
// key seen twice keeps its first place and takes the last value.
func parseJSON(text string) (any, error) {
	v, err := jsjson.Parse(text)
	if err != nil {
		return nil, errJSON
	}
	return goapi.FromJS(v), nil
}
