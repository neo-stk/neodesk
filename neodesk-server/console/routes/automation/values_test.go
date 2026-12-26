package automation

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// The id rule (kit.Digits first in every route with an id) lets an id
// through that is written with digits and nothing else; an id that does
// not decode to text is no id either (BUGS AU11).
func TestWrittenInDigits(t *testing.T) {
	router := kit.NewRouter()
	mounted := router.Mount("/api/automation")
	mounted.Get("/rules/{id}", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("id " + r.PathValue("id"))) }, kit.Digits("id"))
	mounted.Post("/alerts/{id}/ack", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ack " + r.PathValue("id"))) }, kit.Digits("id"))
	for target, want := range map[string]string{
		"GET /api/automation/rules/1":                           "id 1",
		"GET /api/automation/rules/007":                         "id 007",
		"GET /api/automation/rules/1/":                          "id 1",
		"GET /API/Automation/RULES/12":                          "id 12",
		"GET /api/automation/rules/99999999999999999999":        "id 99999999999999999999",
		"GET /api/automation/rules/1?x=/2a":                     "id 1",
		"POST /api/automation/alerts/45/ack":                    "ack 45",
		"POST /api/automation/alerts/45/ack/":                   "ack 45",
		"GET /api/automation/rules/%31":                         "",
		"GET /api/automation/rules/1%20":                        "",
		"GET /api/automation/rules/%201":                        "",
		"GET /api/automation/rules/1.0":                         "",
		"GET /api/automation/rules/+1":                          "",
		"GET /api/automation/rules/-1":                          "",
		"GET /api/automation/rules/0x1":                         "",
		"GET /api/automation/rules/abc":                         "",
		"GET /api/automation/rules/1a":                          "",
		"GET /api/automation/rules/%EF%BC%91":                   "",
		"GET /api/automation/rules/%D9%A1":                      "",
		"POST /api/automation/alerts/4%35/ack":                  "",
		"POST /api/automation/alerts/x/ack":                     "",
		"POST /api/automation/alerts/ack/ack":                   "",
		"GET /api/automation/rules/1;x":                         "",
		"GET /api/automation/rules/1%2C2":                       "",
		"GET /api/automation/rules/%C3%28":                      "",
		"POST /api/automation/alerts/%ff/ack":                   "",
		"GET /api/automation/rules/" + strings.Repeat("9", 400): "id " + strings.Repeat("9", 400),
	} {
		method, path, _ := strings.Cut(target, " ")
		r := httptest.NewRequest(method, path, nil)
		rec := httptest.NewRecorder()
		answered := router.Serve(rec, r)
		if got := rec.Body.String(); answered != (want != "") || got != want {
			t.Errorf("%s: answered %v with %q, want %q", target, answered, got, want)
		}
	}
}

// Whatever a query string holds, a filter is one text or refused, the
// limit is a whole number from 1 to 500 or refused, and the id rule lets
// through digits only.
func FuzzQueryAndPath(f *testing.F) {
	for _, seed := range []string{"device_id=D1&limit=5", "limit[toString]=1", "device_id[]=a&device_id[]=b", "acknowledged=true", "status[x][y]=1#limit=2", "limit=%zz", "1", "%31", "12/ack", ""} {
		f.Add(seed)
	}
	router := kit.NewRouter()
	router.Mount("/api/automation").Get("/rules/{id}", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(r.PathValue("id"))) }, kit.Digits("id"))
	f.Fuzz(func(t *testing.T, text string) {
		if strings.ContainsAny(text, " \x7f") || strings.IndexFunc(text, func(r rune) bool { return r < 0x21 || r > 0x7e }) >= 0 {
			return
		}
		r, err := http.NewRequest(http.MethodGet, "http://console.test/api/automation/alerts?"+text, nil)
		if err != nil {
			return
		}
		for _, name := range []string{"device_id", "severity", "status"} {
			value, ok := filterOf(r, name)
			if _, given, err := jsbind.QueryText(r.URL.RawQuery, name); ok != (err == nil) || !given && value != "" {
				t.Fatalf("%s of %q = %q, %v", name, text, value, ok)
			}
		}
		if n, ok := limitOf(r); ok && (n < 0 || n > 500) || !ok && n != 0 {
			t.Fatalf("limit of %q = %d, %v", text, n, ok)
		}

		if strings.ContainsAny(text, "?#") {
			return
		}
		p, err := http.NewRequest(http.MethodGet, "http://console.test/api/automation/rules/"+text, nil)
		if err != nil {
			return
		}
		rec := httptest.NewRecorder()
		if router.Serve(rec, p) && rec.Code == http.StatusOK {
			id := strings.TrimSuffix(text, "/")
			if id == "" || strings.Trim(id, "0123456789") != "" || rec.Body.String() != id {
				t.Fatalf("the id rule let %q through as %q", text, rec.Body.String())
			}
		}
	})
}
