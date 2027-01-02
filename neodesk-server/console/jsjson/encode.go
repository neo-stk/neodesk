package jsjson

import (
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/neo-stk/neodesk/neodesk-server/console/jsbind"
)

// MarshalJSON is JSON.stringify(v): no white space, numbers as
// JavaScript prints them (null for NaN and the infinities), an object's
// keys in JavaScript's order. Undefined has no JSON: a member is left out,
// and it is null in an array and alone.
func (v Value) MarshalJSON() ([]byte, error) {
	return v.appendJSON(nil), nil
}

func (v Value) appendJSON(buf []byte) []byte {
	switch v.kind {
	case Bool:
		if v.flag {
			return append(buf, "true"...)
		}
		return append(buf, "false"...)
	case Number:
		if math.IsNaN(v.num) || math.IsInf(v.num, 0) {
			return append(buf, "null"...)
		}
		return append(buf, jsbind.NumberString(v.num)...)
	case String:
		return AppendQuoted(buf, v.text)
	case Array:
		buf = append(buf, '[')
		for i, item := range v.items {
			if i > 0 {
				buf = append(buf, ',')
			}
			buf = item.appendJSON(buf)
		}
		return append(buf, ']')
	case Object:
		buf = append(buf, '{')
		first := true
		for _, key := range v.keys {
			member := v.members[key]
			if member.kind == Undefined {
				continue
			}
			if !first {
				buf = append(buf, ',')
			}
			first = false
			buf = AppendQuoted(buf, key)
			buf = append(buf, ':')
			buf = member.appendJSON(buf)
		}
		return append(buf, '}')
	}
	return append(buf, "null"...)
}

// Row is a database row as a JSON object: each column under its name in
// names, else its own, with its value, a json.Marshaler.
func Row(columns []string, values []any, names map[string]string) ([]byte, error) {
	buf := []byte{'{'}
	for i, column := range columns {
		if i > 0 {
			buf = append(buf, ',')
		}
		if name, ok := names[column]; ok {
			column = name
		}
		value, err := values[i].(json.Marshaler).MarshalJSON()
		if err != nil {
			return nil, err
		}
		buf = append(append(AppendQuoted(buf, column), ':'), value...)
	}
	return append(buf, '}'), nil
}

// AppendQuoted appends s as JSON.stringify writes a string: the quote,
// the backslash and control characters escaped, half of a surrogate pair
// as its \u escape, everything else as it is.
func AppendQuoted(buf []byte, s string) []byte {
	const hex = "0123456789abcdef"
	buf = append(buf, '"')
	for i := 0; i < len(s); {
		if half, ok := halfPair(s[i:]); ok {
			buf = append(buf, '\\', 'u', hex[half>>12&0xF], hex[half>>8&0xF], hex[half>>4&0xF], hex[half&0xF])
			i += 3
			continue
		}
		r, size, _ := decode(s[i:])
		switch c := s[i]; {
		case size > 1:
			buf = append(buf, s[i:i+size]...)
		case r == 0xFFFD && c >= 0x80:
			buf = append(buf, 0xEF, 0xBF, 0xBD)
		case c == '"' || c == '\\':
			buf = append(buf, '\\', c)
		case c == '\b':
			buf = append(buf, '\\', 'b')
		case c == '\f':
			buf = append(buf, '\\', 'f')
		case c == '\n':
			buf = append(buf, '\\', 'n')
		case c == '\r':
			buf = append(buf, '\\', 'r')
		case c == '\t':
			buf = append(buf, '\\', 't')
		case c < 0x20:
			buf = append(buf, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xF])
		default:
			buf = append(buf, c)
		}
		i += size
	}
	return append(buf, '"')
}

// WriteQuoted writes what AppendQuoted appends.
func WriteQuoted(b *strings.Builder, s string) {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 || c == '"' || c == '\\' || c >= utf8.RuneSelf {
			b.Write(AppendQuoted(nil, s))
			return
		}
	}
	b.WriteByte('"')
	b.WriteString(s)
	b.WriteByte('"')
}

// Write writes v as JSON.stringify does: nil as null, a bool, a float64 in its
// shortest form or as null when it is not finite, a text, and the values of a
// list. other writes everything else, such as the objects of the package that
// calls it (WriteObject).
func Write(b *strings.Builder, v any, other func(b *strings.Builder, v any)) {
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		b.WriteString(strconv.FormatBool(x))
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			b.WriteString("null")
			return
		}
		b.WriteString(jsbind.NumberString(x))
	case string:
		WriteQuoted(b, x)
	case []any:
		b.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			Write(b, item, other)
		}
		b.WriteByte(']')
	default:
		other(b, v)
	}
}

// WriteObject writes an object with the given keys and their values.
func WriteObject(b *strings.Builder, keys []string, value func(key string) any, other func(b *strings.Builder, v any)) {
	b.WriteByte('{')
	for i, key := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		WriteQuoted(b, key)
		b.WriteByte(':')
		Write(b, value(key), other)
	}
	b.WriteByte('}')
}

// Quoted is a text that goes into JSON as JSON.stringify writes it, for
// texts that may end in half of a surrogate pair (see Slice).
type Quoted string

// MarshalJSON implements json.Marshaler.
func (q Quoted) MarshalJSON() ([]byte, error) { return AppendQuoted(nil, string(q)), nil }
