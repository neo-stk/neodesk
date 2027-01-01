package i18n

import (
	"bufio"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

func stringsServer(t *testing.T) (*Handlers, *httptest.Server) {
	t.Helper()
	h, _, _ := handlersFor(t, copyDir(t, "testdata/lang-edge"), time.Now())
	srv := httptest.NewServer(routes(h))
	t.Cleanup(srv.Close)
	return h, srv
}

func TestStringsBodyAndCaching(t *testing.T) {
	h, srv := stringsServer(t)
	want := stringify(h.Bundle.Merged("de"), "")

	got := do(t, srv.URL, "GET", "/api/console/strings/de", nil, nil, 0)
	if got.status != 200 || got.body != want {
		t.Fatalf("status %d, body %s", got.status, short(got.body))
	}
	etag := got.header.Get("ETag")
	if !regexp.MustCompile(`^"[0-9a-f]{16}"$`).MatchString(etag) {
		t.Errorf("ETag %q, want 16 hex digits in quotes", etag)
	}
	revision := strings.Trim(etag, `"`)
	if revision != sha(want)[:16] || h.StringsRevision("de") != revision {
		t.Errorf("revision %q is not the start of the body's SHA-256 %q", revision, sha(want)[:16])
	}
	if got := h.StringsURL("de"); got != "/api/console/strings/de?v="+revision {
		t.Errorf("StringsURL = %q", got)
	}
	checks := map[string]string{
		"Content-Type":     "application/json; charset=utf-8",
		"Cache-Control":    "no-cache",
		"Vary":             "Accept-Encoding",
		"Content-Encoding": "",
	}
	for name, w := range checks {
		if g := got.header.Get(name); g != w {
			t.Errorf("%s: %q, want %q", name, g, w)
		}
	}
	if g := got.header.Get("Content-Length"); g != httpx.JSNumberString(float64(len(want))) {
		t.Errorf("Content-Length %q for %d bytes", g, len(want))
	}

	cache := map[string]string{
		"?v=" + revision:                    "public, max-age=31536000, immutable",
		"?v=old":                            "no-cache",
		"?v=":                               "no-cache",
		"?x=1&v=" + revision:                "public, max-age=31536000, immutable",
		"?v=" + revision + "&v=" + revision: "no-cache",
		"?v[]=" + revision:                  "no-cache",
		"?V=" + revision:                    "no-cache",
	}
	for query, w := range cache {
		res := do(t, srv.URL, "GET", "/api/console/strings/de"+query, nil, nil, 0)
		if g := res.header.Get("Cache-Control"); res.status != 200 || g != w {
			t.Errorf("%s: status %d, Cache-Control %q, want %q", query, res.status, g, w)
		}
	}
}

func TestStringsUnknownCodes(t *testing.T) {
	_, srv := stringsServer(t)
	// fr.json holds null, so fr is no language either
	for _, code := range []string{"xx", "EN", "e", "abcd", "zh-tw", "zh-TWxyz", "constructor", "__proto__", "..%2Fconfig", "pl", "fr", "fr%00", "deu", "de.json"} {
		got := do(t, srv.URL, "GET", "/api/console/strings/"+code, nil, nil, 0)
		if got.status != 404 || got.body != `{"success":false,"error":"Language not found"}` {
			t.Errorf("%s: %d %s", code, got.status, short(got.body))
		}
		if got.header.Get("Cache-Control") != "" || got.header.Get("Vary") != "" {
			t.Errorf("%s: the 404 carries the caching headers of the strings", code)
		}
	}
	if got := do(t, srv.URL, "GET", "/api/console/strings/zh-TW", nil, nil, 0); got.status != 200 {
		t.Errorf("zh-TW: %d", got.status)
	}
}

// Freshness is decided once, before the encoding, by the rules of every
// JSON answer: the exact tag, its weak form, a list naming it and * all
// get the same 304, without Content-Type and Content-Encoding, and a
// client that says no-cache gets the strings. Accept-Encoding is read
// with its q values (BUGS.md L20).
func TestStringsNotModifiedIsTheSameForEveryTagForm(t *testing.T) {
	h, srv := stringsServer(t)
	first := do(t, srv.URL, "GET", "/api/console/strings/de", nil, nil, 0)
	etag := first.header.Get("ETag")
	for _, tag := range []string{etag, "W/" + etag, `"other", ` + etag, "*", `"other"`} {
		for _, accept := range []string{"", "gzip"} {
			for _, noCache := range []bool{false, true} {
				headers := map[string]string{"If-None-Match": tag}
				if accept != "" {
					headers["Accept-Encoding"] = accept
				}
				if noCache {
					headers["Cache-Control"] = "no-cache"
				}
				label := "If-None-Match " + tag + ", Accept-Encoding " + accept
				if noCache {
					label += ", no-cache"
				}
				wantStatus := 304
				if noCache || tag == `"other"` {
					wantStatus = 200
				}
				got := do(t, srv.URL, "GET", "/api/console/strings/de", headers, nil, 0)
				// What the handler itself sets, before the server drops
				// Content-Type from a 304
				rec := httptest.NewRecorder()
				req := httptest.NewRequest("GET", "/api/console/strings/de", nil)
				req.SetPathValue("code", "de")
				for k, v := range headers {
					req.Header.Set(k, v)
				}
				h.Strings(rec, req)
				if got.status != wantStatus || rec.Code != wantStatus {
					t.Errorf("%s: status %d (handler %d), want %d", label, got.status, rec.Code, wantStatus)
					continue
				}
				if got.header.Get("ETag") != etag || got.header.Get("Vary") != "Accept-Encoding" || got.header.Get("Cache-Control") != "no-cache" {
					t.Errorf("%s: headers %v", label, got.header)
				}
				if wantStatus == 304 && (rec.Header().Get("Content-Type") != "" || rec.Header().Get("Content-Encoding") != "" || got.body != "") {
					t.Errorf("%s: 304 with Content-Type %q, Content-Encoding %q, body %q", label, rec.Header().Get("Content-Type"), rec.Header().Get("Content-Encoding"), got.body)
				}
				if wantStatus == 200 && (got.body != first.body || got.header.Get("Content-Encoding") != accept) {
					t.Errorf("%s: 200 with Content-Encoding %q and the body %v", label, got.header.Get("Content-Encoding"), got.body == first.body)
				}
			}
		}
	}
	for accept, want := range map[string]string{"gzip;q=0": "", "gzip;q=0.5": "gzip", "GZIP": "gzip", "deflate, gzip;q=0": "", "x-gzip": "", "br;q=1, gzip;q=0.1": "gzip"} {
		got := do(t, srv.URL, "GET", "/api/console/strings/de", map[string]string{"Accept-Encoding": accept}, nil, 0)
		if got.status != 200 || got.header.Get("Content-Encoding") != want || got.body != first.body {
			t.Errorf("Accept-Encoding %q: %d, Content-Encoding %q, want %q", accept, got.status, got.header.Get("Content-Encoding"), want)
		}
	}
}

func TestStringsCompression(t *testing.T) {
	_, srv := stringsServer(t)
	plain := do(t, srv.URL, "GET", "/api/console/strings/de", nil, nil, 0)
	cases := map[string]string{
		"gzip":              "gzip",
		"gzip, deflate, br": "gzip",
		"deflate, gzip;q=0": "",
		"x-gzip":            "",
		"GZIP":              "gzip",
		"br":                "", // Node sent brotli here
		"identity":          "",
		"gzipped":           "",
		"":                  "",
	}
	for accept, want := range cases {
		headers := map[string]string{}
		if accept != "" {
			headers["Accept-Encoding"] = accept
		}
		got := do(t, srv.URL, "GET", "/api/console/strings/de", headers, nil, 0)
		if g := got.header.Get("Content-Encoding"); g != want {
			t.Errorf("Accept-Encoding %q: Content-Encoding %q, want %q", accept, g, want)
		}
		if got.status != 200 || got.body != plain.body {
			t.Errorf("Accept-Encoding %q: status %d, the decoded body differs: %v", accept, got.status, got.body != plain.body)
		}
		if got.header.Get("ETag") != plain.header.Get("ETag") {
			t.Errorf("Accept-Encoding %q: ETag %q", accept, got.header.Get("ETag"))
		}
	}
	head := do(t, srv.URL, "HEAD", "/api/console/strings/de", map[string]string{"Accept-Encoding": "gzip"}, nil, 0)
	if head.status != 200 || head.body != "" || head.header.Get("Content-Encoding") != "gzip" || head.header.Get("Content-Length") == "" {
		t.Errorf("HEAD: %d, body %q, headers %v", head.status, head.body, head.header)
	}
}

// After an upload the strings endpoint sends the new texts under a new
// revision, also for the languages the uploaded default language fills;
// a language nothing changed keeps its strings, and a deleted one is gone
// (BUGS.md L6).
func TestStringsAfterUploadHaveTheNewRevision(t *testing.T) {
	h, _, _ := handlersFor(t, copyDir(t, "testdata/lang-upload"), time.Now())
	srv := httptest.NewServer(routes(h))
	defer srv.Close()
	get := func(code string) answer { return do(t, srv.URL, "GET", "/api/console/strings/"+code, nil, nil, 0) }
	upload := func(name, content string) {
		t.Helper()
		form := "--B\r\nContent-Disposition: form-data; name=\"file\"; filename=\"" + name + "\"\r\nContent-Type: application/json\r\n\r\n" + content + "\r\n--B--\r\n"
		res := do(t, srv.URL, "POST", "/api/i18n/upload", map[string]string{"Content-Type": "multipart/form-data; boundary=B"}, strings.NewReader(form), int64(len(form)))
		if res.status != 200 {
			t.Fatalf("upload %s: %d %s", name, res.status, res.body)
		}
	}

	de, pl := get("de"), get("pl")
	revision := h.StringsRevision("de")
	upload("de.json", `{"a":"Neu"}`)
	again := get("de")
	if !strings.Contains(again.body, `"a":"Neu"`) || again.header.Get("ETag") == de.header.Get("ETag") {
		t.Errorf("de after the upload: %s, ETag %s", short(again.body), again.header.Get("ETag"))
	}
	if h.StringsRevision("de") == revision || h.StringsURL("de") != "/api/console/strings/de?v="+h.StringsRevision("de") {
		t.Errorf("the revision stayed %s after the upload", revision)
	}
	if got := get("pl"); got.body != pl.body || got.header.Get("ETag") != pl.header.Get("ETag") {
		t.Error("pl changed although nothing it takes changed")
	}

	upload("en.json", `{"a":"A","b":{"c":"C2"}}`)
	if got := get("pl"); !strings.Contains(got.body, `"c":"C2"`) || got.header.Get("ETag") == pl.header.Get("ETag") {
		t.Errorf("pl after an upload of the default language: %s", short(got.body))
	}

	if res := do(t, srv.URL, "DELETE", "/api/i18n/de", nil, nil, 0); res.status != 200 {
		t.Fatalf("delete: %d %s", res.status, res.body)
	}
	if got := get("de"); got.status != 404 {
		t.Errorf("de after the delete: %d", got.status)
	}
}

func TestLanguageSetsTheCookieForTheQuery(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	h, _, _ := handlersFor(t, copyDir(t, "testdata/lang-upload"), now)
	h.SecureCookie = func(*http.Request) bool { return true }
	h.PreferredLanguage = func(r *http.Request) string { return r.Header.Get("X-Pref") }
	cases := []struct {
		query, pref, cookie, accept string
		lang, setCookie             string
	}{
		{"", "", "", "", "en", ""},
		{"lang=de", "pl", "neodesk_lang=en", "pl", "de", "neodesk_lang=de; Max-Age=31536000; Path=/; Expires=Wed, 10 Nov 2027 12:00:00 GMT; SameSite=Lax"},
		{"lang=xx", "pl", "", "", "pl", ""},
		{"", "pl", "neodesk_lang=de", "de", "pl", ""},
		{"", "", "neodesk_lang=de", "pl", "de", ""},
		{"", "", "", "pl;q=0.5, de;q=0.8", "de", ""},
		{"lang[]=de", "", "", "", "en", ""},
		{"lang[toString]=de", "", "", "", "en", ""},
	}
	for _, c := range cases {
		r := &http.Request{URL: &url.URL{Path: "/", RawQuery: c.query}, Header: http.Header{}}
		for name, value := range map[string]string{"X-Pref": c.pref, "Cookie": c.cookie, "Accept-Language": c.accept} {
			if value != "" {
				r.Header.Set(name, value)
			}
		}
		w := httptest.NewRecorder()
		if lang := h.Language(w, r); lang != c.lang {
			t.Errorf("%q: language %q, want %q", c.query, lang, c.lang)
		}
		if got := w.Header().Get("Set-Cookie"); got != c.setCookie {
			t.Errorf("%q: Set-Cookie %q, want %q", c.query, got, c.setCookie)
		}
	}
}

// A multipart request without a body (no Content-Length, no
// Transfer-Encoding) never reaches the form parser.
func TestUploadWithoutABody(t *testing.T) {
	h, _, _ := handlersFor(t, copyDir(t, "testdata/lang-upload"), time.Now())
	srv := httptest.NewServer(routes(h))
	defer srv.Close()
	send := func(extra string) string {
		conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("POST /api/i18n/upload HTTP/1.1\r\nHost: x\r\nConnection: close\r\nContent-Type: multipart/form-data; boundary=B\r\n" + extra + "\r\n"))
		res, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		buf := new(strings.Builder)
		_, _ = bufio.NewReader(res.Body).WriteTo(buf)
		return res.Status[:3] + " " + buf.String()
	}
	if got := send(""); got != `400 {"success":false,"error":"No file uploaded"}` {
		t.Errorf("no length: %s", got)
	}
	if got := send("Content-Length: 0\r\n"); got != `400 {"success":false,"error":"Unexpected end of form"}` {
		t.Errorf("length 0: %s", got)
	}
}

