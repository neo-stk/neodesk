package goapipath

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// FuzzSafeSegment checks what the path check promises about every value
// it lets through: one segment, nothing that could leave it.
func FuzzSafeSegment(f *testing.F) {
	for _, seed := range []string{"", ".", "..", "a", "a/b", "a..b", " a ", "a%2Fb", "a:b@c+d%", "\ufeffa", strings.Repeat("a", 257), "a\x00", "a\\b", "a?b", "ä"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, value string) {
		id, err := AssertSafeAPIID(value, "id")
		segment, segmentErr := SafeSegment(value, "id")
		if (err == nil) != (segmentErr == nil) {
			t.Fatalf("AssertSafeAPIID says %v, SafeSegment says %v", err, segmentErr)
		}
		if err != nil {
			if err.Error() != "Invalid id" || !IsInvalid(err) {
				t.Fatalf("error %q", err)
			}
			return
		}
		if id == "" || id == "." || id == ".." || len(id) > 256 || strings.ContainsAny(id, "/\\?#&= \x00\r\n") {
			t.Fatalf("%q passed as %q", value, id)
		}
		if strings.ContainsAny(segment, "/\\?#&=:@+ ") {
			t.Fatalf("segment %q of %q holds a character with a meaning in a URL", segment, value)
		}
	})
}

// FuzzStringify checks the one thing stringify changes in JSON text: the
// two separators go out as characters, and the text still reads back as
// the value that went in.
func FuzzStringify(f *testing.F) {
	for _, seed := range []string{"", "plain", "a\u2028b\u2029c", `back\slash`, `\u2028`, `\\u2029`, `"quoted"`, "\\", "tab\tnew\nline", "\u00e9\u4e16", `{"k":"\u2028"}`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, text string) {
		if !utf8.ValidString(text) {
			return
		}
		for _, value := range []any{text, map[string]any{text: []any{text, 1.5, nil}}} {
			plain, err := httpx.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			got, err := stringify(value)
			if err != nil {
				t.Fatal(err)
			}
			var before, after any
			if err := json.Unmarshal(plain, &before); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(got, &after); err != nil {
				t.Fatalf("stringify wrote %q, which is no JSON: %v", got, err)
			}
			first, _ := httpx.Marshal(before)
			again, _ := httpx.Marshal(after)
			if !bytes.Equal(first, again) {
				t.Fatalf("%q reads back as %q", plain, got)
			}
			for _, separator := range []string{"\u2028", "\u2029"} {
				if bytes.Count(got, []byte(separator)) < strings.Count(text, separator) {
					t.Fatalf("%q lost a separator: %q", text, got)
				}
			}
		}
	})
}
