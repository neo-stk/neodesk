package qs

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"
)

func encode(t *testing.T, v jsjson.Value) string {
	t.Helper()
	out, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// testdata/queries.jsonl.gz holds query strings, one [query, object] per
// line, with the object qs 6.17.1 made of each, called as the old console's
// Express called it: qs.parse(query, {allowPrototypes: true, arrayLimit: 1000}).
func TestParseMatchesTheOldParser(t *testing.T) {
	file, err := os.Open("testdata/queries.jsonl.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	unzipped, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(unzipped)
	lines.Buffer(nil, 1<<24)
	count := 0
	for lines.Scan() {
		var line [2]json.RawMessage
		var query string
		if err := json.Unmarshal(lines.Bytes(), &line); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(line[0], &query); err != nil {
			t.Fatal(err)
		}
		want, err := jsjson.Parse(string(line[1]))
		if err != nil {
			t.Fatal(err)
		}
		if got := encode(t, Parse(query)); got != encode(t, want) {
			t.Errorf("%.120q\n got %.200s\nwant %.200s", query, got, encode(t, want))
		}
		count++
	}
	if err := lines.Err(); err != nil || count < 5000 {
		t.Fatalf("read %d queries, %v", count, err)
	}
}

func TestOfReadsTheRequestLine(t *testing.T) {
	for raw, want := range map[string]string{
		"":                `{}`,
		"limit=7&a=1&a=2": `{"limit":"7","a":["1","2"]}`,
		"a=1#b=2":         `{"a":"1"}`,
		"a=1&b=%23":       `{"a":"1","b":"#"}`,
		// A byte above 0x7F is one Latin-1 letter
		"a=\xe9": `{"a":"é"}`,
		"a=%E9":  `{"a":"%E9"}`,
	} {
		r := httptest.NewRequest("GET", "/x", nil)
		r.URL.RawQuery = raw
		if got := encode(t, Of(r)); got != want {
			t.Errorf("%q: %s, want %s", raw, got, want)
		}
	}
}

func TestText(t *testing.T) {
	type want struct {
		text  string
		given bool
		one   bool
	}
	text := func(s string) want { return want{s, true, true} }
	none := want{"", false, true}
	notOne := want{"", true, false}
	for raw, w := range map[string]want{
		"":                          none,
		"other=1":                   none,
		"device_id]=x":              none,
		"device_id=D1":              text("D1"),
		"device_id=":                text(""),
		"device_id":                 text(""),
		"device_id=a%2Bb+c":         text("a+b c"),
		"device_id=%zz":             text("%zz"),
		"device_id=a&[device_id]=":  text("a"),
		"device_id=a&device_id=b":   notOne,
		"device_id=&device_id=":     notOne,
		"device_id[]=a":             notOne,
		"device_id[0]=a":            notOne,
		"device_id%5Bid%5D=x":       notOne,
		"device_id=a&[device_id]=b": notOne,
	} {
		got, given, err := Text(Parse(raw), "device_id")
		if got != w.text || given != w.given || (err == nil) != w.one || err != nil && !errors.Is(err, ErrNotOneText) {
			t.Errorf("Text(%q) = %q, %v, %v; want %q, %v, one text %v", raw, got, given, err, w.text, w.given, w.one)
		}
	}
}

func TestEncodeWritesTheQueryOutAgain(t *testing.T) {
	for raw, want := range map[string]string{
		"":                     "",
		"b=2&a=1&5=five&1=one": "1=one&5=five&b=2&a=1",
		"a=1&a=2":              "a=1%2C2",
		"a[]=x&a[]=y":          "a=x%2Cy",
		"a[k]=v":               "a=%5Bobject+Object%5D",
		"a=b%20c%26d":          "a=b+c%26d",
		"a":                    "a=",
		"a=%E4%B8%96*-._~":     "a=%E4%B8%96*-._%7E",
		"a=%2A%7E&b=%252A":     "a=*%7E&b=%252A",
	} {
		if got, err := Encode(Parse(raw)); err != nil || got != want {
			t.Errorf("Encode(%q) = %q, %v; want %q", raw, got, err, want)
		}
	}
	if _, err := Encode(Parse("a[toString]=1")); !errors.Is(err, jsjson.ErrNotPrimitive) {
		t.Errorf("a value without a text: %v", err)
	}
}

// parseWithin parses a query and fails when that allocates more than limit
// bytes.
func parseWithin(t *testing.T, raw string, limit uint64) jsjson.Value {
	t.Helper()
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	query := Parse(raw)
	runtime.ReadMemStats(&after)
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > limit {
		t.Errorf("a query of %d bytes allocated %d KB, more than %d KB", len(raw), allocated>>10, limit>>10)
	}
	return query
}

// TestListIndexCostsOneEntry: an index in a key costs one entry, not a
// place for every index below it. 1000 keys of five [999] groups, 32 KB,
// took about 170 MB when lists grew to their index (BUGS RV99).
func TestListIndexCostsOneEntry(t *testing.T) {
	keys := make([]string, 1000)
	for i := range keys {
		keys[i] = "k" + strconv.Itoa(i) + "[999][999][999][999][999]=x"
	}
	query := parseWithin(t, strings.Join(keys, "&"), 20<<20)
	if got := encode(t, query.Get("k7")); len(query.Keys()) != 1000 || got != `[[[[["x"]]]]]` {
		t.Errorf("%d keys, k7 is %s", len(query.Keys()), got)
	}
}

// TestARepeatedParameterCostsOneEntry: a repeated parameter adds to its list
// and doesn't copy it. 1000 times "a", 2 KB, took 44 MB when it did.
func TestARepeatedParameterCostsOneEntry(t *testing.T) {
	for _, name := range []string{"a", "a[]", "a[x]", "a[b][c][]"} {
		query := parseWithin(t, strings.Repeat(name+"&", 999)+name, 2<<20)
		list := query.Get("a")
		for list.Kind() == jsjson.Object {
			list = list.Get(list.Keys()[0])
		}
		if got := len(list.Items()); got != 1000 {
			t.Errorf("%s has %d values", name, got)
		}
	}
}

// FuzzParse checks that no query makes the parser fail, that no parameter
// is named __proto__, and that it agrees with the standard library on
// queries without brackets: one value is a text, several are a list.
func FuzzParse(f *testing.F) {
	for _, seed := range []string{
		"a=1", "a=1&a=2", "a[]=1", "a[x]=1&a=2", "a%5B0%5D=x", "b=1&a=%E2%9C%93", "a=+x+", "=x&a=", "a[[]]=1", "a[1001]=z&a[]=y",
		"a[a][b][c][d][e][f][g]=deep", "a=%E0%A4%A", "a=1&&&a=2", "__proto__[x]=1&constructor=2", "a]=1", "a[=1", "[0]=a&0=b",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		query := Parse(raw)
		if slices.Contains(query.Keys(), "__proto__") {
			t.Fatalf("%q gave a parameter named __proto__", raw)
		}
		lower := strings.ToLower(raw)
		if strings.ContainsAny(raw, "[]") || strings.Contains(lower, "%5b") || strings.Contains(lower, "%5d") || strings.Count(raw, "&") >= parameterLimit {
			return
		}
		want, err := url.ParseQuery(raw)
		if err != nil {
			return
		}
		for key, values := range want {
			if !utf8.ValidString(key) || !utf8.ValidString(strings.Join(values, "")) || key == "__proto__" {
				return
			}
		}
		for key, values := range want {
			if key == "" {
				continue
			}
			got := query.Get(key)
			texts := []string{got.Str()}
			if got.Kind() == jsjson.Array {
				texts = nil
				for _, item := range got.Items() {
					texts = append(texts, item.Str())
				}
			}
			if !slices.Equal(texts, values) {
				t.Errorf("%q: %s is %s, the standard library reads %q", raw, key, encode(t, got), values)
			}
		}
	})
}
