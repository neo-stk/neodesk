package encode

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
)

// leaf is one value of the line by its dotted path.
type leaf struct {
	path  string
	s     string
	n     int64
	isNum bool
	order int // place in the field table
}

// line collects the values of one event and writes them in the field
// table's order.
type line struct {
	leaves map[string]*leaf
	// cutSome marks a line that lost something before encode: custom
	// fields past MaxCustomFields
	cutSome bool
}

func newLine() *line { return &line{leaves: map[string]*leaf{}} }

// order is each path's place in the field table; the custom device
// fields share the place of their wildcard and sort by key after it.
var order = func() map[string]int {
	m := map[string]int{}
	for i, f := range catalogue.Fields() {
		m[f.Path] = i
	}
	return m
}()

func orderOf(path string) int {
	if i, ok := order[path]; ok {
		return i
	}
	if strings.HasPrefix(path, "neodesk.device.fields.") {
		return order[catalogue.FieldsWildcard]
	}
	return len(order) // Check refuses it; the encoder never writes one
}

// str sets a text value, cleaned (clean) and without white space around
// it; an empty one is left out and leaves a value set before as it is.
func (l *line) str(path, v string) {
	v = strings.TrimSpace(clean(v))
	if v == "" {
		return
	}
	l.leaves[path] = &leaf{path: path, s: v, order: orderOf(path)}
}

// num sets a number.
func (l *line) num(path string, n int64) {
	l.leaves[path] = &leaf{path: path, n: n, isNum: true, order: orderOf(path)}
}

// clean makes text fit for the line: bytes that are not UTF-8 become
// U+FFFD, control characters a space. Line feeds and tabs stay; the JSON
// escapes them, so the line stays one line. Wazuh cuts a decoded value
// at a NUL and drops a line with a raw one, so none goes out.
func clean(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "�")
	}
	ok := true
	for _, r := range s {
		if control(r) {
			ok = false
			break
		}
	}
	if ok {
		return s
	}
	return strings.Map(func(r rune) rune {
		if control(r) {
			return ' '
		}
		return r
	}, s)
}

// control reports the C0 and C1 control characters and DEL, but for line
// feed and tab.
func control(r rune) bool {
	return (r < 0x20 && r != '\n' && r != '\t') || r == 0x7f || (r >= 0x80 && r <= 0x9f)
}

func empty(s string) bool { return strings.TrimSpace(s) == "" }

// giveWay is the order in which texts are cut when a line would reach
// catalogue.MaxLine: the long free texts first, then the custom device
// fields, then shorter descriptive texts. Each is cut as far as needed,
// to nothing if it has to.
var giveWay = []string{
	"neodesk.audit.details",
	"neodesk.event.message",
	"neodesk.alert.message",
	catalogue.FieldsWildcard,
	"neodesk.ticket.title",
	"neodesk.event.subject",
	"neodesk.event.reason",
	"neodesk.alert.rule_name",
	"neodesk.task.name",
	"neodesk.file.path",
	"neodesk.file.name",
	"neodesk.actor.user_agent",
	"neodesk.actor.full_name",
	"neodesk.session.from_name",
	"neodesk.target_user.name",
	"neodesk.org.name",
}

// fixed are the values that are never cut: what the rules match on and
// what identifies the event and the audit entry. A line that is too long
// with only these left is refused.
var fixed = map[string]bool{
	"integration":             true,
	"neodesk.event.id":        true,
	"neodesk.event.type":      true,
	"neodesk.event.category":  true,
	"neodesk.event.action":    true,
	"neodesk.event.time":      true,
	"neodesk.audit.action":    true,
	"neodesk.audit.hash":      true,
	"neodesk.audit.prev_hash": true,
}

// keepIdentifying is how much of every other text survives: ids, names,
// addresses and links are cut to no less than this many bytes, never
// left out.
const keepIdentifying = 256

const ellipsis = "…"

