package activity

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
)

func TestParsedInfo(t *testing.T) {
	text := func(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }
	for _, tt := range []struct {
		name     string
		peer     peer
		hostname string // the JSON of info.hostname, "" for none
		fails    bool
	}{
		{name: "text: none", peer: peer{}},
		{name: "text: empty", peer: peer{info: text("")}},
		{name: "text: object", peer: peer{info: text(`{"hostname":"a"}`)}, hostname: `"a"`},
		{name: "text: number in it", peer: peer{info: text(`{"hostname":5}`)}, hostname: `5`},
		{name: "text: list", peer: peer{info: text(`[{"hostname":"a"}]`)}},
		{name: "text: number", peer: peer{info: text(`5`)}},
		{name: "text: text", peer: peer{info: text(`"{\"hostname\":\"a\"}"`)}},
		{name: "text: null", peer: peer{info: text(`null`)}, fails: true},
		{name: "text: no JSON", peer: peer{info: text(`{hostname}`)}, fails: true},
		{name: "document: NULL", peer: peer{document: true}},
		{name: "document: null", peer: peer{document: true, info: text(`null`)}},
		{name: "document: object", peer: peer{document: true, info: text(`{"hostname": "a"}`)}, hostname: `"a"`},
		{name: "document: list", peer: peer{document: true, info: text(`[1]`)}},
		{name: "document: number", peer: peer{document: true, info: text(`5`)}},
		{name: "document: flag", peer: peer{document: true, info: text(`true`)}},
		{name: "document: empty text", peer: peer{document: true, info: text(`""`)}},
		{name: "document: JSON in a text", peer: peer{document: true, info: text(`"{\"hostname\":[1]}"`)}, hostname: `[1]`},
		{name: "document: null in a text", peer: peer{document: true, info: text(`"null"`)}, fails: true},
		{name: "document: no JSON in a text", peer: peer{document: true, info: text(`"x"`)}, fails: true},
	} {
		info, err := tt.peer.parsedInfo()
		if (err != nil) != tt.fails {
			t.Errorf("%s: error %v, want one: %v", tt.name, err, tt.fails)
			continue
		}
		hostname := ""
		if name := info.Get("hostname"); name.Truthy() {
			out, _ := name.MarshalJSON()
			hostname = string(out)
		}
		if hostname != tt.hostname {
			t.Errorf("%s: hostname %s, want %s", tt.name, hostname, tt.hostname)
		}
	}
}

// The group is mounted at /api/nd too, for the route a device uploads
// with. There the three read routes step aside, so that GET
// /api/nd/commands and the like reach the routes they are meant for.
func TestTheReadRoutesStepAsideAtTheDeviceMount(t *testing.T) {
	router := kit.NewRouter()
	Register((&kit.Deps{Router: router, Log: kit.NewLogger("silent", true)}).At("/api/nd"))
	if len(router.Routes()) != 4 {
		t.Fatalf("%d routes registered, want the device route and the three read routes", len(router.Routes()))
	}
	for _, path := range []string{"/api/nd", "/api/nd/commands", "/api/nd/D1/top"} {
		rec := httptest.NewRecorder()
		if router.Serve(rec, httptest.NewRequest(http.MethodGet, path, nil)) {
			t.Errorf("GET %s was answered with %d: the route has to pass the request on", path, rec.Code)
		}
	}
}
