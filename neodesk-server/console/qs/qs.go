// Package qs reads a query string the way the console has always read one,
// with the rules of the qs package the old console used: a parameter that is
// repeated or written with brackets (a=1&a=2, a[]=1, a[x]=1) is a list or an
// object.
//
//	a=1            the text "1"
//	a=1&a=2        the list ["1","2"]
//	a[]=1          the list ["1"]
//	a[1]=x&a[0]=y  the list ["y","x"]
//	a[b][c]=1      the object {"b":{"c":"1"}}
//	a              the text ""
//
// Values are those of package jsjson, whose Text gives what the old routes
// made of such a value: "1,2" for a list, "[object Object]" for an object.
// A route that wants one text asks Text, which refuses the rest.
package qs

import (
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"
)

// The limits of the parser: a list holds 1000 elements before it becomes an
// object, 1000 parameters are read, and 5 levels of brackets.
const (
	arrayLimit     = 1000
	parameterLimit = 1000
	depthLimit     = 5
)

// Of is the query of a request as an object. A byte above 0x7F counts as the
// Latin-1 character with that number, and a "#" ends the query, as Node had
// them.
func Of(r *http.Request) jsjson.Value {
	raw, _, _ := strings.Cut(r.URL.RawQuery, "#")
	return Parse(httpx.Latin1(raw))
}

// ErrNotOneText is Text's answer for a parameter that is a list or an
// object.
var ErrNotOneText = errors.New("not one text")

// Text is a parameter of a query that takes one text, such as the filter of
// a list: its text, and whether the query names it. The error is
// ErrNotOneText for one given twice or with brackets after its name
// (name[]=, name[key]=).
func Text(query jsjson.Value, name string) (text string, given bool, err error) {
	switch v := query.Get(name); v.Kind() {
	case jsjson.Undefined:
		return "", false, nil
	case jsjson.String:
		return v.Str(), true, nil
	}
	return "", true, ErrNotOneText
}

// First is the text of a parameter, and of the first one when the query
// gives it more than once or as a list. It is "" for a missing parameter and
// for an object.
func First(query jsjson.Value, name string) string {
	v := query.Get(name)
	if items := v.Items(); len(items) > 0 {
		v = items[0]
	}
	return v.Str()
}

// Encode writes the parameters of a query out again, as URLSearchParams
// does: each once, form encoded, a list as its elements joined by commas and
// an object as "[object Object]". The error is jsjson.ErrNotPrimitive for a
// value that has no text, an object with a member named toString.
func Encode(query jsjson.Value) (string, error) {
	pairs := make([]string, len(query.Keys()))
	for i, name := range query.Keys() {
		text, err := query.Get(name).Text()
		if err != nil {
			return "", err
		}
		pairs[i] = formEscape.Replace(url.QueryEscape(name) + "=" + url.QueryEscape(text))
	}
	return strings.Join(pairs, "&"), nil
}

// formEscape is where a form's encoding differs from url.QueryEscape.
var formEscape = strings.NewReplacer("%2A", "*", "~", "%7E")

// Parse reads a raw query string as an object of its parameters.
func Parse(raw string) jsjson.Value {
	if raw == "" {
		return jsjson.OfMembers(nil, nil)
	}
	clean := strings.NewReplacer("%5B", "[", "%5b", "[", "%5D", "]", "%5d", "]").Replace(raw)
	parts := strings.Split(clean, "&")
	if len(parts) > parameterLimit {
		parts = parts[:parameterLimit]
	}
	pairs := newObject()
	for _, part := range parts {
		pos := strings.Index(part, "]=")
		if pos == -1 {
			pos = strings.IndexByte(part, '=')
		} else {
			pos++
		}
		var key string
		var val any = ""
		if pos == -1 {
			key = decodePart(part)
		} else {
			key = decodePart(part[:pos])
			val = decodePart(part[pos+1:])
		}
		if existing, seen := pairs.get(key); seen {
			pairs.set(key, combine(existing, val))
		} else {
			pairs.set(key, val)
		}
	}
	// Merging with an object always gives an object
	var result any = objectNode()
	for _, key := range pairs.keys() {
		if key == "" {
			continue
		}
		value, _ := pairs.get(key)
		result = merge(result, build(segments(key), value))
	}
	return plain(result)
}