// encode writes the line, every value at most MaxValue bytes and the
// line cut under catalogue.MaxLine when it has to be, with
// event.truncated set when anything was cut.
func (l *line) encode() ([]byte, error) {
	for _, k := range l.sorted() {
		if k.isNum || len(k.s) <= MaxValue {
			continue
		}
		if fixed[k.path] || limited(k.path) {
			return nil, &FinalError{Path: k.path,
				Reason: fmt.Sprintf("%d bytes, more than the %d a value may have, and it is never cut", len(k.s), MaxValue)}
		}
		k.s = strings.TrimSpace(cutUTF8(k.s, MaxValue-len(ellipsis))) + ellipsis
		l.cutSome = true
	}
	if l.cutSome {
		l.str("neodesk.event.truncated", "yes")
	}
	b := l.marshal()
	if len(b) < catalogue.MaxLine {
		return b, nil
	}
	l.str("neodesk.event.truncated", "yes")
	size := len(l.marshal())
	if l.fixedSize() >= catalogue.MaxLine {
		return nil, &FinalError{Reason: "the line stays over the limit with every text cut"}
	}
	// size follows each cut by arithmetic; the line is written again only
	// when it should fit
	for _, p := range l.cutOrder() {
		over := size - (catalogue.MaxLine - 1)
		if over <= 0 {
			break
		}
		floor := keepIdentifying
		if p.giveWay {
			floor = 0
		}
		size -= l.cut(p.path, over, floor)
		if size < catalogue.MaxLine {
			size = len(l.marshal())
		}
	}
	b = l.marshal()
	if len(b) >= catalogue.MaxLine {
		return nil, &FinalError{Reason: "the line stays over the limit with every text cut"}
	}
	return b, nil
}

// fixedSize is about how long the line is with every text that may be
// cut at its shortest: the values that are never cut, the numbers, and
// keepIdentifying bytes of the rest. It is a lower bound; above the
// limit no cut can help.
func (l *line) fixedSize() int {
	n := 0
	for _, k := range l.leaves {
		switch {
		case k.isNum:
			n += 22
		case fixed[k.path] || limited(k.path):
			n += escapedLen(k.s)
		case !l.givesWay(k.path):
			n += min(escapedLen(k.s), keepIdentifying)
		}
	}
	return n
}

func (l *line) givesWay(path string) bool {
	if strings.HasPrefix(path, "neodesk.device.fields.") {
		return true
	}
	for _, p := range giveWay {
		if p == path {
			return true
		}
	}
	return false
}

type cutStep struct {
	path    string
	giveWay bool
}

// cutOrder is giveWay with the custom fields by key, then every other
// text that may be cut, in the field table's order.
func (l *line) cutOrder() []cutStep {
	var out []cutStep
	seen := map[string]bool{}
	for _, p := range giveWay {
		if p == catalogue.FieldsWildcard {
			for _, k := range l.sorted() {
				if strings.HasPrefix(k.path, "neodesk.device.fields.") {
					out = append(out, cutStep{k.path, true})
					seen[k.path] = true
				}
			}
			continue
		}
		out = append(out, cutStep{p, true})
		seen[p] = true
	}
	for _, k := range l.sorted() {
		if k.isNum || seen[k.path] || fixed[k.path] || limited(k.path) {
			continue
		}
		out = append(out, cutStep{k.path, false})
	}
	return out
}

// limited reports a field with a fixed list of values, which a cut would
// break.
func limited(path string) bool { return limitedFields[path] }

var limitedFields = func() map[string]bool {
	m := map[string]bool{}
	for _, f := range catalogue.Fields() {
		if len(f.Values) > 0 {
			m[f.Path] = true
		}
	}
	return m
}()

// cut shortens the text at path so that the line gets at least over
// bytes shorter, down to floor bytes of the text, with an ellipsis at the
// end; to nothing when floor is 0 and nothing would be left. Lengths are
// counted as the line writes them, escapes included. It returns how many
// bytes the line lost, at least: a value left out also takes its key
// with it.
func (l *line) cut(path string, over, floor int) int {
	k := l.leaves[path]
	if k == nil || k.isNum {
		return 0
	}
	was := escapedLen(k.s)
	budget := was - over - len(ellipsis)
	keep := 0
	for keep < len(k.s) && budget-escapedByte(k.s[keep]) >= 0 {
		budget -= escapedByte(k.s[keep])
		keep++
	}
	if keep < floor {
		keep = floor
	}
	if keep >= len(k.s) {
		return 0
	}
	s := cutUTF8(k.s, keep)
	if keep <= 0 || empty(s) {
		delete(l.leaves, path)
		// the value, its quotes, its key with quotes and colon, a comma
		return was + 2 + len(path[strings.LastIndexByte(path, '.')+1:]) + 4
	}
	k.s = s + ellipsis
	return was - escapedLen(k.s)
}

