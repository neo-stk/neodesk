package humanize

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

type vector struct {
	Locale string            `json:"l"`
	Func   string            `json:"f"`
	Args   []json.RawMessage `json:"a"`
	Clock  string            `json:"c"`
	Zone   string            `json:"z"`
	Want   string            `json:"w"`
	Go     *string           `json:"go"`
	Why    string            `json:"why"`
}

func loadVectors(t *testing.T) []vector {
	t.Helper()
	raw, err := os.ReadFile("testdata/intl-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Meta struct {
			Data string `json:"data"`
		} `json:"meta"`
		Vectors []vector `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if file.Meta.Data != cldrVersion {
		t.Fatalf("vectors are for CLDR %s, the data is %s: run testdata/intl-vectors.ts", file.Meta.Data, cldrVersion)
	}
	return file.Vectors
}

func arg[T any](t *testing.T, v vector, i int) T {
	t.Helper()
	var x T
	if err := json.Unmarshal(v.Args[i], &x); err != nil {
		t.Fatalf("%s %s arg %d: %v", v.Locale, v.Func, i, err)
	}
	return x
}

// run calls the formatter a vector names.
func run(t *testing.T, v vector) string {
	t.Helper()
	zone := time.UTC
	if v.Zone != "" {
		var err error
		if zone, err = time.LoadLocation(v.Zone); err != nil {
			t.Fatal(err)
		}
	}
	r := New(Prefs{Formats: v.Locale, Clock: v.Clock, Zone: zone})
	instant := func() time.Time {
		ts, err := time.Parse(time.RFC3339, arg[string](t, v, 0))
		if err != nil {
			t.Fatal(err)
		}
		return ts
	}
	switch v.Func {
	case "date":
		return r.Date(instant())
	case "longDate":
		return r.LongDate(instant())
	case "dateTime":
		return r.DateTime(instant())
	case "number":
		return r.Number(arg[float64](t, v, 0), arg[int](t, v, 1))
	case "int":
		return r.Int(arg[int64](t, v, 0))
	case "percent":
		return r.Percent(arg[float64](t, v, 0), arg[int](t, v, 1))
	case "money":
		return r.Money(arg[int64](t, v, 0), arg[string](t, v, 1), arg[int](t, v, 2))
	case "bytes":
		return r.Bytes(arg[int64](t, v, 0))
	case "bitRate":
		return r.BitRate(arg[float64](t, v, 0))
	case "duration":
		return r.Duration(time.Duration(arg[float64](t, v, 0) * float64(time.Second)))
	case "millis":
		return r.Millis(time.Duration(arg[float64](t, v, 0) * float64(time.Millisecond)))
	}
	t.Fatalf("unknown function %q", v.Func)
	return ""
}

// TestIntlVectors checks every formatter of the server in every Formats locale against
// what Node's Intl wrote (testdata/intl-vectors.ts). A vector with "go"
// is an accepted difference: Go must give exactly that.
func TestIntlVectors(t *testing.T) {
	vectors := loadVectors(t)
	if len(vectors) < 10000 {
		t.Fatalf("only %d vectors", len(vectors))
	}
	failed := 0
	for _, v := range vectors {
		if consoleOnly[v.Func] {
			continue
		}
		want := v.Want
		if v.Go != nil {
			want = *v.Go
		}
		got := run(t, v)
		if dateFuncs[v.Func] {
			// V8 writes U+202F (CLDR's space before AM/PM) as a plain space in
			// dates; humanize keeps CLDR's.
			got = strings.ReplaceAll(got, "\u202f", " ")
		}
		if got != want {
			failed++
			if failed <= 60 {
				t.Errorf("%s %s%s clock=%s zone=%s: got %q, want %q", v.Locale, v.Func, args(v), v.Clock, v.Zone, got, want)
			}
		}
	}
	if failed > 60 {
		t.Errorf("... %d failures in all", failed)
	}
}

var dateFuncs = map[string]bool{"date": true, "longDate": true, "dateTime": true}

// consoleOnly are the formatters only the console has, which reads the same
// vectors (web-ui/tests/unit/format-vectors.test.ts).
var consoleOnly = map[string]bool{"month": true, "time": true, "timeSec": true, "fixed": true, "byteRate": true, "clock": true, "list": true}

func args(v vector) string {
	s := "("
	for i, a := range v.Args {
		if i > 0 {
			s += ", "
		}
		s += string(a)
	}
	return s + ")"
}

// Every offered locale and alias has vectors, so a locale added to
// locales.json without re-running the script fails here.
func TestIntlVectorsCoverEveryLocale(t *testing.T) {
	seen := map[string]bool{}
	for _, v := range loadVectors(t) {
		seen[v.Locale] = true
	}
	for _, l := range Locales() {
		if !seen[l.Tag] {
			t.Errorf("no vectors for %s", l.Tag)
		}
	}
	for alias := range list.Aliases {
		if !seen[alias] {
			t.Errorf("no vectors for alias %s", alias)
		}
	}
}
