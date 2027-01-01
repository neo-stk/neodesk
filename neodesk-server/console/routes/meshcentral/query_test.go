package meshcentral

import (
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