// escapedByte is how many bytes appendString writes for the byte c.
func escapedByte(c byte) int {
	switch {
	case c == '"', c == '\\', c == '\n', c == '\t':
		return 2
	case c < 0x20:
		return 6
	}
	return 1
}

func escapedLen(s string) int {
	n := 0
	for i := 0; i < len(s); i++ {
		n += escapedByte(s[i])
	}
	return n
}

// cutUTF8 is the longest start of s of at most n bytes that ends on a
// character boundary.
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func (l *line) sorted() []*leaf {
	out := make([]*leaf, 0, len(l.leaves))
	for _, k := range l.leaves {
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].order != out[j].order {
			return out[i].order < out[j].order
		}
		return out[i].path < out[j].path
	})
	return out
}

// node is an object of the line or a value in it.
type node struct {
	key  string
	leaf *leaf
	kids []*node
}

func (n *node) child(key string) *node {
	for _, c := range n.kids {
		if c.key == key {
			return c
		}
	}
	c := &node{key: key}
	n.kids = append(n.kids, c)
	return c
}

// marshal writes the values as one JSON object, in the field table's
// order, so the same event always gives the same bytes.
func (l *line) marshal() []byte {
	root := &node{}
	for _, k := range l.sorted() {
		n := root
		for _, part := range strings.Split(k.path, ".") {
			n = n.child(part)
		}
		n.leaf = k
	}
	b := make([]byte, 0, 1024)
	return writeNode(b, root)
}

func writeNode(b []byte, n *node) []byte {
	if n.leaf != nil {
		if n.leaf.isNum {
			return strconv.AppendInt(b, n.leaf.n, 10)
		}
		return appendString(b, n.leaf.s)
	}
	b = append(b, '{')
	for i, c := range n.kids {
		if i > 0 {
			b = append(b, ',')
		}
		b = appendString(b, c.key)
		b = append(b, ':')
		b = writeNode(b, c)
	}
	return append(b, '}')
}

const hexDigits = "0123456789abcdef"

// appendString writes s as a JSON string. s is valid UTF-8 (clean); only
// the quote, the backslash and control characters are escaped.
func appendString(b []byte, s string) []byte {
	b = append(b, '"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"':
			b = append(b, '\\', '"')
		case c == '\\':
			b = append(b, '\\', '\\')
		case c == '\n':
			b = append(b, '\\', 'n')
		case c == '\t':
			b = append(b, '\\', 't')
		case c < 0x20:
			b = append(b, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xf])
		default:
			b = append(b, c)
		}
	}
	return append(b, '"')
}

// text reads a value as text: text as it is, a number as its digits.
// true, false, null, lists and objects are no text.
func text(v any) (string, bool) {
	switch v := v.(type) {
	case string:
		return v, true
	case json.Number:
		return v.String(), true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return "", false
		}
		return strconv.FormatFloat(v, 'f', -1, 64), true
	case int:
		return strconv.Itoa(v), true
	case int64:
		return strconv.FormatInt(v, 10), true
	}
	return "", false
}

// maxSafe is the largest whole number Wazuh, which reads numbers as
// doubles, holds exactly.
const maxSafe = 1 << 53

// errNotANumber is a value that looks like a number but isn't a whole
// number Wazuh can hold.
var errNotANumber = errors.New("not a whole number between -2^53 and 2^53")

// number reads a value as a whole number: a JSON number without a
// fraction, or text of one ("754"), between -2^53 and 2^53. ok is false
// for a value that is no number at all (true, null, a list, other text):
// a number that isn't known, left out. err is errNotANumber for a number
// that isn't whole or is too big: written as it is it would change.
func number(v any) (n int64, ok bool, err error) {
	var digits string
	switch v := v.(type) {
	case json.Number:
		digits = v.String()
	case string:
		digits = strings.TrimSpace(v)
		if _, perr := strconv.ParseFloat(digits, 64); perr != nil {
			return 0, false, nil
		}
	case float64:
		if v != math.Trunc(v) || math.Abs(v) > maxSafe {
			return 0, true, errNotANumber
		}
		return int64(v), true, nil
	case int:
		digits = strconv.Itoa(v)
	case int64:
		digits = strconv.FormatInt(v, 10)
	default:
		return 0, false, nil
	}
	n, perr := strconv.ParseInt(digits, 10, 64)
	if perr != nil || n > maxSafe || n < -maxSafe {
		return 0, true, errNotANumber
	}
	return n, true, nil
}