// What the form parser refuses is the uploader's mistake: 413 for a file
// or field over its limit, 400 for the rest, with the parser's message
// and nothing in the server log (BUGS.md L8).
func TestUploadFormRefusalsAre4xx(t *testing.T) {
	part := func(header, content string) string { return "--B\r\n" + header + "\r\n\r\n" + content + "\r\n" }
	file := func(field, name, kind, content string) string {
		return part("Content-Disposition: form-data; name=\""+field+"\"; filename=\""+name+"\"\r\nContent-Type: "+kind, content)
	}
	cases := []struct {
		name, contentType, body string
		status                  int
		message                 string
	}{
		{"file over the limit", "multipart/form-data; boundary=B", file("file", "de.json", "application/json", strings.Repeat(" ", 1<<20+1)) + "--B--\r\n", 413, "File too large"},
		{"field over the limit", "multipart/form-data; boundary=B", part(`Content-Disposition: form-data; name="note"`, strings.Repeat("x", 1<<20+1)) + "--B--\r\n", 413, "Field value too long"},
		{"file in another field", "multipart/form-data; boundary=B", file("other", "de.json", "application/json", "{}") + "--B--\r\n", 400, "Unexpected file field"},
		{"file that is not JSON", "multipart/form-data; boundary=B", file("file", "de.json", "text/plain", "{}") + "--B--\r\n", 400, "Only JSON files allowed"},
		{"truncated form", "multipart/form-data; boundary=B", file("file", "de.json", "application/json", "{}"), 400, "Unexpected end of form"},
		{"broken part header", "multipart/form-data; boundary=B", part("Content-Disposition form-data", "{}") + "--B--\r\n", 400, "Malformed part header"},
		{"part without a name", "multipart/form-data; boundary=B", part("Content-Disposition: form-data", "x") + "--B--\r\n", 400, "Field name missing"},
		{"no boundary", "multipart/form-data", "x", 400, "Multipart: Boundary not found"},
		{"other multipart type", "multipart/mixed; boundary=B", "x", 400, "Unsupported content type: multipart/mixed; boundary=B"},
	}
	h, _, l := handlersFor(t, copyDir(t, "testdata/lang-upload"), time.Now())
	l.take()
	for _, c := range cases {
		r := httptest.NewRequest("POST", "/api/i18n/upload", strings.NewReader(c.body))
		r.Header.Set("Content-Type", c.contentType)
		r.Header.Set("Content-Length", httpx.JSNumberString(float64(len(c.body))))
		w := httptest.NewRecorder()
		h.Upload(w, r)
		if want := `{"success":false,"error":"` + c.message + `"}`; w.Code != c.status || w.Body.String() != want {
			t.Errorf("%s: %d %s; want %d %s", c.name, w.Code, w.Body.String(), c.status, want)
		}
	}
	if lines := l.take(); len(lines) != 0 {
		t.Errorf("log lines %q", lines)
	}
}