// object is an object while a query is put together: its members and their
// names as they were added.
type object struct {
	m     map[string]any
	order []string
}

func newObject() *object { return &object{m: map[string]any{}} }

func (o *object) get(key string) (any, bool) {
	v, ok := o.m[key]
	return v, ok
}

func (o *object) set(key string, value any) {
	if _, ok := o.m[key]; !ok {
		o.order = append(o.order, key)
	}
	o.m[key] = value
}

// keys are the names in JavaScript's order.
func (o *object) keys() []string { return jsjson.PropertyOrder(o.order) }

type gap struct{}

// missing marks a place of a list that has no element.
var missing = gap{}

// node is a list or an object while a query is put together. A list
// keeps its elements by index and its length as JavaScript counts it, so
// a gap costs nothing: a[999]=x holds one element of a list of length
// 1000.
type node struct {
	list     bool
	at       map[int]any // a list's elements by index; a gap has no entry
	length   int         // a list's length: one past its highest index
	obj      *object
	overflow bool // a list that outgrew the limit and became an object
	max      float64
	conflict bool // a list made from a value and an object under one key
	cmax     float64
}

func listOf(items ...any) *node {
	n := &node{list: true, at: map[int]any{}}
	for _, v := range items {
		n.push(v)
	}
	return n
}

// put sets a list's element at index i; missing leaves a gap there.
func (n *node) put(i int, v any) {
	if v == missing {
		delete(n.at, i)
	} else {
		n.at[i] = v
	}
	n.length = max(n.length, i+1)
}

// push adds an element at the end of a list.
func (n *node) push(v any) { n.put(n.length, v) }

// item is a list's element at index i, missing for a gap.
func (n *node) item(i int) any {
	if v, ok := n.at[i]; ok {
		return v
	}
	return missing
}

// indexes are the indexes of a list's elements, ascending.
func (n *node) indexes() []int {
	out := make([]int, 0, len(n.at))
	for i := range n.at {
		out = append(out, i)
	}
	slices.Sort(out)
	return out
}

func objectNode() *node { return &node{obj: newObject()} }

func (n *node) has(key string) bool {
	if n.list {
		i, ok := listIndex(key)
		_, has := n.at[i]
		return ok && has
	}
	_, ok := n.obj.get(key)
	return ok
}

func (n *node) get(key string) any {
	if n.list {
		if i, ok := listIndex(key); ok {
			return n.item(i)
		}
		return missing
	}
	if v, ok := n.obj.get(key); ok {
		return v
	}
	return missing
}

func (n *node) set(key string, v any) {
	if !n.list {
		n.obj.set(key, v)
		return
	}
	i, ok := listIndex(key)
	if !ok {
		return
	}
	n.put(i, v)
}

func (n *node) keys() []string {
	if !n.list {
		return n.obj.keys()
	}
	var out []string
	for _, i := range n.indexes() {
		out = append(out, strconv.Itoa(i))
	}
	return out
}

func (n *node) count() int { return len(n.at) }

// listIndex reads a key that is the index of a list's element, written
// without zeros in front.
func listIndex(key string) (int, bool) {
	i, err := strconv.Atoi(key)
	return i, err == nil && i >= 0 && len(key) <= 7 && strconv.Itoa(i) == key
}

// canonicalInt reads key as a whole number when it is written the way
// JavaScript prints that number.
func canonicalInt(key string) (float64, bool) {
	digits := strings.TrimPrefix(key, "-")
	if digits == "" || strings.Trim(digits, "0123456789") != "" {
		return 0, false
	}
	f, err := strconv.ParseFloat(key, 64)
	return f, err == nil && httpx.JSNumberString(f) == key
}

