package branding

import (
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"
)

// ParseJSON reads a JSON text into the values this package works on (see
// Undefined for the list). Bytes that are not UTF-8 become U+FFFD first.
// The error is a SyntaxError with the message JSON.parse gives, or a
// RangeError when the text is nested deeper than MaxJSONDepth.
func ParseJSON(data []byte) (any, error) {
	return parseJSON(httpx.DecodeUTF8(data))
}

// MaxJSONDepth is how deep arrays and objects may be nested in a text given
// to ParseJSON.
const MaxJSONDepth = 5000

var jsonReader = jsjson.Reader{Depth: MaxJSONDepth, New: func() jsjson.Members { return NewObject() }}

// parseJSON is ParseJSON for a text.
func parseJSON(text string) (any, error) {
	v, err := jsonReader.Read(text)
	switch {
	case err == nil:
		return v, nil
	case err.TooDeep:
		return nil, &Error{Name: "RangeError", Message: err.Message}
	}
	return nil, syntaxError(err.Message)
}
