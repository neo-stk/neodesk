package onboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/clientrelease"
	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
)

// The invite page without JavaScript goes out within pageOfferWait when
// the client release isn't at hand and GitHub doesn't answer: the e2e
// test of the page timed out once waiting 30 s for GitHub (#518).
func TestTheInvitePageDoesNotWaitForASlowRelease(t *testing.T) {
	release := make(chan struct{})
	slow := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer slow.Close()
	defer close(release)
	host := strings.TrimPrefix(slow.URL, "https://")
	h := &handlers{d: &kit.Deps{}, releases: clientrelease.New(clientrelease.Options{
		DataDir: t.TempDir(), APIBase: slow.URL, HTTP: slow.Client(), AllowedHosts: map[string]bool{host: true, strings.Split(host, ":")[0]: true},
		Getenv: func(string) string { return "" },
	})}
	r := httptest.NewRequest(http.MethodGet, "http://desk.example/join/ABCD2345", nil)
	start := time.Now()
	page := h.noScriptJoin(r, "ABCD2345")
	if took := time.Since(start); took > pageOfferWait+2*time.Second {
		t.Fatalf("the page took %s", took)
	}
	if took := time.Since(start); took < pageOfferWait {
		t.Fatalf("the release did not wait for GitHub (%s): the test checks nothing", took)
	}
	if !strings.Contains(page, "ABCD-2345") {
		t.Errorf("the page lacks the code: %s", page)
	}
}
