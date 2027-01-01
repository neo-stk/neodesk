package remoterelay

import (
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"
)

// The relay reads the JSON messages of agents and viewers as JavaScript did
// (package jsjson). This file looks at a message before that, as its text
// costs much less than its tree: how deeply it nests and what its type is.

// stringifyDepth is how deeply arrays and objects may be nested in a
// message the old relay wrote out again: one level more and JSON.stringify
// ran out of stack inside the socket's listener and the Node process
// ended (recorded in testdata/node_remote.json, crash.deepestStatus plus
// the message's own object). The limit is that of the recording's Node
// version and stack size.
const stringifyDepth = 4098

// isText reports v === text.
func isText(v jsjson.Value, text string) bool { return v.Kind() == jsjson.String && v.Str() == text }

// message is a JSON text as the relay reads it: whether JSON.parse took
// it, how deeply it nests, and its value when the relay acts on its type
// and it nests no deeper than stringifyDepth. Any other message is read
// only at its top: typ holds its type when it is an object, so the caller
// can tell what Node did with it.
type message struct {
	value jsjson.Value
	depth int
	// shallow is set for a message read at its top only: value is then
	// undefined and typ is the top-level type member.
	shallow bool
	typ     jsjson.Value
}

// readMessage reads a text message. ok is false where JSON.parse threw.
// Only a message whose top-level type wanted takes is built as a tree:
// the tree costs many times the text, and the relay drops every other
// message.
func readMessage(text string, wanted func(typ jsjson.Value) bool) (message, bool) {
	depth, ok := scanJSON(text)
	if !ok {
		return message{}, false
	}
	if isNullText(text) {
		return message{value: jsjson.NullValue}, true
	}
	typ := topLevelType(text)
	if depth > stringifyDepth || !wanted(typ) {
		return message{depth: depth, shallow: true, typ: typ}, true
	}
	v, err := jsjson.Parse(text)
	if err != nil {
		return message{}, false
	}
	return message{value: v, depth: depth}, true
}

// isNullText reports JSON text that is the value null, with the
// whitespace JSON.parse allows around it.
func isNullText(s string) bool {
	return strings.Trim(s, " \t\n\r") == "null"
}

// isNull reports a message that is the value null, where reading a
// member threw a TypeError in Node.
func (m message) isNull() bool { return !m.shallow && m.value.Kind() == jsjson.Null }

// typeMember is frame.type.
func (m message) typeMember() jsjson.Value {
	if m.shallow {
		return m.typ
	}
	return m.value.Get("type")
}

// scanJSON checks text as JSON.parse would, without recursion, and
// returns how deeply its arrays and objects nest.
func scanJSON(s string) (depth int, ok bool) {
	const (
		wantValue = iota
		wantValueOrEnd
		wantKeyOrEnd
		wantKey
		afterValue
	)
	var stack []byte
	i := 0
	skip := func() {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
			i++
		}
	}
	state := wantValue
	for {
		skip()
		switch state {
		case wantValue, wantValueOrEnd:
			if i >= len(s) {
				return 0, false
			}
			c := s[i]
			if state == wantValueOrEnd && c == ']' {
				stack = stack[:len(stack)-1]
				i++
				state = afterValue
				continue
			}
			switch {
			case c == '{' || c == '[':
				stack = append(stack, c)
				if len(stack) > depth {
					depth = len(stack)
				}
				i++
				state = wantKeyOrEnd
				if c == '[' {
					state = wantValueOrEnd
				}
				continue
			case c == '"':
				end, ok := scanString(s, i)
				if !ok {
					return 0, false
				}
				i = end
			case c == 't' || c == 'f' || c == 'n':
				word := map[byte]string{'t': "true", 'f': "false", 'n': "null"}[c]
				if !strings.HasPrefix(s[i:], word) {
					return 0, false
				}
				i += len(word)
			default:
				end, ok := scanNumber(s, i)
				if !ok {
					return 0, false
				}
				i = end
			}
			state = afterValue
		case wantKeyOrEnd, wantKey:
			if i >= len(s) {
				return 0, false
			}
			if state == wantKeyOrEnd && s[i] == '}' {
				stack = stack[:len(stack)-1]
				i++
				state = afterValue
				continue
			}
			if s[i] != '"' {
				return 0, false
			}
			end, ok := scanString(s, i)
			if !ok {
				return 0, false
			}
			i = end
			skip()
			if i >= len(s) || s[i] != ':' {
				return 0, false
			}
			i++
			state = wantValue
		case afterValue:
			if len(stack) == 0 {
				return depth, i == len(s)
			}
			if i >= len(s) {
				return 0, false
			}
			top := stack[len(stack)-1]
			switch {
			case s[i] == ',':
				i++
				state = wantValue
				if top == '{' {
					state = wantKey
				}
			case top == '{' && s[i] == '}', top == '[' && s[i] == ']':
				stack = stack[:len(stack)-1]
				i++
			default:
				return 0, false
			}
		}
	}
}

