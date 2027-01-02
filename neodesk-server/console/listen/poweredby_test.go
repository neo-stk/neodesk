package listen

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/poweredby"
)

// The "use HTTPS" page ends with the "Powered by NeoDesk" line when the
// server says its pages carry the badge (custom branding mode), and has no
// trace of it otherwise. Its policy allows no image, so it is the line.
func TestPublicHostPagePoweredBy(t *testing.T) {
	t.Cleanup(func() { poweredby.Decide(nil) })
	h := PublicHostPage(5443)
	get := func() (string, http.Header) {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://placeholder/", nil))
		return w.Body.String(), w.Header()
	}
	const line = `<p class="nd-powered-by"><a href="https://neode.sk" rel="noopener noreferrer">Powered by NeoDesk</a>, https://neode.sk</p>`

	shown := false
	for _, registered := range []bool{false, true} {
		if registered {
			poweredby.Decide(func() bool { return shown })
		}
		if body, _ := get(); strings.Contains(body, "neode.sk") || strings.Contains(body, "Powered") {
			t.Errorf("registered %v, the server says no: the page has the badge: %s", registered, body)
		}
	}
	shown = true
	body, header := get()
	if !strings.Contains(body, line+"\n</body>") {
		t.Errorf("the server says yes: the page does not end with the badge's line:\n%s", body)
	}
	if header.Get("Content-Length") != strconv.Itoa(len(body)) || header.Get("Content-Security-Policy") != "default-src 'none'" {
		t.Errorf("headers with the badge: %v", header)
	}
	if strings.Contains(body, "<img") || strings.Contains(body, "data:") {
		t.Error("the page carries an image its policy forbids")
	}
}
