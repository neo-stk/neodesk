package settings_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// TestAuditLogReadsPastTheNewest500: a page reads at most 500 entries at
// a time, and offset reads the ones after them, so that the audit log
// page reaches entries older than the newest 500.
func TestAuditLogReadsPastTheNewest500(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		s := newSite(t, db, nil, nil)
		if _, err := db.Exec(t.Context(), `DELETE FROM audit_log`); err != nil {
			t.Fatal(err)
		}
		for i := range 620 {
			when := fmt.Sprintf("2026-11-%02d %02d:%02d:00", 1+i/600, (i/60)%10, i%60)
			if _, err := db.Exec(t.Context(), `INSERT INTO audit_log (action, details, created_at) VALUES (?, ?, ?)`,
				"settings_changed", fmt.Sprintf("entry %d", i), when); err != nil {
				t.Fatal(err)
			}
		}
		admin := s.As("admin")
		read := func(query string) []string {
			t.Helper()
			res := admin.Do("GET", "/api/settings/audit?"+query, "")
			var body struct {
				Data []struct{ Details string }
			}
			if err := json.Unmarshal([]byte(res.Body), &body); err != nil || res.Status != 200 {
				t.Fatalf("%s: %d %s", query, res.Status, res.Body)
			}
			out := make([]string, len(body.Data))
			for i, row := range body.Data {
				out[i] = row.Details
			}
			return out
		}
		first := read("limit=500")
		if len(first) != 500 || first[0] != "entry 619" || first[499] != "entry 120" {
			t.Fatalf("first 500: %d entries, %q to %q", len(first), first[0], first[len(first)-1])
		}
		rest := read("limit=500&offset=500")
		if len(rest) != 120 || rest[0] != "entry 119" || rest[119] != "entry 0" {
			t.Errorf("after 500: %d entries, %q to %q", len(rest), rest[0], rest[len(rest)-1])
		}
		for _, odd := range []string{"offset=-5", "offset=abc", "offset="} {
			if got := read("limit=1&" + odd); len(got) != 1 || got[0] != "entry 619" {
				t.Errorf("%s: %q, want the newest entry", odd, got)
			}
		}
	})
}
