package meshcentral

import (
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/qs"
)

func TestOnlyTakesTheNamedParameters(t *testing.T) {
	for raw, want := range map[string]struct{ text, bad string }{
		"":                                   {"", ""},
		"record=1&extra=2&guest=a%20b":       {"record=1&guest=a+b", ""},
		"extra[]=1&extra=2&record=":          {"record=", ""},
		"guest=a&record=1&record=2":          {"", "record"},
		"guest[toString]=a&record[]=1":       {"", "guest"},
		"record[x]=1":                        {"", "record"},
		"extra=1&guest=%E9&other[x]=&zz=%zz": {"guest=%25E9", ""},
	} {
		if text, bad := only(qs.Parse(raw), "guest", "record"); text != want.text || bad != want.bad {
			t.Errorf("only(%q) = %q, %q; want %q, %q", raw, text, bad, want.text, want.bad)
		}
	}
}

// TestLeavingParametersOutCostsNoCopies: a parameter that is left out costs
// nothing. 1000 of them took 230 MB when each was a copy of the whole query.
func TestLeavingParametersOutCostsNoCopies(t *testing.T) {
	var b strings.Builder
	b.WriteString("guest=a")
	for i := range 999 {
		b.WriteString("&x" + strconv.Itoa(i))
	}
	query := qs.Parse(b.String())
	if n := len(query.Keys()); n != 1000 {
		t.Fatalf("%d parameters, want 1000", n)
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	text, bad := only(query, "guest", "record")
	runtime.ReadMemStats(&after)
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 1<<20 {
		t.Errorf("it allocated %d KB, more than a megabyte", allocated>>10)
	}
	if text != "guest=a" || bad != "" {
		t.Errorf("only is %q, %q", text, bad)
	}
}

func TestTrimmedText(t *testing.T) {
	for raw, want := range map[string]struct {
		text string
		ok   bool
	}{
		"": {"", true}, "a=": {"", true}, "a=+x%C2%A0%0A": {"x", true}, "a=x&a=y": {"x,y", true},
		"a[x]=1": {"[object Object]", true}, "a[toString]=1": {"", false}, "a[][toString]=1": {"", false},
	} {
		if text, ok := trimmedText(qs.Parse(raw).Get("a")); text != want.text || ok != want.ok {
			t.Errorf("%q: %q, %v; want %q, %v", raw, text, ok, want.text, want.ok)
		}
	}
}
