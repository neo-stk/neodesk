package jsjson

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// Reader reads JSON into the values of the package that uses it, as
// JSON.parse of Node did for the old console: strict JSON, a repeated key
// keeps its first place and its last value, a number is a float64, and a text
// that is no JSON gives Node's message. People read that message where they
// bring a text of their own, with the place of the mistake in it.
//
// Parse is for everything else: it has one kind of value and short errors.
type Reader struct {
	// Depth is how many lists and objects may be inside each other.
	Depth int
	// New makes an empty object.
	New func() Members
	// Done, when set, is told of an object with members that gets no more.
	Done func(Members)
}

// Members is an object a Reader fills. Set adds a member, or replaces its
// value and leaves it in its place.
type Members interface {
	Set(key string, value any)
}

// ReadError is a text a Reader refused, with Node's message.
type ReadError struct {
	Message string
	// TooDeep says that the text was nested deeper than Depth, which Node
	// told with an error of another type (RangeError).
	TooDeep bool
}

func (e *ReadError) Error() string { return e.Message }

// Read reads a text. The values are nil, bool, float64, string, []any and what
// New makes. Half a surrogate pair that an escape names stays in a string as
// its three bytes (Units).
func (r Reader) Read(text string) (any, *ReadError) {
	p := &reading{Reader: r, src: Units(text)}
	v := p.parseValue()
	if p.err == nil {
		p.skipSpace()
		if p.pos < len(p.src) {
			p.failAt("Unexpected non-whitespace character after JSON")
		}
	}
	if p.err != nil {
		return nil, p.err
	}
	return v, nil
}

type reading struct {
	Reader
	src []uint16
	pos int
	// depth is the number of lists and objects the position is inside
	depth int
	err   *ReadError
}

// enter counts one more level of nesting and fails when it is too deep.
func (p *reading) enter() bool {
	p.depth++
	if p.depth > p.Depth {
		if p.err == nil {
			p.err = &ReadError{Message: "Maximum call stack size exceeded", TooDeep: true}
		}
		return false
	}
	return true
}

func (p *reading) skipSpace() {
	for p.pos < len(p.src) {
		switch p.src[p.pos] {
		case ' ', '\t', '\n', '\r':
			p.pos++
		default:
			return
		}
	}
}

// failAt reports a named problem at the current position.
func (p *reading) failAt(what string) {
	if p.err != nil {
		return
	}
	line, lineStart := 1, 0
	for i := 0; i < p.pos; i++ {
		if p.src[i] == '\r' && i < p.pos-1 && p.src[i+1] == '\n' {
			i++
		}
		if p.src[i] == '\r' || p.src[i] == '\n' {
			line++
			lineStart = i + 1
		}
	}
	p.err = &ReadError{Message: what + " at position " + strconv.Itoa(p.pos) +
		" (line " + strconv.Itoa(line) + " column " + strconv.Itoa(1+p.pos-lineStart) + ")"}
}

// failToken reports the character at the current position as unexpected.
func (p *reading) failToken() {
	if p.err != nil {
		return
	}
	if p.pos >= len(p.src) {
		p.err = &ReadError{Message: "Unexpected end of JSON input"}
		return
	}
	c := p.src[p.pos]
	switch {
	case c == '-' || (c >= '0' && c <= '9'):
		p.failAt("Unexpected number in JSON")
		return
	case c == '"':
		p.failAt("Unexpected string in JSON")
		return
	}
	whole := FromUnits(p.src)
	switch whole {
	case "NaN", "Infinity", "undefined", "[object Object]":
		p.err = &ReadError{Message: `"` + whole + `" is not valid JSON`}
		return
	}
	const context = 10
	token := FromUnits(p.src[p.pos : p.pos+1])
	n := len(p.src)
	var shown string
	switch {
	case n < 2*context+1:
		shown = `"` + whole + `"`
	case p.pos < context:
		shown = `"` + FromUnits(p.src[:p.pos+context]) + `"...`
	case p.pos < n-context:
		shown = `..."` + FromUnits(p.src[p.pos-context:p.pos+context]) + `"...`
	default:
		shown = `..."` + FromUnits(p.src[p.pos-context:]) + `"`
	}
	p.err = &ReadError{Message: "Unexpected token '" + token + "', " + shown + " is not valid JSON"}
}

