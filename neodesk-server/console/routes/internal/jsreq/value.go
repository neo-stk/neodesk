// Package jsreq reads a request the way the handlers of the Node console
// read it, for route groups whose answer depends on what JavaScript made of
// an odd value: a query parameter sent twice, a number where text was
// meant, a list where one value was meant.
//
// Values are the ones package goapi uses for JSON: nil, bool, float64,
// string, []any and *goapi.Object. nil stands for both null and undefined;
// where a handler told them apart, its port has to look at the body
// itself.
package jsreq

import (
	"math"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
)

// Body is req.body as JSON.parse left it: an object or a list for a JSON
// body, an object of strings for a form, an empty object without a body.
func Body(r *http.Request) any {
	return goapipath.RequestBody(r)
}

// Member is req.body[name]: the member's value, and whether the body has
// it. A body that is a list has no members.
func Member(r *http.Request, name string) (any, bool) {
	v := middleware.Body(r).Get(name)
	if !v.Exists() {
		return nil, false
	}
	parsed, err := goapi.Parse(v.Raw())
	if err != nil {
		return nil, true
	}
	return parsed, true
}

// HelpRequestID is the id of a help request as text: the API server's id
// when it is text or a number, else "".
func HelpRequestID(v any) string {
	switch v.(type) {
	case string, float64:
		return String(v)
	}
	return ""
}

// Prop is body[name] for a value from Body: the member of an object, nil
// for everything else.
func Prop(v any, name string) any {
	o, _ := v.(*goapi.Object)
	return o.Get(name)
}

// String is JavaScript's String(v): text as it is, a number in its
// shortest form, a list as its elements joined by commas (null elements
// empty), an object as "[object Object]", nil as "null".
func String(v any) string { return goapi.String(v) }

// StringOr is String(v || fallback) for a text fallback: the fallback
// for null, false, 0, NaN and "".
func StringOr(v any, fallback string) string {
	if !goapi.Truthy(v) {
		return fallback
	}
	return String(v)
}

// ParseInt is parseInt(v, 10). ok is false where JavaScript gives NaN. A
// missing value (nil) is NaN: neither "undefined" nor "null" starts with a
// digit.
func ParseInt(v any) (value float64, ok bool) {
	return httpx.ParseJSInt(String(v))
}

// ClampedInt is Math.min(Math.max(parseInt(v, 10) || fallback, low), high):
// the whole number v starts with, the fallback for NaN and 0, held between
// low and high.
func ClampedInt(v any, fallback, low, high float64) float64 {
	n, ok := ParseInt(v)
	if !ok || n == 0 {
		n = fallback
	}
	return math.Min(math.Max(n, low), high)
}

// Number is JavaScript's Number(v) for a JSON value: a number as it is,
// true as 1, false and null as 0, text by its number ("" and blank text
// are 0, "0x10" is 16), a list by its text, and NaN for everything else.
func Number(v any) float64 {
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
		return jsbind.ParseNumber(String(t))
	}
	return math.NaN()
}
