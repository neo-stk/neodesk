package network

import (
	"encoding/json"

	"github.com/neo-stk/neodesk/neodesk-server/console/goapi"
	"github.com/neo-stk/neodesk/neodesk-server/console/jsbind"
	"github.com/neo-stk/neodesk/neodesk-server/console/middleware"
	"github.com/neo-stk/neodesk/neodesk-server/console/netmonitor"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// The old routes took the members of a body and of a query as they came,
// whatever their type. The functions here are the JavaScript expressions
// they applied to them.

// parseInt is parseInt(v, 10).
func parseInt(v middleware.Value) netmonitor.Number {
	return netmonitor.ParseInt(jsbind.Of(v).ToString())
}

// stringify is JSON.stringify(v) for a value that came out of JSON.parse:
// no white space, numbers as JavaScript prints them, keys that are array
// indexes first.
func stringify(v middleware.Value) json.RawMessage {
	var parsed store.JSONParsed
	if err := parsed.Scan(string(v.Raw())); err != nil {
		return json.RawMessage("null")
	}
	out, err := parsed.MarshalJSON()
	if err != nil {
		return json.RawMessage("null")
	}
	return out
}

// addResult spreads a check result into an answer and returns it:
// success, rtt_ms, for an HTTP check status_code, and error.
func addResult(o *goapi.Object, res netmonitor.Result) *goapi.Object {
	o.Set("success", res.Success).Set("rtt_ms", res.RTT)
	if res.HTTP {
		o.Set("status_code", res.StatusCode)
	}
	return o.Set("error", res.Error)
}
