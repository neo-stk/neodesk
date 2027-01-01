package network

import (
	"bytes"
	"encoding/json"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/console/netmonitor"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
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

// member is one key of an answer with its value.
type member struct {
	key   string
	value any
}

// object is a JSON object whose keys keep the order they were added in,
// for the answers the old routes built by spreading a result into an
// object.
type object []member

// MarshalJSON implements json.Marshaler.
func (o object) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		key, err := httpx.Marshal(m.key)
		if err != nil {
			return nil, err
		}
		value, err := httpx.Marshal(m.value)
		if err != nil {
			return nil, err
		}
		b.Write(key)
		b.WriteByte(':')
		b.Write(value)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// result spreads a check result into an answer: success, rtt_ms, for an
// HTTP check status_code, and error.
func (o object) result(res netmonitor.Result) object {
	o = append(o, member{"success", res.Success}, member{"rtt_ms", res.RTT})
	if res.HTTP {
		o = append(o, member{"status_code", res.StatusCode})
	}
	return append(o, member{"error", res.Error})
}
