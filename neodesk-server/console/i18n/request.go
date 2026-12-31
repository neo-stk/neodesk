package i18n

import (
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// CookieName is the cookie that remembers the console language.
const CookieName = "neodesk_lang"

// cookieMaxAge is one year in seconds.
const cookieMaxAge = 365 * 24 * 60 * 60

// ErrNotText is the failure for a value that JavaScript cannot turn into
// text. Its text is the TypeError's message.
var ErrNotText = errors.New("Cannot convert object to primitive value")

// PickLanguage returns the language of a request.
//
// query and cookie are the lang query parameter and the language cookie,
// "" when they are not given. The first of query, the signed-in user's
// preferred language, cookie and the Accept-Language header that names a
// language (has says yes) is taken, else the default language. A value
// that names none gives way to the next: a wrong ?lang= or a stale cookie
// does not hide the cookie or the header after it.
//
// Accept-Language is read loosely: entries sorted by q (missing q is 1,
// an unreadable q compares equal to everything, as in JavaScript), and for
// each entry first the full tag, case-sensitive ("zh-TW"), then the part
// before the first dash ("zh").
func PickLanguage(has func(string) bool, query, preferred, cookie, acceptLanguage, defaultLang string) string {
	for _, lang := range []string{query, preferred, cookie} {
		if lang != "" && has(lang) {
			return lang
		}
	}
	if lang := acceptedLanguage(has, acceptLanguage); lang != "" {
		return lang
	}
	return defaultLang
}

// Selection is the language of a request and the cookie to set for it.
type Selection struct {
	// Lang is the request language.
	Lang string
	// SetCookie is the Set-Cookie header value to add, or empty. The
	// cookie is set when ?lang= names a language.
	SetCookie string
}

// RequestLanguage picks the language for r. preferred is the signed-in
// user's stored language, empty when there is none or nobody is signed in.
// now is the time the cookie's expiry is counted from.
func (b *Bundle) RequestLanguage(r *http.Request, preferred string, now time.Time) Selection {
	query := QueryLanguage(r.URL.RawQuery)
	cookie := CookieLanguage(strings.Join(r.Header.Values("Cookie"), "; "))
	accept := strings.Join(r.Header.Values("Accept-Language"), ", ")
	sel := Selection{Lang: PickLanguage(b.Has, query, preferred, cookie, accept, b.DefaultLang)}
	if query != "" && b.Has(query) {
		sel.SetCookie = LangCookie(query, false, now)
	}
	return sel
}

// BrowserLanguage is the language the browser asks the console for, left
// aside any account: the language cookie (set when someone picks a
// language on a page), else the Accept-Language header. "" when neither
// names a language the console has.
func (b *Bundle) BrowserLanguage(r *http.Request) string {
	cookie := CookieLanguage(strings.Join(r.Header.Values("Cookie"), "; "))
	accept := strings.Join(r.Header.Values("Accept-Language"), ", ")
	return PickLanguage(b.Has, "", "", cookie, accept, "")
}

// LangCookie formats the Set-Cookie value for the language cookie in
// Express's attribute order: one year, path /, readable by scripts,
// SameSite=Lax, and Secure when secure is set.
func LangCookie(value string, secure bool, now time.Time) string {
	out := CookieName + "=" + encodeURIComponent(value) +
		"; Max-Age=" + strconv.Itoa(cookieMaxAge) +
		"; Path=/; Expires=" + now.Add(cookieMaxAge*time.Second).UTC().Format(http.TimeFormat)
	if secure {
		out += "; Secure"
	}
	return out + "; SameSite=Lax"
}

// encodeURIComponent escapes every byte except A-Z a-z 0-9 - _ . ! ~ * ' ( ).
func encodeURIComponent(s string) string {
	const upper = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-_.!~*'()", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(upper[c>>4])
		b.WriteByte(upper[c&0xF])
	}
	return b.String()
}

