package onboard_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// Quick support while another connection holds the SQLite file past
// every wait (a commit stuck on a slow disk): the answer says the server
// is busy and to try again instead of "Something went wrong on the
// server", and the next try once the file is free makes the session
// (#1123).
func TestQuickSupportSaysTheServerIsBusy(t *testing.T) {
	sdb := storetest.Migrated(t)
	if sdb.IsPostgres() {
		t.Skip("the file lock is SQLite's")
	}
	w := newWorld(t, sdb)
	operator := w.browser("operator")

	release := storetest.HoldFile(t, sdb)
	res := operator.do(http.MethodPost, "/api/support/sessions", `{"name":"Ana"}`)
	release()
	if res.status != http.StatusServiceUnavailable {
		t.Fatalf("quick support under a held file: %d %s; want 503", res.status, res.body)
	}
	got := res.json(t)
	if got["code"] != "database_busy" || got["error"] != "The server is busy saving other changes. Try again in a moment." {
		t.Fatalf("answer %v; want database_busy with its sentence", got)
	}

	if again := operator.do(http.MethodPost, "/api/support/sessions", `{"name":"Ana"}`); again.status != http.StatusCreated {
		t.Fatalf("quick support once the file is free: %d %s", again.status, again.body)
	}
}

// Saving the Companion offer while the file stays locked says the server
// is busy, changes nothing and writes no audit entry; once the file is
// free the next save works.
func TestTheCompanionOfferSaysTheServerIsBusy(t *testing.T) {
	sdb := storetest.Migrated(t)
	w := newWorld(t, sdb)
	admin := w.browser("admin")
	ctx := context.Background()
	release := storetest.HoldFile(t, sdb)
	res := admin.do(http.MethodPut, "/api/support/companion-offer", `{"enabled":false}`)
	release()
	if got := res.json(t); res.status != http.StatusServiceUnavailable || got["code"] != "database_busy" {
		t.Fatalf("save under a held file: %d %s; want 503 database_busy", res.status, res.body)
	}
	var audited int
	if err := sdb.QueryRow(ctx, `SELECT COUNT(*) FROM audit_log WHERE action = 'quick_support_receiver_offer'`).Scan(&audited); err != nil || audited != 0 {
		t.Fatalf("audit entries after the failed save: %d %v; want none", audited, err)
	}
	if res := admin.do(http.MethodGet, "/api/support/companion-offer", ""); res.body != `{"success":true,"enabled":true}` {
		t.Fatalf("offer after the failed save: %s; want it still on", res.body)
	}
	if res := admin.do(http.MethodPut, "/api/support/companion-offer", `{"enabled":false}`); res.status != http.StatusOK {
		t.Fatalf("save once the file is free: %d %s", res.status, res.body)
	}
}
