package automation_test

import (
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// TestRuleRefusesTheOldCooldownName: a rule that sends its cooldown as
// cooldown_secs is refused with a message that names cooldown_seconds, on
// create and on change, instead of getting the default cooldown.
func TestRuleRefusesTheOldCooldownName(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		seedOne(t, db)
		w := replay.NewWorld(t, db, nil)
		for _, req := range []replay.Request{
			{Role: "admin", Method: "POST", Path: "/api/automation/rules", Body: replay.Text(`{"name":"Old","condition_type":"custom","cooldown_secs":600}`)},
			{Role: "admin", Method: "PATCH", Path: "/api/automation/rules/1", Body: replay.Text(`{"cooldown_secs":600}`)},
		} {
			if got := w.Do(req); got.Status != 400 || !strings.Contains(got.Body, "cooldown_seconds") {
				t.Errorf("%s: %d %s, want 400 naming cooldown_seconds", req.Method, got.Status, got.Body)
			}
		}
	})
}