// decodeURIComponent decodes %XX sequences that form valid UTF-8. ok is
// false where JavaScript throws a URIError.
func decodeURIComponent(s string) (string, bool) {
	if !strings.Contains(s, "%") {
		return s, true
	}
	var b strings.Builder
	for i := 0; i < len(s); {
		if s[i] != '%' {
			b.WriteByte(s[i])
			i++
			continue
		}
		first, ok := percentByte(s, i)
		if !ok {
			return "", false
		}
		i += 3
		if first < 0x80 {
			b.WriteByte(first)
			continue
		}
		n := 0
		switch {
		case first&0xE0 == 0xC0:
			n = 2
		case first&0xF0 == 0xE0:
			n = 3
		case first&0xF8 == 0xF0:
			n = 4
		default:
			return "", false
		}
		seq := []byte{first}
		for len(seq) < n {
			next, ok := percentByte(s, i)
			if !ok || next&0xC0 != 0x80 {
				return "", false
			}
			seq = append(seq, next)
			i += 3
		}
		if r, size := utf8.DecodeRune(seq); r == utf8.RuneError || size != n {
			return "", false
		}
		b.Write(seq)
	}
	return b.String(), true
}

func percentByte(s string, i int) (byte, bool) {
	if i+2 >= len(s) || s[i] != '%' {
		return 0, false
	}
	hi, lo := hexValue(uint16(s[i+1])), hexValue(uint16(s[i+2]))
	if hi < 0 || lo < 0 {
		return 0, false
	}
	return byte(hi<<4 | lo), true
}

// --- the cookie ---

// maxJSONCookie is the longest j: cookie value that is read as JSON. A
// language code is at most 17 characters, so even written with an escape
// for every character it fits.
const maxJSONCookie = 256

// CookieLanguage reads the language cookie from a Cookie header the way
// cookie-parser reads it: the first cookie of that name counts, quotes around
// the value are dropped, percent escapes are decoded when they are valid,
// and a value starting with j: is read as JSON when that gives a true
// value. Only a string counts: for a cookie that is JSON of anything else
// (j:["de"], j:5) it returns "", as for a cookie that is not there.
func CookieLanguage(header string) string {
	raw, ok := cookieValue(latin1(header), len(header), CookieName)
	if !ok {
		return ""
	}
	if strings.HasPrefix(raw, "j:") && len(raw) <= maxJSONCookie {
		if v, err := parseJSON(raw[2:]); err == nil && truthy(v) {
			text, _ := v.(string)
			return text
		}
	}
	return raw
}