func toObjectNode(list *node) *node {
	out := objectNode()
	for _, i := range list.indexes() {
		out.obj.set(strconv.Itoa(i), list.at[i])
	}
	return out
}

func markOverflow(n *node, max float64) *node {
	n.overflow, n.max = true, max
	return n
}

func markConflict(n *node, max float64) *node {
	n.conflict, n.cmax = true, max
	return n
}

// concat is [].concat(a, b): lists are spread one level.
func concat(parts ...any) *node {
	out := listOf()
	for _, p := range parts {
		out.add(p)
	}
	return out
}

// add puts a value at the end of a list, and of a list its elements.
func (n *node) add(v any) {
	more, ok := v.(*node)
	if !ok || !more.list {
		n.push(v)
		return
	}
	for i, item := range more.at {
		n.at[n.length+i] = item
	}
	n.length += more.length
}

// combine puts a second value under a key that already has one. The list
// that a holds belongs to that key alone, so it grows in place.
func combine(a, b any) any {
	if n, ok := a.(*node); ok && n.overflow {
		values := []any{b}
		if bn, ok := b.(*node); ok && bn.list {
			values = make([]any, bn.length)
			for i := range values {
				values[i] = bn.item(i)
			}
		}
		index := n.max
		for _, v := range values {
			index++
			n.set(httpx.JSNumberString(index), v)
		}
		n.max = index
		return n
	}
	result, ok := a.(*node)
	if !ok || !result.list {
		result = listOf(a)
	}
	result.add(b)
	if result.length > arrayLimit {
		return markOverflow(toObjectNode(result), float64(result.length-1))
	}
	return result
}

// decodePart decodes a key or a value: + is a space, and escapes that do
// not decode to UTF-8 leave the text as it is.
func decodePart(s string) string {
	plain := strings.ReplaceAll(s, "+", " ")
	if decoded, err := url.PathUnescape(plain); err == nil && utf8.ValidString(decoded) {
		return decoded
	}
	return plain
}

func indexFrom(s string, c byte, from int) int {
	if from >= len(s) {
		return -1
	}
	i := strings.IndexByte(s[from:], c)
	if i < 0 {
		return -1
	}
	return from + i
}

// segments cuts a key into its name and its bracketed parts: a[b][] is a,
// [b], []. What lies deeper than the limit stays one part.
func segments(key string) []string {
	var out []string
	first := strings.IndexByte(key, '[')
	parent := key
	if first >= 0 {
		parent = key[:first]
	}
	if parent != "" {
		out = append(out, parent)
	}
	open := first
	collected := 0
	for open >= 0 && collected < depthLimit {
		level := 1
		closeAt := -1
		for i := open + 1; i < len(key) && closeAt < 0; i++ {
			switch key[i] {
			case '[':
				level++
			case ']':
				level--
				if level == 0 {
					closeAt = i
				}
			}
		}
		if closeAt < 0 {
			return append(out, "["+key[open:]+"]")
		}
		out = append(out, key[open:closeAt+1])
		collected++
		open = indexFrom(key, '[', closeAt+1)
	}
	if open >= 0 {
		out = append(out, "["+key[open:]+"]")
	}
	return out
}

func stripBrackets(segment string) string {
	if len(segment) >= 2 && segment[0] == '[' && segment[len(segment)-1] == ']' {
		return segment[1 : len(segment)-1]
	}
	return segment
}

// build wraps a value in the lists and objects its key asks for.
func build(chain []string, leaf any) any {
	for i := len(chain) - 1; i >= 0; i-- {
		root := chain[i]
		if root == "[]" {
			if n, ok := leaf.(*node); !ok || !n.overflow {
				leaf = combine(listOf(), leaf)
			}
			continue
		}
		obj := objectNode()
		clean := stripBrackets(root)
		index, isIndex := canonicalInt(clean)
		isIndex = isIndex && root != clean && index >= 0
		switch {
		case isIndex && index < arrayLimit:
			obj = listOf()
			obj.set(clean, leaf)
		case isIndex:
			obj.set(clean, leaf)
			markOverflow(obj, index)
		case clean != "__proto__":
			obj.set(clean, leaf)
		}
		leaf = obj
	}
	return leaf
}

