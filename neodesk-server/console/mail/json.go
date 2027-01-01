package mail

import (
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"
)

// The stored SMTP configuration is JSON that a request wrote almost
// unchecked in older versions, so every member can be of any JSON type, and
// the console worked on it with JavaScript's rules: what counts as set, what
// text a value becomes, what number, and how it is written back. Package
// jsjson has them.

// parseJSON is JSON.parse of the text of a database row or a request body,
// where bytes that are no UTF-8 are U+FFFD.
func parseJSON(text string) (jsjson.Value, error) {
	return jsjson.Parse(httpx.DecodeUTF8([]byte(text)))
}

// stringify is JSON.stringify(v).
func stringify(v jsjson.Value) string {
	text, _ := v.MarshalJSON()
	return string(text)
}
