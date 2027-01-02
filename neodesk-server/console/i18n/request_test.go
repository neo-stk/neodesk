package i18n

import (
	"net/http"
	"net/url"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// toBytes turns a recorded header (one character per byte) back into the
// bytes that were sent.
func toBytes(s string) string {
	var b strings.Builder
	for _, r := range s {
		b.WriteByte(byte(r))
	}
	return b.String()
}

// plainHeader matches an Accept-Language header whose weights can all be read.
var plainHeader = regexp.MustCompile(`^(?:[^,;]*(?:;\s*q=\s*[0-9]*\.?[0-9]+\s*)?(?:,|$))*$`)

// The language the Node middleware picked, and the cookie it set, for
// several hundred combinations of query, stored preference, cookie,
// Accept-Language and default language. Where a weight can't be read, Node's
// choice hung on how its sort compared, and may be another one.
func TestRequestLanguageLikeNode(t *testing.T) {
	b, _ := loaded(t, copyDir(t, realLangDir), "en")
	want := vectors(t, "pick.json")
	now := time.UnixMilli(int64(num(want, "now")))
	cases := list(want, "vectors")
	if len(cases) < 300 {
		t.Fatalf("only %d vectors", len(cases))
	}
	cookies := 0
	for i, c := range cases {
		b.DefaultLang = str(c, "def")
		r := &http.Request{URL: &url.URL{Path: "/p", RawQuery: str(c, "query")}, Header: http.Header{}}
		if v, ok := at(c, "cookie").(string); ok {
			r.Header.Set("Cookie", toBytes(v))
		}
		if v, ok := at(c, "accept").(string); ok {
			r.Header.Set("Accept-Language", toBytes(v))
		}
		preferred := ""
		if flag(c, "hasPref") {
			preferred = str(c, "pref")
		}
		sel := b.RequestLanguage(r, preferred, now)
		where := func() string {
			return "#" + strings.TrimSpace(strings.Join([]string{
				strconv.Itoa(i), "query=" + short(str(c, "query")), "pref=" + preferred, "cookie=" + str(c, "cookie"),
				"accept=" + short(str(c, "accept")), "default=" + str(c, "def")}, " "))
		}
		if str(c, "throws") != "" {
			t.Errorf("%s: the vector still fails with %q", where(), str(c, "throws"))
			continue
		}
		if sel.Lang != str(c, "lang") && plainHeader.MatchString(str(c, "accept")) {
			t.Errorf("%s: language %q, Node picked %q", where(), sel.Lang, str(c, "lang"))
		}
		wantCookie := ""
		if set := strs(c, "setCookie"); len(set) > 0 {
			wantCookie = set[0]
			cookies++
		}
		if sel.SetCookie != wantCookie {
			t.Errorf("%s: Set-Cookie %q, Node sent %q", where(), sel.SetCookie, wantCookie)
		}
	}
	if cookies < 30 {
		t.Errorf("the vectors set %d cookies; too few to mean anything", cookies)
	}
}

// The names every JavaScript object has are no languages: not as ?lang=,
// not in Accept-Language and not to Validate (BUGS.md L1).
func TestHasIgnoresInheritedNames(t *testing.T) {
	b, _ := loaded(t, copyDir(t, "testdata/lang-upload"), "en")
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	for _, name := range []string{"constructor", "toString", "valueOf", "hasOwnProperty", "__proto__", "isPrototypeOf", "toLocaleString"} {
		if b.Has(name) {
			t.Errorf("Has(%q) = true", name)
		}
		query := &http.Request{URL: &url.URL{Path: "/", RawQuery: "lang=" + name}, Header: http.Header{}}
		if sel := b.RequestLanguage(query, "", now); sel.Lang != "en" || sel.SetCookie != "" {
			t.Errorf("?lang=%s: language %q, cookie %q; want en and no cookie", name, sel.Lang, sel.SetCookie)
		}
		accept := &http.Request{URL: &url.URL{Path: "/"}, Header: http.Header{"Accept-Language": {name + ", de;q=0.5"}}}
		if sel := b.RequestLanguage(accept, "", now); sel.Lang != "de" {
			t.Errorf("Accept-Language %s, de;q=0.5: language %q, want de", name, sel.Lang)
		}
		if got := stringify(b.Validate(name).Object(), ""); got != `{"valid":false,"error":"Language not found"}` {
			t.Errorf("Validate(%q) = %s", name, got)
		}
	}
}

// A lang query value or a language cookie that is not a string counts as
// not given: the next source decides, and no j: cookie is set (BUGS.md L2,
// L3).
func TestRequestLanguageIgnoresValuesThatAreNotText(t *testing.T) {
	b, _ := loaded(t, copyDir(t, "testdata/lang-upload"), "en")
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	cases := []struct{ query, cookie, accept, want string }{
		{"lang[toString]=de", "", "", "en"},
		{"lang[toString]=de", "neodesk_lang=pl", "", "pl"},
		{"lang[]=de", "", "", "en"},
		{"lang[]=de", "neodesk_lang=pl", "", "pl"},
		{"lang[0]=de", "", "", "en"},
		{"lang[0][0]=de", "", "", "en"},
		{"lang[x]=de", "", "pl", "pl"},
		{"lang=de&lang=pl", "", "", "en"},
		{"", `neodesk_lang=j:["de"]`, "", "en"},
		{"", `neodesk_lang=j:["de"]`, "pl", "pl"},
		{"", `neodesk_lang=j:{"toString":1}`, "pl", "pl"},
		{"", "neodesk_lang=j:5", "pl", "pl"},
		{"", `neodesk_lang=j:"de"`, "pl", "de"},
		{"lang=de", "", "", "de"},
	}
	for _, c := range cases {
		r := &http.Request{URL: &url.URL{Path: "/", RawQuery: c.query}, Header: http.Header{}}
		if c.cookie != "" {
			r.Header.Set("Cookie", c.cookie)
		}
		if c.accept != "" {
			r.Header.Set("Accept-Language", c.accept)
		}
		sel := b.RequestLanguage(r, "", now)
		wantCookie := ""
		if c.query == "lang=de" {
			wantCookie = LangCookie("de", false, now)
		}
		if sel.Lang != c.want || sel.SetCookie != wantCookie {
			t.Errorf("query %q, cookie %q, Accept-Language %q: language %q, Set-Cookie %q; want %q, %q", c.query, c.cookie, c.accept, sel.Lang, sel.SetCookie, c.want, wantCookie)
		}
	}
}

// A query, stored preference or cookie that names no language gives way
// to the next source, so a stale cookie or a wrong ?lang= no longer hides
// a good preference, cookie or Accept-Language (BUGS.md L4).
func TestPickLanguageSkipsValuesThatAreNoLanguage(t *testing.T) {
	b, _ := loaded(t, copyDir(t, "testdata/lang-upload"), "en")
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	cases := []struct{ query, pref, cookie, accept, want string }{
		{"lang=xx", "de", "", "", "de"},
		{"lang=xx", "", "neodesk_lang=pl", "", "pl"},
		{"lang=xx", "", "", "de", "de"},
		{"", "xx", "neodesk_lang=pl", "", "pl"},
		{"", "xx", "", "de-AT", "de"},
		{"", "", "neodesk_lang=xx", "pl;q=0.9, de", "de"},
		{"lang=xx", "yy", "neodesk_lang=zz", "qq", "en"},
		{"lang=de", "pl", "neodesk_lang=pl", "pl", "de"},
	}
	for _, c := range cases {
		r := &http.Request{URL: &url.URL{Path: "/", RawQuery: c.query}, Header: http.Header{}}
		if c.cookie != "" {
			r.Header.Set("Cookie", c.cookie)
		}
		if c.accept != "" {
			r.Header.Set("Accept-Language", c.accept)
		}
		sel := b.RequestLanguage(r, c.pref, now)
		wantCookie := ""
		if c.query == "lang=de" {
			wantCookie = LangCookie("de", false, now)
		}
		if sel.Lang != c.want || sel.SetCookie != wantCookie {
			t.Errorf("query %q, preference %q, cookie %q, Accept-Language %q: language %q, Set-Cookie %q; want %q, %q",
				c.query, c.pref, c.cookie, c.accept, sel.Lang, sel.SetCookie, c.want, wantCookie)
		}
	}
}

func short(s string) string {
	if len(s) > 120 {
		return s[:120] + "..."
	}
	return s
}

func TestPickLanguageOrder(t *testing.T) {
	has := func(code string) bool {
		return code == "en" || code == "de" || code == "fr" || code == "zh" || code == "zh-TW"
	}
	cases := []struct {
		name                             string
		query, preferred, cookie, accept string
		want                             string
	}{
		{"nothing given", "", "", "", "", "en"},
		{"query wins", "de", "fr", "zh", "zh-TW", "de"},
		{"an unknown query language gives way to the preference", "xx", "fr", "zh", "zh-TW", "fr"},
		{"preference before cookie", "", "fr", "zh", "zh-TW", "fr"},
		{"an unknown preference gives way to the cookie", "", "xx", "zh", "zh-TW", "zh"},
		{"cookie before header", "", "", "zh", "de", "zh"},
		{"an unknown cookie gives way to the header", "", "", "xx", "de", "de"},
		{"nothing known gives the default", "xx", "yy", "zz", "qq", "en"},
		{"header", "", "", "", "fr-CH, fr;q=0.9, de;q=0.8", "fr"},
		{"header by q", "", "", "", "de;q=0.5, fr;q=0.9", "fr"},
		{"equal q keeps the order", "", "", "", "xx, de;q=1, fr;q=1.0", "de"},
		{"full tag before its language", "", "", "", "zh-TW", "zh-TW"},
		{"a tag in other letter case finds its file", "", "", "", "zh-tw", "zh-TW"},
		{"unknown header languages", "", "", "", "xx, yy;q=0.5", "en"},
		{"q that cannot be read", "", "", "", "de;q=abc", "de"},
	}
	for _, c := range cases {
		if got := PickLanguage(has, c.query, c.preferred, c.cookie, c.accept, "en"); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

func TestLangCookie(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.FixedZone("x", 3600))
	if got, want := LangCookie("zh-TW", false, now), "neodesk_lang=zh-TW; Max-Age=31536000; Path=/; Expires=Wed, 10 Nov 2027 11:00:00 GMT; SameSite=Lax"; got != want {
		t.Errorf("LangCookie = %q, want %q", got, want)
	}
	if got, want := LangCookie(`j:["de"]`, true, now), "neodesk_lang=j%3A%5B%22de%22%5D; Max-Age=31536000; Path=/; Expires=Wed, 10 Nov 2027 11:00:00 GMT; Secure; SameSite=Lax"; got != want {
		t.Errorf("LangCookie = %q, want %q", got, want)
	}
}

// A language cookie of deeply nested JSON costs about what it weighs: a
// j: value longer than a language code can be is not read as JSON, and the
// parser refuses nesting deeper than maxJSONDepth (BUGS.md RV190).
func TestDeepJSONCookieIsCheap(t *testing.T) {
	header := CookieName + "=j:" + strings.Repeat("[", 1<<20)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	got := CookieLanguage(header)
	runtime.ReadMemStats(&after)
	// The recursion's stack is not in TotalAlloc, only in what the process
	// takes from the system
	if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 32<<20 {
		t.Errorf("a 1 MB cookie allocated %d MB", allocated>>20)
	}
	if grown := after.Sys - before.Sys; after.Sys > before.Sys && grown > 64<<20 {
		t.Errorf("a 1 MB cookie took %d MB from the system", grown>>20)
	}
	if !strings.HasPrefix(got, "j:[[[") {
		t.Errorf("the long cookie reads as %.20q", got)
	}
	padded := "j:" + strings.Repeat(" ", maxJSONCookie) + `"de"`
	if got := CookieLanguage(CookieName + "=" + padded); got != padded {
		t.Errorf("a j: cookie longer than %d characters reads as %q", maxJSONCookie, got)
	}
	if got := CookieLanguage(CookieName + `=j:"de"`); got != "de" {
		t.Errorf(`j:"de" reads as %q`, got)
	}

	nested := func(depth int) string { return strings.Repeat("[", depth) + strings.Repeat("]", depth) }
	if _, err := parseJSON(nested(maxJSONDepth)); err != nil {
		t.Errorf("%d levels: %v", maxJSONDepth, err)
	}
	for _, text := range []string{nested(maxJSONDepth + 1), strings.Repeat(`{"a":`, maxJSONDepth+1) + "1" + strings.Repeat("}", maxJSONDepth+1)} {
		if _, err := parseJSON(text); err == nil || err.Error() != "Maximum call stack size exceeded" {
			t.Errorf("%d levels of %c: %v", maxJSONDepth+1, text[0], err)
		}
	}
}

// The first of the heaviest languages counts, and a weight that can't be read
// counts like none.
func TestAcceptLanguageWeights(t *testing.T) {
	has := func(code string) bool { return code == "de" || code == "en" || code == "fr" }
	for header, want := range map[string]string{
		"de;q=0.5,en;q=0.9,fr;q=0.9": "en",
		"xx,de;q=0.1,en;q=0":         "de",
		"en;q=0.9,de":                "de",
		"en;q=0.9,de;q=abc":          "de",
		"de;q=,en":                   "de",
		"xx;q=abc":                   "",
	} {
		if got := acceptedLanguage(has, header); got != want {
			t.Errorf("%q: %q, want %q", header, got, want)
		}
	}
}

// A browser tag finds the console language it means: Hong Kong, Macau and
// zh-Hant read Traditional Chinese, no and nn Norwegian Bokmål, and a tag
// in other letter case its file.
func TestAcceptLanguageFindsRegionalLanguage(t *testing.T) {
	b, _ := loaded(t, copyDir(t, realLangDir), "en")
	for accept, want := range map[string]string{
		"zh-HK":                "zh-TW",
		"zh-MO":                "zh-TW",
		"zh-Hant":              "zh-TW",
		"zh-Hant-TW":           "zh-TW",
		"zh-Hant-HK,zh;q=0.9":  "zh-TW",
		"zh-Hans-CN":           "zh",
		"zh-CN,zh;q=0.9":       "zh",
		"zh-TW":                "zh-TW",
		"ZH-TW":                "zh-TW",
		"no":                   "nb",
		"nn-NO,en;q=0.5":       "nb",
		"nb-NO":                "nb",
		"DE":                   "de",
		"de-AT,de;q=0.9":       "de",
		"pt-BR":                "pt",
		"xx-YY":                "en",
		"constructor-x,de;q=0": "de",
	} {
		if got := PickLanguage(b.Has, "", "", "", accept, "en"); got != want {
			t.Errorf("Accept-Language %q: %q, want %q", accept, got, want)
		}
	}
}

// The browser's language is the language cookie, else Accept-Language,
// and "" when neither names a language of the console: never the default
// and never the ?lang= of the address (#389).
func TestBrowserLanguage(t *testing.T) {
	b, _ := loaded(t, copyDir(t, realLangDir), "en")
	for _, c := range []struct{ cookie, accept, query, want string }{
		{"", "de-DE,de;q=0.9,en;q=0.8", "", "de"},
		{"neodesk_lang=fr", "de-DE,de;q=0.9", "", "fr"},
		{"neodesk_lang=xx", "pt-BR;q=0.5, ja", "", "ja"},
		{"", "tlh, x-klingon", "", ""},
		{"", "", "lang=de", ""},
	} {
		r, _ := http.NewRequest(http.MethodGet, "/api/auth/login?"+c.query, nil)
		if c.cookie != "" {
			r.Header.Set("Cookie", c.cookie)
		}
		if c.accept != "" {
			r.Header.Set("Accept-Language", c.accept)
		}
		if got := b.BrowserLanguage(r); got != c.want {
			t.Errorf("cookie %q, Accept-Language %q: %q, want %q", c.cookie, c.accept, got, c.want)
		}
	}
}