func cookieValue(str string, length int, name string) (string, bool) {
	if length < 2 {
		return "", false
	}
	n := len(str)
	index := 0
	for {
		eq := indexFrom(str, '=', index)
		if eq == -1 {
			break
		}
		end := indexFrom(str, ';', index)
		if end == -1 {
			end = n
		} else if eq > end {
			index = strings.LastIndexByte(str[:eq], ';') + 1
			continue
		}
		keyStart := cookieStart(str, index, eq)
		keyEnd := cookieEnd(str, eq, keyStart)
		if str[keyStart:keyEnd] == name {
			valStart := cookieStart(str, eq+1, end)
			valEnd := cookieEnd(str, end, valStart)
			if valStart < n && valEnd >= 1 && str[valStart] == '"' && str[valEnd-1] == '"' {
				valStart++
				valEnd--
			}
			val := ""
			if valStart < valEnd {
				val = str[valStart:valEnd]
			}
			if decoded, ok := decodeURIComponent(val); ok {
				val = decoded
			}
			return val, true
		}
		index = end + 1
		if index >= n {
			break
		}
	}
	return "", false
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

func cookieStart(s string, index, max int) int {
	for {
		if index >= len(s) || (s[index] != ' ' && s[index] != '\t') {
			return index
		}
		index++
		if index >= max {
			return max
		}
	}
}

func cookieEnd(s string, index, min int) int {
	for index > min {
		index--
		if s[index] != ' ' && s[index] != '\t' {
			return index + 1
		}
	}
	return min
}

// --- Accept-Language ---

type acceptEntry struct {
	raw, code string
	q         float64
}

func jsTrim(s string) string { return strings.TrimFunc(s, httpx.IsJSSpace) }

// acceptedLanguage returns the first language of an Accept-Language header
// that has knows, or "".
func acceptedLanguage(has func(string) bool, header string) string {
	if header == "" {
		return ""
	}
	var list []acceptEntry
	for _, item := range strings.Split(latin1(header), ",") {
		parts := strings.Split(jsTrim(item), ";")
		raw := jsTrim(parts[0])
		code, _, _ := strings.Cut(raw, "-")
		q := 1.0
		if len(parts) > 1 && parts[1] != "" {
			q = math.NaN()
			if _, value, found := strings.Cut(parts[1], "="); found {
				value, _, _ = strings.Cut(value, "=")
				q = parseFloat(value)
			}
		}
		list = append(list, acceptEntry{raw, code, q})
	}
	v8Sort(list, func(a, b acceptEntry) float64 {
		d := b.q - a.q
		if math.IsNaN(d) {
			return 0
		}
		return d
	})
	for _, e := range list {
		if has(e.raw) {
			return e.raw
		}
		if alt := regionalLanguage(e.raw); alt != "" && has(alt) {
			return alt
		}
		if has(e.code) {
			return e.code
		}
	}
	return ""
}

// regionalLanguage is the console language a browser tag means when the
// tag itself names none: Traditional Chinese for zh-Hant and the regions
// that write it (zh-HK, zh-MO, zh-Hant-TW), Simplified for zh-Hans,
// Norwegian Bokmål for no and nn, and the tag in the files' spelling
// (ZH-TW, DE) otherwise. "" when there is nothing to add.
func regionalLanguage(tag string) string {
	parts := strings.Split(strings.ToLower(tag), "-")
	lang, subtags := parts[0], parts[1:]
	switch lang {
	case "zh":
		for _, s := range subtags {
			switch s {
			case "hant", "tw", "hk", "mo":
				return "zh-TW"
			case "hans", "cn", "sg":
				return "zh"
			}
		}
	case "no", "nn":
		return "nb"
	}
	if len(subtags) == 1 && len(subtags[0]) == 2 {
		return lang + "-" + strings.ToUpper(subtags[0])
	}
	return lang
}

// parseFloat is JavaScript's parseFloat: the longest prefix that reads as
// a decimal number after leading white space, NaN when there is none.
func parseFloat(s string) float64 {
	s = strings.TrimLeftFunc(s, httpx.IsJSSpace)
	i := 0
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	if strings.HasPrefix(s[i:], "Infinity") {
		if s[0] == '-' {
			return math.Inf(-1)
		}
		return math.Inf(1)
	}
	digits := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
		digits++
	}
	if i < len(s) && s[i] == '.' {
		j := i + 1
		for j < len(s) && s[j] >= '0' && s[j] <= '9' {
			j++
			digits++
		}
		if digits > 0 {
			i = j
		}
	}
	if digits == 0 {
		return math.NaN()
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		j := i + 1
		if j < len(s) && (s[j] == '+' || s[j] == '-') {
			j++
		}
		if j < len(s) && s[j] >= '0' && s[j] <= '9' {
			for j < len(s) && s[j] >= '0' && s[j] <= '9' {
				j++
			}
			i = j
		}
	}
	f, _ := strconv.ParseFloat(s[:i], 64)
	return f
}

// --- the query parameter ---