func present(v any) bool {
	if s, ok := v.(string); ok {
		return s != ""
	}
	return v != nil && v != missing
}

// merge puts source into target, as the parser does for two keys that
// lead to the same place.
func merge(target, source any) any {
	if !present(source) {
		return target
	}
	src, sourceIsNode := source.(*node)
	tgt, targetIsNode := target.(*node)
	if !sourceIsNode {
		switch {
		case targetIsNode && tgt.list:
			next := tgt.length
			if tgt.count() >= arrayLimit {
				return markOverflow(toObjectNode(concat(tgt, source)), float64(next))
			}
			tgt.set(strconv.Itoa(next), source)
		case targetIsNode:
			switch {
			case tgt.overflow:
				tgt.max++
				tgt.set(httpx.JSNumberString(tgt.max), source)
			case tgt.conflict:
				tgt.cmax++
				tgt.set(httpx.JSNumberString(tgt.cmax), source)
			default:
				return markConflict(listOf(target, source), 1)
			}
		default:
			return listOf(target, source)
		}
		return target
	}
	if !targetIsNode {
		if src.overflow {
			result := objectNode()
			result.set("0", target)
			for _, k := range src.keys() {
				old, ok := httpx.ParseJSInt(k)
				name := "NaN"
				if ok {
					name = httpx.JSNumberString(old + 1)
				}
				result.set(name, src.get(k))
			}
			return markOverflow(result, src.max+1)
		}
		combined := concat(listOf(target), source)
		if combined.length > arrayLimit {
			return markOverflow(toObjectNode(combined), float64(combined.length-1))
		}
		return combined
	}
	mergeTarget := tgt
	if tgt.list && !src.list {
		mergeTarget = toObjectNode(tgt)
		if tgt.conflict {
			markConflict(mergeTarget, float64(tgt.length-1))
		}
	}
	if tgt.list && src.list {
		for _, i := range src.indexes() {
			item := src.at[i]
			key := strconv.Itoa(i)
			if tgt.has(key) {
				_, a := tgt.at[i].(*node)
				_, b := item.(*node)
				if a && b {
					tgt.at[i] = merge(tgt.at[i], item)
				} else {
					tgt.push(item)
				}
			} else {
				tgt.set(key, item)
			}
		}
		if tgt.count() > arrayLimit {
			return markOverflow(toObjectNode(tgt), float64(tgt.length-1))
		}
		return tgt
	}
	acc := mergeTarget
	for _, key := range src.keys() {
		value := src.get(key)
		if acc.has(key) {
			acc.set(key, merge(acc.get(key), value))
		} else {
			acc.set(key, value)
		}
		if src.overflow && !acc.overflow {
			max := src.max
			for _, k := range acc.keys() {
				if n, ok := canonicalInt(k); ok && n > max {
					max = n
				}
			}
			markOverflow(acc, max)
		}
		n, isInt := canonicalInt(key)
		if acc.overflow && isInt && n >= 0 && n > acc.max {
			acc.max = n
		}
		if acc.conflict && isInt && n > acc.cmax {
			acc.cmax = n
		}
	}
	return acc
}

// plain turns the finished tree into a value, dropping the gaps of lists.
func plain(v any) jsjson.Value {
	n, ok := v.(*node)
	if !ok {
		text, _ := v.(string)
		return jsjson.OfText(text)
	}
	if n.list {
		items := make([]jsjson.Value, 0, len(n.at))
		for _, i := range n.indexes() {
			items = append(items, plain(n.at[i]))
		}
		return jsjson.OfList(items...)
	}
	members := make(map[string]jsjson.Value, len(n.obj.m))
	for key, member := range n.obj.m {
		members[key] = plain(member)
	}
	return jsjson.OfMembers(n.obj.order, members)
}
