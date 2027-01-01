package cdapstudio

import (
	"bytes"
	"encoding/json"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"
)

// A flow is JSON that the editor in the browser wrote and reads back. The
// routes parse it, look into it and write it out again, and the stored text
// has to be what the browser makes of it, so package jsjson reads and
// writes it.

// maxDepth is how deep arrays and objects may be nested in JSON that is
// read. Deeper JSON counts as not JSON, so a flow nested deeper is
// refused as "Invalid flow JSON". A flow of the editor is a few levels
// deep.
const maxDepth = 200

// parseJSON is JSON.parse(text), for text nested no deeper than maxDepth.
func parseJSON(text string) (jsjson.Value, error) { return jsjson.ParseNested(text, maxDepth) }

// stringify is JSON.stringify(v).
func stringify(v jsjson.Value) string {
	text, _ := v.MarshalJSON()
	return string(text)
}

// indented is v as JSON with two spaces per level.
func indented(v any) ([]byte, error) {
	text, err := httpx.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	err = json.Indent(&out, text, "", "  ")
	return out.Bytes(), err
}

// indentedLen is the length of JSON without white space once it is written
// with two spaces per level, starting depth levels in, counted without
// writing it: deep nesting makes it many times the text. It stops counting
// once the length is over limit.
func indentedLen(text string, depth, limit int) int {
	n, inString := 0, false
	line := func() { n += 1 + 2*depth }
	for i := 0; i < len(text) && n <= limit; i++ {
		c := text[i]
		n++
		switch {
		case inString && c == '\\':
			n++
			i++
		case c == '"':
			inString = !inString
		case inString:
		case c == '{' || c == '[':
			if text[i+1] == c+2 { // {} and []
				n++
				i++
				continue
			}
			depth++
			line()
		case c == '}' || c == ']':
			depth--
			line()
		case c == ',':
			line()
		case c == ':':
			n++
		}
	}
	return n
}