// QueryLanguage reads the lang parameter from a raw query string the way
// Express's query parser (qs) reads it. Repeated and bracketed parameters
// (lang=a&lang=b, lang[]=a, lang[0]=a, lang[x]=a) make a list or an
// object there; only a string counts, so for those it returns "", as for a
// parameter that is not there.
func QueryLanguage(rawQuery string) string {
	text, _ := qsParam(rawQuery, "lang").(string)
	return text
}

const (
	qsArrayLimit     = 1000
	qsParameterLimit = 1000
	qsDepth          = 5
)

// qsNode is a list or an object while the query is put together.
type qsNode struct {
	list     bool
	at       map[int]any // a list's elements by index; a gap has no entry
	length   int         // a list's length: one past its highest index
	obj      *Object
	overflow bool // a list that outgrew the limit and became an object
	max      float64
	conflict bool // a list made from a value and an object under one key
	cmax     float64
}

func qsList(items ...any) *qsNode {
	n := &qsNode{list: true, at: map[int]any{}}
	for _, v := range items {
		n.push(v)
	}
	return n
}

// put sets a list's element at index i; undefined leaves a gap there.
func (n *qsNode) put(i int, v any) {
	if v == undefined {
		delete(n.at, i)
	} else {
		n.at[i] = v
	}
	n.length = max(n.length, i+1)
}

// push adds an element at the end of a list.
func (n *qsNode) push(v any) { n.put(n.length, v) }

// item is a list's element at index i, undefined for a gap.
func (n *qsNode) item(i int) any {
	if v, ok := n.at[i]; ok {
		return v
	}
	return undefined
}

// indexes are the indexes of a list's elements, ascending.
func (n *qsNode) indexes() []int {
	out := make([]int, 0, len(n.at))
	for i := range n.at {
		out = append(out, i)
	}
	slices.Sort(out)
	return out
}

func qsObject() *qsNode { return &qsNode{obj: NewObject()} }

func (n *qsNode) has(key string) bool {
	if n.list {
		i, ok := listIndex(key)
		_, has := n.at[i]
		return ok && has
	}
	_, ok := n.obj.Get(key)
	return ok
}

func (n *qsNode) get(key string) any {
	if n.list {
		if i, ok := listIndex(key); ok {
			return n.item(i)
		}
		return undefined
	}
	if v, ok := n.obj.Get(key); ok {
		return v
	}
	return undefined
}

func (n *qsNode) set(key string, v any) {
	if !n.list {
		n.obj.Set(key, v)
		return
	}
	i, ok := listIndex(key)
	if !ok {
		return
	}
	n.put(i, v)
}

func (n *qsNode) keys() []string {
	if !n.list {
		return append([]string(nil), n.obj.Keys()...)
	}
	var out []string
	for _, i := range n.indexes() {
		out = append(out, strconv.Itoa(i))
	}
	return out
}

func (n *qsNode) count() int { return len(n.at) }

func listIndex(key string) (int, bool) {
	if !isArrayIndex(key) || len(key) > 7 {
		return 0, false
	}
	i, _ := strconv.Atoi(key)
	return i, true
}

// canonicalInt reads key as a whole number when it is written the way
// JavaScript prints that number.
func canonicalInt(key string) (float64, bool) {
	digits := strings.TrimPrefix(key, "-")
	if digits == "" || (len(digits) > 1 && digits[0] == '0') || key == "-0" {
		return 0, false
	}
	for i := 0; i < len(digits); i++ {
		if digits[i] < '0' || digits[i] > '9' {
			return 0, false
		}
	}
	f, err := strconv.ParseFloat(key, 64)
	if err != nil || numberString(f) != key {
		return 0, false
	}
	return f, true
}

func qsToObject(list *qsNode) *qsNode {
	out := qsObject()
	for _, i := range list.indexes() {
		out.obj.Set(strconv.Itoa(i), list.at[i])
	}
	return out
}

func qsOverflow(n *qsNode, max float64) *qsNode {
	n.overflow, n.max = true, max
	return n
}

func qsConflict(n *qsNode, max float64) *qsNode {
	n.conflict, n.cmax = true, max
	return n
}

