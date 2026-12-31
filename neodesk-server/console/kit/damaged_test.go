package kit_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// A failure of a request that used a damaged table names the table; other
// requests and other answers stay as they are.
func TestAFailureNamesTheDamagedTable(t *testing.T) {
	db, damage := storetest.Damaged(t)
	answer := func(query string, status int) string {
		r := kit.NameDamagedTable(httptest.NewRequest(http.MethodGet, "/", nil), db)
		_, _ = db.Exec(r.Context(), query)
		w := httptest.NewRecorder()
		kit.Fail(w, r, status, "the route's own")
		return w.Body.String()
	}
	const uses = `DELETE FROM broken`
	if got := answer(uses, 500); !strings.Contains(got, "the route's own") {
		t.Errorf("nothing noted as damaged: %s", got)
	}
	if err := db.SkipDamaged("broken", damage); err != nil {
		t.Fatal(err)
	}
	if got := answer(uses, 500); !strings.Contains(got, `"code":"table_damaged"`) || strings.Contains(got, "the route's own") {
		t.Errorf("the damaged table: %s", got)
	}
	if got := answer(uses, 400); !strings.Contains(got, "the route's own") {
		t.Errorf("a mistake in the request: %s", got)
	}
	if got := answer(`SELECT 1`, 500); !strings.Contains(got, "the route's own") {
		t.Errorf("another failure: %s", got)
	}
}
