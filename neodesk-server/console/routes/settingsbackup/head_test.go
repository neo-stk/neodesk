package settingsbackup_test

import (
	"net/http"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// TestDownloadHeadSkipsBuildAndAudit verifies #1084:
// HEAD /api/settings/backup and HEAD /api/settings/backup?format=json return 200
// with headers, empty body, and zero audit entries.
func TestDownloadHeadSkipsBuildAndAudit(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w := newWorld(t, db, nil)
		if res := w.SignedOut().Do(http.MethodHead, "/api/settings/backup", ""); res.Status != http.StatusUnauthorized {
			t.Fatalf("signed out HEAD: %d", res.Status)
		}
		if res := w.As("operator").Do(http.MethodHead, "/api/settings/backup", ""); res.Status != http.StatusForbidden {
			t.Fatalf("operator HEAD: %d", res.Status)
		}

		admin := w.As("admin")
		for _, tc := range []struct {
			path     string
			wantType string
		}{
			{"/api/settings/backup", "application/gzip"},
			{"/api/settings/backup?format=json", "application/json; charset=utf-8"},
			{"/api/settings/backup?format=JSON", "application/gzip"},
			{"/api/settings/backup?format=json&format=json", "application/gzip"},
		} {
			res := admin.Do(http.MethodHead, tc.path, "")
			if res.Status != http.StatusOK {
				t.Errorf("HEAD %s: status %d, want 200", tc.path, res.Status)
			}
			if got := res.Header.Get("Content-Type"); got != tc.wantType {
				t.Errorf("HEAD %s: Content-Type = %q, want %q", tc.path, got, tc.wantType)
			}
			if got := res.Header.Get("Cache-Control"); got != "no-store" {
				t.Errorf("HEAD %s: Cache-Control = %q, want no-store", tc.path, got)
			}
			if len(res.Body) != 0 {
				t.Errorf("HEAD %s: body len = %d, want 0", tc.path, len(res.Body))
			}
		}
		if rows := w.AuditRows(); len(rows) != 0 {
			t.Errorf("HEAD produced audit rows: %q", rows)
		}
	})
}