// qsConcat is [].concat(a, b): lists are spread one level.
func qsConcat(parts ...any) *qsNode {
	out := qsList()
	for _, p := range parts {
		if n, ok := p.(*qsNode); ok && n.list {
			for i, v := range n.at {
				out.at[out.length+i] = v
			}
			out.length += n.length
		} else {
			out.push(p)
		}
	}
	return out
}

func qsCombine(a, b any) any {
	if n, ok := a.(*qsNode); ok && n.overflow {
		values := []any{b}
		if bn, ok := b.(*qsNode); ok && bn.list {
			values = make([]any, bn.length)
			for i := range values {
				values[i] = bn.item(i)
			}
		}
		index := n.max
		for _, v := range values {
			index++
			n.set(numberString(index), v)
		}
		n.max = index
		return n
	}
	result := qsConcat(a, b)
	if result.length > qsArrayLimit {
		return qsOverflow(qsToObject(result), float64(result.length-1))
	}
	return result
}

func qsDecode(s string) string {
	plain := strings.ReplaceAll(s, "+", " ")
	if !strings.Contains(s, "%") {
		return plain
	}
	if decoded, ok := decodeURIComponent(plain); ok {
		return decoded
	}
	return plain
}

func qsSegments(key string) []string {
	var segments []string
	first := strings.IndexByte(key, '[')
	parent := key
	if first >= 0 {
		parent = key[:first]
	}
	if parent != "" {
		segments = append(segments, parent)
	}
	open := first
	collected := 0
	for open >= 0 && collected < qsDepth {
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
			return append(segments, "["+key[open:]+"]")
		}
		segments = append(segments, key[open:closeAt+1])
		collected++
		open = indexFrom(key, '[', closeAt+1)
	}
	if open >= 0 {
		segments = append(segments, "["+key[open:]+"]")
	}
	return segments
}

func qsStrip(segment string) string {
	if len(segment) >= 2 && segment[0] == '[' && segment[len(segment)-1] == ']' {
		return segment[1 : len(segment)-1]
	}
	return segment
}

// qsBuild wraps a value in the lists and objects its key asks for.
func qsBuild(chain []string, leaf any) any {
	for i := len(chain) - 1; i >= 0; i-- {
		root := chain[i]
		if root == "[]" {
			if n, ok := leaf.(*qsNode); !ok || !n.overflow {
				leaf = qsCombine(qsList(), leaf)
			}
			continue
		}
		obj := qsObject()
		clean := qsStrip(root)
		index, isIndex := canonicalInt(clean)
		isIndex = isIndex && root != clean && index >= 0
		switch {
		case isIndex && index < qsArrayLimit:
			obj = qsList()
			obj.set(clean, leaf)
		case isIndex:
			obj.set(clean, leaf)
			qsOverflow(obj, index)
		case clean != "__proto__":
			obj.set(clean, leaf)
		}
		leaf = obj
	}
	return leaf
}

func qsTruthy(v any) bool {
	if s, ok := v.(string); ok {
		return s != ""
	}
	return v != nil && v != undefined
}

