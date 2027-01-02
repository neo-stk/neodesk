package i18n

import "github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"

// parseError is a JSON syntax error with the message V8 gives for it. The
// console shows that message for a broken language file.
type parseError struct{ msg string }

func (e *parseError) Error() string { return e.msg }

// maxJSONDepth is how deep arrays and objects may be nested in a text given
// to parseJSON.
const maxJSONDepth = 5000

var jsonReader = jsjson.Reader{
	Depth: maxJSONDepth,
	New:   func() jsjson.Members { return NewObject() },
	Done:  func(o jsjson.Members) { o.(*Object).sortKeys() },
}

// parseJSON is JSON.parse: strict JSON, a repeated key keeps its first
// place and its last value, numbers become float64.
func parseJSON(text string) (any, error) {
	v, err := jsonReader.Read(text)
	if err != nil {
		return nil, &parseError{err.Message}
	}
	return v, nil
}