func (p *reading) parseValue() any {
	p.skipSpace()
	if p.pos >= len(p.src) {
		p.failToken()
		return nil
	}
	switch c := p.src[p.pos]; {
	case c == '"':
		return p.parseString()
	case c == '-' || (c >= '0' && c <= '9'):
		return p.parseNumber()
	case c == '{':
		return p.parseObject()
	case c == '[':
		return p.parseArray()
	case c == 't':
		if p.literal("true") {
			return true
		}
	case c == 'f':
		if p.literal("false") {
			return false
		}
	case c == 'n':
		p.literal("null")
	default:
		p.failToken()
	}
	return nil
}

func (p *reading) literal(word string) bool {
	for i := 0; i < len(word); i++ {
		if p.pos >= len(p.src) || p.src[p.pos] != uint16(word[i]) {
			p.failToken()
			return false
		}
		p.pos++
	}
	return true
}

func digitUnit(c uint16) bool { return c >= '0' && c <= '9' }

func (p *reading) at() uint16 {
	if p.pos < len(p.src) {
		return p.src[p.pos]
	}
	return 0xFFFF
}

func (p *reading) parseNumber() any {
	start := p.pos
	if p.at() == '-' {
		p.pos++
		if !digitUnit(p.at()) {
			p.failAt("No number after minus sign in JSON")
			return nil
		}
	}
	if p.at() == '0' {
		p.pos++
		if digitUnit(p.at()) {
			p.failAt("Unexpected number in JSON")
			return nil
		}
	} else {
		for digitUnit(p.at()) {
			p.pos++
		}
	}
	if p.at() == '.' {
		p.pos++
		if !digitUnit(p.at()) {
			p.failAt("Unterminated fractional number in JSON")
			return nil
		}
		for digitUnit(p.at()) {
			p.pos++
		}
	}
	if p.at() == 'e' || p.at() == 'E' {
		p.pos++
		if p.at() == '-' || p.at() == '+' {
			p.pos++
		}
		if !digitUnit(p.at()) {
			p.failAt("Exponent part is missing a number in JSON")
			return nil
		}
		for digitUnit(p.at()) {
			p.pos++
		}
	}
	text := make([]byte, p.pos-start)
	for i := range text {
		text[i] = byte(p.src[start+i])
	}
	// The steps above are the grammar of a number: the one error left is a
	// number too large, which is an infinity
	f, _ := strconv.ParseFloat(string(text), 64)
	return f
}

func hexValue(c uint16) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}

func (p *reading) parseString() any {
	p.pos++
	start := p.pos
	var buf []uint16
	for {
		if p.pos >= len(p.src) {
			p.failAt("Unterminated string in JSON")
			return nil
		}
		c := p.src[p.pos]
		switch {
		case c == '"':
			var s string
			if buf == nil {
				s = FromUnits(p.src[start:p.pos])
			} else {
				s = FromUnits(append(buf, p.src[start:p.pos]...))
			}
			p.pos++
			return s
		case c < 0x20:
			p.failAt("Bad control character in string literal in JSON")
			return nil
		case c == '\\':
			buf = append(buf, p.src[start:p.pos]...)
			p.pos++
			if p.pos >= len(p.src) {
				p.failToken()
				return nil
			}
			var out uint16
			switch p.src[p.pos] {
			case '"':
				out = '"'
			case '\\':
				out = '\\'
			case '/':
				out = '/'
			case 'b':
				out = '\b'
			case 'f':
				out = '\f'
			case 'n':
				out = '\n'
			case 'r':
				out = '\r'
			case 't':
				out = '\t'
			case 'u':
				var value uint16
				for i := 0; i < 4; i++ {
					p.pos++
					digit := -1
					if p.pos < len(p.src) {
						digit = hexValue(p.src[p.pos])
					}
					if digit < 0 {
						p.failAt("Bad Unicode escape in JSON")
						return nil
					}
					value = value<<4 | uint16(digit)
				}
				out = value
			default:
				p.failAt("Bad escaped character in JSON")
				return nil
			}
			buf = append(buf, out)
			p.pos++
			start = p.pos
		default:
			p.pos++
		}
	}
}

