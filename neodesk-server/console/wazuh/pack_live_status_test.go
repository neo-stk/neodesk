package wazuh

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The live status gives up on a manager that takes the request and never
// answers, and its error says so (#1245).
func TestTheLivePackStatusGivesUpOnASilentManager(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		s, f := testService(t, db), newFake(t)
		id := connect(t, s, f).ID
		f.handle = func(_ http.ResponseWriter, r *http.Request, _ []byte) bool {
			select {
			case <-r.Context().Done():
			case <-time.After(20 * time.Second):
			}
			return false
		}
		s.liveRead = 200 * time.Millisecond
		start := time.Now()
		_, err := s.PackStatus(t.Context(), id, true)
		var re *RequestError
		if !errors.As(err, &re) || re.Message != "no answer in time" {
			t.Errorf("error %v", err)
		}
		// Well below the manager's 20 seconds, with room for a slow runner
		if took := time.Since(start); took > 15*time.Second {
			t.Errorf("gave up after %s", took)
		}
		// What NeoDesk knows itself needs no manager
		if _, err := s.PackStatus(t.Context(), id, false); err != nil {
			t.Errorf("without live: %v", err)
		}
	})
}
