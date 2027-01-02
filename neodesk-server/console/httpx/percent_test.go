package httpx

import "testing"

func TestDecodeComponent(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "de": "de", "a%20b+c": "a b+c", "%e4%B8%AD": "中", "%F0%9F%98%80": "😀", "%EF%BF%BD": "\ufffd", "%2525": "%25",
		// What isn't escaped stays, also a byte that is no UTF-8
		"é%C3%A9": "éé", "\xff%41\xc3": "\xffA\xc3",
	} {
		if got, ok := DecodeComponent(in); !ok || got != want {
			t.Errorf("%q: %q, %v; want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"%", "%4", "%zz", "a%", "%C3", "%C3%28", "%ff", "%80", "%C0%AF", "%ED%A0%80", "%F4%90%80%80",
		// Half escaped, half raw is no letter
		"%C3\xa9", "\xc3%A9"} {
		if got, ok := DecodeComponent(in); ok {
			t.Errorf("%q: %q, want a failure", in, got)
		}
	}
}
