package backup

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
)

// Values parsed from a backup are those of package branding: nil (null),
// branding.Undefined, bool, float64, string, []any and *branding.Object,
// with the keys of an object in JavaScript's order. A Buffer that a dump
// turned into {"__buf__": base64} becomes buffer once it is bound.

// buffer is a Buffer of the old console: bytes a driver binds as a BLOB
// or bytea.
type buffer []byte

// jsTypeError is a JavaScript TypeError: its text is what the old console
// reported.
type jsTypeError string

func (e jsTypeError) Error() string { return string(e) }

// The better-sqlite3 errors for values it cannot bind.
var (
	errBindType    = jsbind.ErrBindType
	errTooFew      = jsbind.ErrTooFewValues
	errTooMany     = jsbind.ErrTooManyValues
	errTwoObjects  = jsbind.ErrTwoObjects
	errNullToObjct = jsTypeError("Cannot convert undefined or null to object")
)

// readProp is v.key where JavaScript throws for null and undefined.
func readProp(v any, key string) (any, error) {
	switch v.(type) {
	case nil:
		return nil, jsTypeError("Cannot read properties of null (reading '" + key + "')")
	}
	if v == branding.Undefined {
		return nil, jsTypeError("Cannot read properties of undefined (reading '" + key + "')")
	}
	return branding.Field(v, key), nil
}

// objectKeys is Object.keys(v): an object's keys, a string's indexes, an
// array's indexes, nothing for a number or a boolean, and a TypeError for
// null and undefined.
func objectKeys(v any) ([]string, error) {
	switch x := v.(type) {
	case nil:
		return nil, errNullToObjct
	case *branding.Object:
		return x.Keys(), nil
	case []any:
		keys := make([]string, len(x))
		for i := range x {
			keys[i] = strconv.Itoa(i)
		}
		return keys, nil
	case string:
		n := len(utf16.Encode([]rune(x)))
		keys := make([]string, n)
		for i := range keys {
			keys[i] = strconv.Itoa(i)
		}
		return keys, nil
	}
	if v == branding.Undefined {
		return nil, errNullToObjct
	}
	return nil, nil
}

// truthy is JavaScript's !!v.
func truthy(v any) bool { return branding.Truthy(v) }

// jsString is String(v) for a value read from a backup: a list joins its
// items with commas, and an object is "[object Object]" whatever keys it
// has (an own toString key is data, not a method to call).
func jsString(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return jsbind.NumberString(x)
	case string:
		return x
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			if e == nil || e == branding.Undefined {
				continue
			}
			parts[i] = jsString(e)
		}
		return strings.Join(parts, ",")
	case *branding.Object:
		return "[object Object]"
	}
	return "undefined"
}

// isBufferObject is v && typeof v === 'object' && typeof v.__buf__ ===
// 'string': the form of a Buffer in a dump.
func isBufferObject(v any) (string, bool) {
	o, ok := v.(*branding.Object)
	if !ok || o == nil {
		return "", false
	}
	b, has := o.Get("__buf__")
	s, isText := b.(string)
	return s, has && isText
}

// sqliteArgs binds values as better-sqlite3 did for a statement with n
// placeholders: numbers (NaN as NULL), text, Buffers as BLOBs, null and
// undefined as NULL; an array gives one value per element; an object is a
// set of named parameters, which the statements here do not have; a
// boolean cannot be bound. A whole number up to 2^53-1 either way is bound
// as an integer, so a text column gets "7" and not "7.0"; other numbers
// are doubles.
func sqliteArgs(n int, values ...any) ([]any, error) {
	args := make([]any, 0, len(values))
	object := false
	one := func(v any) error {
		switch x := v.(type) {
		case nil:
			args = append(args, nil)
		case float64:
			switch {
			case math.IsNaN(x):
				args = append(args, nil)
			case x == math.Trunc(x) && math.Abs(x) <= maxSafeInteger:
				args = append(args, int64(x))
			default:
				args = append(args, x)
			}
		case string:
			args = append(args, x)
		case buffer:
			args = append(args, []byte(x))
		default:
			if v == branding.Undefined {
				args = append(args, nil)
				return nil
			}
			return errBindType
		}
		return nil
	}
	for _, v := range values {
		switch x := v.(type) {
		case []any:
			for _, item := range x {
				if err := one(item); err != nil {
					return nil, err
				}
			}
		case *branding.Object:
			if object {
				return nil, errTwoObjects
			}
			object = true
		default:
			if err := one(v); err != nil {
				return nil, err
			}
		}
	}
	switch {
	case len(args) < n:
		return nil, errTooFew
	case len(args) > n:
		return nil, errTooMany
	}
	return args, nil
}

// pgArg binds a value for PostgreSQL: NULL for null and undefined, the
// bytes of a Buffer, the JSON text of a list or an object, and the text of
// everything else.
func pgArg(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case buffer:
		return []byte(x)
	case []any, *branding.Object:
		return branding.Stringify(x)
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return jsbind.NumberString(x)
	}
	if v == branding.Undefined {
		return nil
	}
	return branding.Stringify(v)
}

// errorText is err.message as the old console's catch saw it.
func errorText(err error) string {
	var js *branding.Error
	if errors.As(err, &js) {
		return js.Message
	}
	return jsbind.Message(err)
}