// scanString checks the string at s[i] (its opening quote) and returns
// the index after its closing quote.
func scanString(s string, i int) (int, bool) {
	i++
	for i < len(s) {
		c := s[i]
		switch {
		case c == '"':
			return i + 1, true
		case c < 0x20:
			return 0, false
		case c == '\\':
			if i+1 >= len(s) {
				return 0, false
			}
			switch s[i+1] {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				i += 2
			case 'u':
				if i+6 > len(s) {
					return 0, false
				}
				for _, h := range []byte(s[i+2 : i+6]) {
					if !httpx.IsHex(h) {
						return 0, false
					}
				}
				i += 6
			default:
				return 0, false
			}
		default:
			i++
		}
	}
	return 0, false
}

// scanNumber checks the number at s[i] and returns the index after it.
func scanNumber(s string, i int) (int, bool) {
	digits := func() bool {
		from := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		return i > from
	}
	if i < len(s) && s[i] == '-' {
		i++
	}
	if i < len(s) && s[i] == '0' {
		i++
	} else if !digits() {
		return 0, false
	}
	if i < len(s) && s[i] == '.' {
		i++
		if !digits() {
			return 0, false
		}
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		if !digits() {
			return 0, false
		}
	}
	return i, true
}

// topLevelType reads the type member at the top of a text scanJSON took,
// without going into nested values: undefined when the text is no object
// or has no such member, else the last one's value when it is not an
// array or object.
func topLevelType(s string) jsjson.Value {
	i := 0
	skip := func() {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r') {
			i++
		}
	}
	skip()
	if i >= len(s) || s[i] != '{' {
		return jsjson.Value{}
	}
	i++
	var typ jsjson.Value
	for {
		skip()
		if s[i] == '}' {
			return typ
		}
		end, _ := scanString(s, i)
		key, _ := jsjson.Parse(s[i:end])
		i = end
		skip()
		i++ // the colon
		skip()
		start := i
		i = skipValue(s, i)
		if key.Str() == "type" {
			typ = jsjson.Value{}
			if c := s[start]; c != '{' && c != '[' {
				typ, _ = jsjson.Parse(s[start:i])
			}
		}
		skip()
		if s[i] == ',' {
			i++
		}
	}
}

// skipValue returns the index after the value at s[i] of a text scanJSON
// took.
func skipValue(s string, i int) int {
	switch c := s[i]; {
	case c == '"':
		end, _ := scanString(s, i)
		return end
	case c == '{' || c == '[':
		depth := 0
		for i < len(s) {
			switch s[i] {
			case '"':
				i, _ = scanString(s, i)
				continue
			case '{', '[':
				depth++
			case '}', ']':
				depth--
				if depth == 0 {
					return i + 1
				}
			}
			i++
		}
		return i
	case c == 't':
		return i + 4
	case c == 'f':
		return i + 5
	case c == 'n':
		return i + 4
	}
	end, _ := scanNumber(s, i)
	return end
}
