package activity

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
)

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
