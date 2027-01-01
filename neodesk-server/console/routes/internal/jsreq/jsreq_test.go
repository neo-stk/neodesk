package jsreq

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
)

// vector is an entry of testdata/values.json: what JavaScript made of a
// JSON value (testdata/README.md).
type vector struct {
	JSON          string  `json:"json"`
	String        string  `json:"string"`
	StringOrEmpty string  `json:"stringOrEmpty"`
	Truthy        bool    `json:"truthy"`
	Int10         *string `json:"int10"`
}

func loadVectors(t *testing.T) []vector {
	t.Helper()
	raw, err := os.ReadFile("testdata/values.json")
	if err != nil {
		t.Fatal(err)
	}
	var v []vector
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if len(v) < 20 {
		t.Fatalf("testdata/values.json holds %d values", len(v))
	}
	return v
}

func encode(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func intText(v any) *string {
	n, ok := ParseInt(v)
	if !ok {
		return nil
	}
	s := httpx.JSNumberString(n)
	return &s
}

func same(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func show(s *string) string {
	if s == nil {
		return "NaN"
	}
	return *s
}

func TestQueryReadsTheRequest(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/x?limit=7&action=a&action=b&f[x]=1", nil)
	if got := Query(r, "limit"); got != "7" {
		t.Errorf("limit = %v", got)
	}
	if got := encode(t, Query(r, "action")); got != `["a","b"]` {
		t.Errorf("action = %s", got)
	}
	if got := encode(t, Query(r, "f")); got != `{"x":"1"}` {
		t.Errorf("f = %s", got)
	}
	if got := Query(r, "offset"); got != nil {
		t.Errorf("offset = %v", got)
	}
}

func TestValuesMatchJavaScript(t *testing.T) {
	for _, vec := range loadVectors(t) {
		v, err := goapi.Parse([]byte(vec.JSON))
		if err != nil {
			t.Fatal(err)
		}
		if s := String(v); s != vec.String {
			t.Errorf("String(%s) = %q, JavaScript gave %q", vec.JSON, s, vec.String)
		}
		if s := StringOr(v, ""); s != vec.StringOrEmpty {
			t.Errorf("String(%s || '') = %q, JavaScript gave %q", vec.JSON, s, vec.StringOrEmpty)
		}
		if goapi.Truthy(v) != vec.Truthy {
			t.Errorf("truthy(%s) = %v", vec.JSON, goapi.Truthy(v))
		}
		// parseInt(null) is NaN and so is the port's answer for nil
		if n := intText(v); !same(n, vec.Int10) {
			t.Errorf("parseInt(%s, 10) = %s, JavaScript gave %s", vec.JSON, show(n), show(vec.Int10))
		}
	}
}

func TestClampedInt(t *testing.T) {
	for _, tc := range []struct {
		v    any
		want string
	}{
		{nil, "50"}, {"", "50"}, {"0", "50"}, {"-0", "50"}, {"abc", "50"}, {"0x1F", "50"},
		{"7", "7"}, {"-3", "1"}, {"12.9", "12"}, {"500", "500"}, {"501", "500"},
		{"99999999999999999999999", "500"}, {[]any{"8", "9"}, "8"}, {"   9", "9"},
	} {
		if got := httpx.JSNumberString(ClampedInt(tc.v, 50, 1, 500)); got != tc.want {
			t.Errorf("ClampedInt(%v) = %q, want %q", tc.v, got, tc.want)
		}
	}
	if got := ClampedInt("-9", 0, 0, 10000); got != 0 {
		t.Errorf("a negative offset gives %v, want 0", got)
	}
}

func TestBody(t *testing.T) {
	read := func(contentType, body string) any {
		var got any
		h := middleware.Bodies(middleware.BodyOptions{})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = Body(r)
		}))
		r := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(body))
		if contentType != "" {
			r.Header.Set("Content-Type", contentType)
		}
		h.ServeHTTP(httptest.NewRecorder(), r)
		return got
	}
	for _, tc := range []struct{ contentType, body, want, peer string }{
		{"application/json", `{"peer_id":900100001,"b":1.0,"b":2e0}`, `{"peer_id":900100001,"b":2}`, "900100001"},
		{"application/json", `[1,{"peer_id":"x"}]`, `[1,{"peer_id":"x"}]`, ""},
		{"application/json", ``, `{}`, ""},
		{"", `{"peer_id":"x"}`, `{}`, ""},
		{"application/x-www-form-urlencoded", `peer_id=abc&n=1`, `{"peer_id":"abc","n":"1"}`, "abc"},
		{"application/json", `{"peer_id":["a","b"]}`, `{"peer_id":["a","b"]}`, "a,b"},
		{"application/json", `{"peer_id":null}`, `{"peer_id":null}`, ""},
	} {
		got := read(tc.contentType, tc.body)
		if encode(t, got) != tc.want {
			t.Errorf("Body of %q = %s, want %s", tc.body, encode(t, got), tc.want)
		}
		if peer := StringOr(Prop(got, "peer_id"), ""); peer != tc.peer {
			t.Errorf("peer_id of %q = %q, want %q", tc.body, peer, tc.peer)
		}
	}
}
