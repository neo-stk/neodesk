package i18n

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/qs"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session/cookie"
)

// CookieName is the cookie that remembers the console language.
const CookieName = "neodesk_lang"

// cookieMaxAge is one year.
const cookieMaxAge = 365 * 24 * time.Hour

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
	query, _, _ := qs.Text(qs.Of(r), "lang")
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
	return cookie.Format(CookieName, value, cookie.Attributes{MaxAge: cookieMaxAge, Path: "/", Expires: now.Add(cookieMaxAge), Secure: secure, SameSite: "lax"})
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
	raw, ok := cookieValue(httpx.Latin1(header), len(header), CookieName)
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

// acceptedLanguage returns the first language of an Accept-Language header
// that has knows, or "".
func acceptedLanguage(has func(string) bool, header string) string {
	if header == "" {
		return ""
	}
	var list []acceptEntry
	for _, item := range strings.Split(httpx.Latin1(header), ",") {
		parts := strings.Split(httpx.TrimJS(item), ";")
		raw := httpx.TrimJS(parts[0])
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
