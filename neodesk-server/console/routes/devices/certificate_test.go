package devices_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// The console asks for remote_target.connect to trust the first certificate of
// a target, and for remote_target.edit to trust another one in its place.
func TestTrustedCertificateIsReplacedByAnEditor(t *testing.T) {
	first, second := strings.Repeat("ab", 32), strings.Repeat("cd", 32)
	w, api := world(t, storetest.Migrated(t), nil, nil)
	api.On("GET /api/remote-targets/rt_new", 200, `{"id":"rt_new","cert_fingerprint":""}`)
	api.On("GET /api/remote-targets/rt_known", 200, `{"id":"rt_known","cert_fingerprint":"`+first+`"}`)
	for _, c := range []struct {
		role, target, fingerprint string
		status                    int
	}{
		{"operator", "rt_new", second, http.StatusOK},
		{"operator", "rt_known", first, http.StatusOK},
		{"operator", "rt_known", second, http.StatusForbidden},
		{"admin", "rt_known", second, http.StatusOK},
	} {
		api.Calls()
		path := "/api/remote-targets/" + c.target + "/certificate/accept"
		if got := w.As(c.role).Do("POST", path, `{"fingerprint":"`+c.fingerprint+`"}`); got.Status != c.status {
			t.Errorf("%s trusts %s for %s: %d %s, want %d", c.role, c.fingerprint[:4], c.target, got.Status, got.Body, c.status)
		}
		if sent := strings.Contains(strings.Join(api.Calls(), "\n"), "POST "+path); sent != (c.status == http.StatusOK) {
			t.Errorf("%s for %s: sent to the API server %v", c.role, c.target, sent)
		}
	}
}