// The form may have at most 10 text fields and 12 parts; the parser stops
// at the first one over and answers 413 (BUGS.md L9).
func TestUploadRefusesTooManyParts(t *testing.T) {
	field := `Content-Disposition: form-data; name="note"` + "\r\n\r\nx"
	skipped := "X-Other: 1\r\n\r\nx"
	cases := []struct {
		name    string
		parts   []string
		status  int
		message string
	}{
		{"10 fields", append(slices.Repeat([]string{field}, 10), filePart("fr.json", `{"a":1}`)), 200, ""},
		{"11 fields", append(slices.Repeat([]string{field}, 11), filePart("fr.json", `{"a":1}`)), 413, "Too many fields"},
		{"12 parts", append(slices.Repeat([]string{skipped}, 11), filePart("fr.json", `{"a":1}`)), 200, ""},
		{"13 parts", append(slices.Repeat([]string{skipped}, 12), filePart("fr.json", `{"a":1}`)), 413, "Too many parts"},
		{"13 parts with the file first", append([]string{filePart("fr.json", `{"a":1}`)}, slices.Repeat([]string{skipped}, 12)...), 413, "Too many parts"},
	}
	for _, c := range cases {
		dir := copyDir(t, "testdata/lang-upload")
		h, _, _ := handlersFor(t, dir, time.Now())
		got := postForm(t, h, c.parts...)
		if got.status != c.status || (c.message != "" && got.body != `{"success":false,"error":"`+c.message+`"}`) {
			t.Errorf("%s: %d %s; want %d %s", c.name, got.status, got.body, c.status, c.message)
		}
		if _, err := os.Stat(filepath.Join(dir, "fr.json")); (err == nil) != (c.status == 200) {
			t.Errorf("%s: fr.json written: %v", c.name, err == nil)
		}
	}
}

// Name order as Node's localeCompare with sensitivity "base" gives it.
func TestSortByBaseLettersLikeNode(t *testing.T) {
	want := vectors(t, "collate.json")
	sorts := list(want, "sorts")
	if len(sorts) < 50 {
		t.Fatalf("only %d vectors", len(sorts))
	}
	for i, s := range sorts {
		input := strs(s, "input")
		entries := make([]*Object, len(input))
		for j := range input {
			entries[j] = obj("pos", float64(j))
		}
		sortByBaseLetters(entries, input)
		for j, e := range entries {
			if num(e, "pos") != num(s, "order", httpx.JSNumberString(float64(j))) {
				t.Errorf("sort %d (%q): position %d holds input %v, Node has %v", i, input, j, num(e, "pos"), num(s, "order", httpx.JSNumberString(float64(j))))
				break
			}
		}
	}
}