func qsMerge(target, source any) any {
	if !qsTruthy(source) {
		return target
	}
	src, sourceIsNode := source.(*qsNode)
	tgt, targetIsNode := target.(*qsNode)
	if !sourceIsNode {
		switch {
		case targetIsNode && tgt.list:
			next := tgt.length
			if tgt.count() >= qsArrayLimit {
				return qsOverflow(qsToObject(qsConcat(tgt, source)), float64(next))
			}
			tgt.set(strconv.Itoa(next), source)
		case targetIsNode:
			switch {
			case tgt.overflow:
				tgt.max++
				tgt.set(numberString(tgt.max), source)
			case tgt.conflict:
				tgt.cmax++
				tgt.set(numberString(tgt.cmax), source)
			default:
				return qsConflict(qsList(target, source), 1)
			}
		default:
			return qsList(target, source)
		}
		return target
	}
	if !targetIsNode {
		if src.overflow {
			result := qsObject()
			result.set("0", target)
			for _, k := range src.keys() {
				old, ok := parseIntPrefix(k)
				name := "NaN"
				if ok {
					name = numberString(old + 1)
				}
				result.set(name, src.get(k))
			}
			return qsOverflow(result, src.max+1)
		}
		combined := qsConcat(qsList(target), source)
		if combined.length > qsArrayLimit {
			return qsOverflow(qsToObject(combined), float64(combined.length-1))
		}
		return combined
	}
	mergeTarget := tgt
	if tgt.list && !src.list {
		mergeTarget = qsToObject(tgt)
		if tgt.conflict {
			qsConflict(mergeTarget, float64(tgt.length-1))
		}
	}
	if tgt.list && src.list {
		for _, i := range src.indexes() {
			item := src.at[i]
			key := strconv.Itoa(i)
			if tgt.has(key) {
				_, a := tgt.at[i].(*qsNode)
				_, b := item.(*qsNode)
				if a && b {
					tgt.at[i] = qsMerge(tgt.at[i], item)
				} else {
					tgt.push(item)
				}
			} else {
				tgt.set(key, item)
			}
		}
		if tgt.count() > qsArrayLimit {
			return qsOverflow(qsToObject(tgt), float64(tgt.length-1))
		}
		return tgt
	}
	acc := mergeTarget
	for _, key := range src.keys() {
		value := src.get(key)
		if acc.has(key) {
			acc.set(key, qsMerge(acc.get(key), value))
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
			qsOverflow(acc, max)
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

// parseIntPrefix is parseInt(s, 10).
func parseIntPrefix(s string) (float64, bool) {
	s = strings.TrimLeftFunc(s, httpx.IsJSSpace)
	i := 0
	if i < len(s) && (s[i] == '+' || s[i] == '-') {
		i++
	}
	start := i
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == start {
		return 0, false
	}
	f, _ := strconv.ParseFloat(s[:i], 64)
	return f, true
}

// qsValue turns the finished tree into plain values, dropping list gaps.
func qsValue(v any) any {
	n, ok := v.(*qsNode)
	if !ok {
		return v
	}
	if n.list {
		out := make([]any, 0, len(n.at))
		for _, i := range n.indexes() {
			out = append(out, qsValue(n.at[i]))
		}
		return out
	}
	out := NewObject()
	for _, k := range n.obj.Keys() {
		item, _ := n.obj.Get(k)
		out.Set(k, qsValue(item))
	}
	return out
}

// qsParam parses a raw query string and returns the value of one top-level
// parameter, or undefined.
func qsParam(rawQuery, name string) any {
	if rawQuery == "" {
		return undefined
	}
	clean := strings.NewReplacer("%5B", "[", "%5b", "[", "%5D", "]", "%5d", "]").Replace(rawQuery)
	parts := strings.Split(clean, "&")
	if len(parts) > qsParameterLimit {
		parts = parts[:qsParameterLimit]
	}
	temp := map[string]any{}
	var order []string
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
			key = qsDecode(part)
		} else {
			key = qsDecode(part[:pos])
			val = qsDecode(part[pos+1:])
		}
		existing, seen := temp[key]
		switch {
		case seen:
			temp[key] = qsCombine(existing, val)
		default:
			temp[key] = val
			order = append(order, key)
		}
	}
	var result any = undefined
	for _, key := range order {
		if key == "" {
			continue
		}
		chain := qsSegments(key)
		if len(chain) == 0 || qsStrip(chain[0]) != name {
			continue
		}
		value := qsBuild(chain[1:], temp[key])
		if result == undefined {
			result = value
		} else {
			result = qsMerge(result, value)
		}
	}
	return qsValue(result)
}
