package toolkit

import "github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"

// parseError is a JSON syntax error with the message V8 gives for it. The
// token decoder shows that message for a part that is no JSON.
type parseError struct{ msg string }

func (e *parseError) Error() string { return e.msg }

// maxDepth is the deepest nesting of lists and objects the parser takes,
// the depth the console holds a request's own JSON to.
const maxDepth = 10000

var jsonReader = jsjson.Reader{Depth: maxDepth, New: func() jsjson.Members { return newObject() }}

// parseJSON is JSON.parse: strict JSON, a repeated key keeps its first
// place and its last value, numbers become float64.
func parseJSON(text string) (any, error) {
	v, err := jsonReader.Read(text)
	if err != nil {
		return nil, &parseError{err.Message}
	}
	return v, nil
}
