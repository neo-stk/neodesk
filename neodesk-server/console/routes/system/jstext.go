package system

import (
	"math"
	"net/url"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// The routes of this group cut command output into fields the way the
// JavaScript they replace did. These are the few rules that takes.

// trim is String.prototype.trim.
func trim(s string) string { return strings.TrimFunc(s, httpx.IsJSSpace) }

// parseFloat is parseFloat(s) || 0: the number at the start of the text,
// 0 when there is none.
func parseFloat(s string) float64 {
	s = strings.TrimLeftFunc(s, httpx.IsJSSpace)
	end, digits := 0, 0
	if end < len(s) && (s[end] == '+' || s[end] == '-') {
		end++
	}
	if strings.HasPrefix(s[end:], "Infinity") {
		if s[0] == '-' {
			return math.Inf(-1)
		}
		return math.Inf(1)
	}
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
		digits++
	}
	if end < len(s) && s[end] == '.' {
		end++
		for end < len(s) && s[end] >= '0' && s[end] <= '9' {
			end++
			digits++
		}
	}
	if digits == 0 {
		return 0
	}
	if end < len(s) && (s[end] == 'e' || s[end] == 'E') {
		exp := end + 1
		if exp < len(s) && (s[exp] == '+' || s[exp] == '-') {
			exp++
		}
		if exp < len(s) && s[exp] >= '0' && s[exp] <= '9' {
			for exp < len(s) && s[exp] >= '0' && s[exp] <= '9' {
				exp++
			}
			end = exp
		}
	}
	f, _ := strconv.ParseFloat(strings.TrimSuffix(s[:end], "."), 64)
	if math.IsNaN(f) {
		return 0
	}
	return f
}

// substring is s.substring(0, n), counted in UTF-16 units.
func substring(s string, n int) string {
	units := 0
	for i, r := range s {
		size := 1
		if r >= 0x10000 {
			size = 2
		}
		if units+size > n {
			return s[:i]
		}
		units += size
	}
	return s
}

// queryValue is req.query[name] for the shapes a query string gives it:
//
//	absent                         nil
//	name=a                         "a"
//	name=a&name=b, name[]=a        []string
//	name[k]=a                      map of key to text, keys in their order
//
// Deeper nesting (name[a][b]=1) is read as one level with the key "a][b".
func queryValue(rawQuery, name string) any {
	var plain []string
	var keys []string
	members := map[string]string{}
	list := false
	for _, pair := range strings.Split(rawQuery, "&") {
		if pair == "" {
			continue
		}
		rawKey, rawValue, _ := strings.Cut(pair, "=")
		key, value := queryDecode(rawKey), queryDecode(rawValue)
		switch {
		case key == name:
			plain = append(plain, value)
		case key == name+"[]":
			plain = append(plain, value)
			list = true
		case strings.HasPrefix(key, name+"[") && strings.HasSuffix(key, "]"):
			member := key[len(name)+1 : len(key)-1]
			if _, seen := members[member]; !seen {
				keys = append(keys, member)
			}
			members[member] = value
		}
	}
	switch {
	case len(keys) > 0:
		return orderedObject{keys: keys, values: members}
	case len(plain) == 0:
		return nil
	case len(plain) == 1 && !list:
		return plain[0]
	}
	return plain
}

// queryText is String(req.query[name]): a list joined with commas, and
// "" for an absent value. ok is false where JavaScript cannot turn the
// value into text: an object with a member "toString" (name[toString]=1).
func queryText(rawQuery, name string) (text string, ok bool) {
	switch v := queryValue(rawQuery, name).(type) {
	case string:
		return v, true
	case []string:
		return strings.Join(v, ","), true
	case orderedObject:
		_, hidden := v.values["toString"]
		return "[object Object]", !hidden
	}
	return "", true
}

func queryDecode(s string) string {
	s = strings.ReplaceAll(s, "+", " ")
	if decoded, err := url.PathUnescape(s); err == nil {
		return decoded
	}
	return s
}

// orderedObject is an object of texts that keeps the order of its keys.
type orderedObject struct {
	keys   []string
	values map[string]string
}

// MarshalJSON writes the object with its keys in their order.
func (o orderedObject) MarshalJSON() ([]byte, error) {
	out := []byte{'{'}
	for i, key := range o.keys {
		if i > 0 {
			out = append(out, ',')
		}
		k, _ := httpx.Marshal(key)
		v, _ := httpx.Marshal(o.values[key])
		out = append(append(append(out, k...), ':'), v...)
	}
	return append(out, '}'), nil
}
