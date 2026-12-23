package wazuh

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	core "github.com/neodeskapp/neodesk/neodesk-server/console/wazuh"
)

// The agent routes say why they refused (#1024): a Wazuh version NeoDesk
// doesn't work with has its own code, and an upgrade Wazuh didn't take is
// no failed registration.
func TestAgentRefusalsNameTheirReason(t *testing.T) {
	h := &handlers{}
	version := func(text string) core.Version { v, _ := core.ParseVersion(text); return v }
	for _, c := range []struct {
		err    error
		status int
		want   []string
	}{
		{&core.UnsupportedVersionError{Version: version("5.0.0"), Min: version("4.8.0")}, http.StatusConflict,
			[]string{`"code":"version_unsupported"`, "Wazuh 5.0.0 is not supported yet. NeoDesk works with Wazuh 4.x from 4.8.0 on."}},
		{&core.UnsupportedVersionError{Version: version("4.7.1"), Min: version("4.8.0"), TooOld: true}, http.StatusConflict,
			[]string{`"code":"version_unsupported"`, "Wazuh 4.7.1 is too old. NeoDesk works with Wazuh 4.8.0 and later."}},
		{&core.RequestError{Message: "no answer"}, http.StatusBadGateway, []string{`"code":"wazuh_failed"`, "didn't do what NeoDesk asked: Wazuh's API: no answer"}},
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		if !h.agentJobRefused(w, r, c.err) && !h.installRefused(w, r, c.err) {
			t.Errorf("%v: left to the generic server error", c.err)
			continue
		}
		for _, want := range c.want {
			if w.Code != c.status || !strings.Contains(w.Body.String(), want) {
				t.Errorf("%v: %d %s, want %d with %s", c.err, w.Code, w.Body, c.status, want)
			}
		}
	}
}