func (p *reading) parseArray() any {
	if !p.enter() {
		return nil
	}
	defer func() { p.depth-- }()
	p.pos++
	out := []any{}
	p.skipSpace()
	if p.at() == ']' {
		p.pos++
		return out
	}
	for {
		v := p.parseValue()
		if p.err != nil {
			return nil
		}
		out = append(out, v)
		p.skipSpace()
		switch p.at() {
		case ',':
			p.pos++
		case ']':
			p.pos++
			return out
		default:
			p.failAt("Expected ',' or ']' after array element in JSON")
			return nil
		}
	}
}

func (p *reading) parseObject() any {
	if !p.enter() {
		return nil
	}
	defer func() { p.depth-- }()
	p.pos++
	out := p.New()
	p.skipSpace()
	if p.at() == '}' {
		p.pos++
		return out
	}
	if p.at() != '"' {
		p.failAt("Expected property name or '}' in JSON")
		return nil
	}
	for {
		key := p.parseString()
		if p.err != nil {
			return nil
		}
		p.skipSpace()
		if p.at() != ':' {
			p.failAt("Expected ':' after property name in JSON")
			return nil
		}
		p.pos++
		v := p.parseValue()
		if p.err != nil {
			return nil
		}
		out.Set(key.(string), v)
		p.skipSpace()
		switch p.at() {
		case ',':
			p.pos++
			p.skipSpace()
			if p.at() != '"' {
				p.failAt("Expected double-quoted property name in JSON")
				return nil
			}
		case '}':
			p.pos++
			if p.Done != nil {
				p.Done(out)
			}
			return out
		default:
			p.failAt("Expected ',' or '}' after property value in JSON")
			return nil
		}
	}
}

// Units returns the UTF-16 units of s. Half a surrogate pair stands in s as
// the three bytes UTF-8 would give it, and a byte that is no UTF-8 is U+FFFD.
func Units(s string) []uint16 {
	out := make([]uint16, 0, len(s))
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			out = append(out, uint16(c))
			i++
			continue
		}
		if half, ok := halfPair(s[i:]); ok {
			out = append(out, uint16(half))
			i += 3
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		i += size
		if r >= 0x10000 {
			r -= 0x10000
			out = append(out, 0xD800+uint16(r>>10), 0xDC00+uint16(r&0x3FF))
		} else {
			out = append(out, uint16(r))
		}
	}
	return out
}

// FromUnits is the text of UTF-16 units, the other way round.
func FromUnits(u []uint16) string {
	var b strings.Builder
	b.Grow(len(u))
	for i := 0; i < len(u); i++ {
		c := u[i]
		switch {
		case c < 0x80:
			b.WriteByte(byte(c))
		case c >= 0xD800 && c <= 0xDBFF && i+1 < len(u) && u[i+1] >= 0xDC00 && u[i+1] <= 0xDFFF:
			b.WriteRune(0x10000 + (rune(c)-0xD800)<<10 + (rune(u[i+1]) - 0xDC00))
			i++
		case c >= 0xD800 && c <= 0xDFFF:
			b.WriteByte(0xED)
			b.WriteByte(0x80 | byte(c>>6)&0x3F)
			b.WriteByte(0x80 | byte(c)&0x3F)
		default:
			b.WriteRune(rune(c))
		}
	}
	return b.String()
}
