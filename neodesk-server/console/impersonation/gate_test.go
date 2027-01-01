package impersonation

import (
	"net/http/httptest"
	"testing"
)

// The gate refuses the reads on its lists by the path alone too, for what
// answers them without a route of a table.
func TestReadsRefusedByThePathAlone(t *testing.T) {
	g := &gate{}
	for path, want := range map[string]verdict{
		"/api/keys/api":        refused,
		"/API/Keys/Api/":       refused,
		"/remote-dashboard":    refused,
		"/api/remote/anything": refused,
		"/remote/session/1":    refused,
		"/api/devices":         pass,
		"/":                    pass,
	} {
		if got, why := g.decide(httptest.NewRequest("GET", path, nil)); got != want {
			t.Errorf("GET %s: %v (%s), want %v", path, got, why, want)
		}
	}
}
