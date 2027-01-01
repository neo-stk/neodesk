package access

import (
	"encoding/json"
	"math"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// Request bodies reach this package as decoded JSON (nil, bool, float64,
// json.Number, string, []any, map[string]any). The helpers below read such a
// value the way the console always has: what counts as empty, how a value
// reads as text and how a number is cut out of text. The policy and scope
// normalisers depend on these rules for odd input.

// jsTruthy reports whether a decoded JSON value counts as set: nil, false,
// 0, NaN and "" do not.
func jsTruthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	}
	if f, ok := jsNumber(v); ok {
		return f != 0 && !math.IsNaN(f)
	}
	return true
}

// jsNumber returns the value as a float when it is a number.
func jsNumber(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		if err != nil {
			return 0, false
		}
		return f, true
	}
	return 0, false
}

// jsString turns a decoded JSON value into text: numbers in their shortest
// form, lists as their items joined by commas (nil items empty), objects as
// "[object Object]".
func jsString(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case []any:
		parts := make([]string, len(x))
		for i, item := range x {
			if item != nil {
				parts[i] = jsString(item)
			}
		}
		return strings.Join(parts, ",")
	case []string:
		return strings.Join(x, ",")
	case map[string]any:
		return "[object Object]"
	}
	if f, ok := jsNumber(v); ok {
		return httpx.JSNumberString(f)
	}
	return "[object Object]"
}

// jsStringOrEmpty is jsString for values that count as set, and "" for the
// rest.
func jsStringOrEmpty(v any) string {
	if !jsTruthy(v) {
		return ""
	}
	return jsString(v)
}

// jsParseInt reads a whole decimal number from the start of the value's
// text: optional white space, an optional sign, then digits; the rest is
// ignored. ok is false when there are no digits.
func jsParseInt(v any) (float64, bool) {
	f, ok := httpx.ParseJSInt(jsString(v))
	if !ok || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

// uniqueTrimmed trims each item, drops empty ones and repeats, and keeps at
// most limit items in their first order.
func uniqueTrimmed(items []string, limit int) []string {
	out := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		item = httpx.TrimJS(item)
		if item == "" {
			continue
		}
		if _, dup := seen[item]; dup {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}

// listOrSplit returns the items of a list value as text, or the value's
// text split at commas when it is not a list.
func listOrSplit(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, len(x))
		for i, item := range x {
			out[i] = jsStringOrEmpty(item)
		}
		return out
	}
	return strings.Split(jsStringOrEmpty(v), ",")
}
