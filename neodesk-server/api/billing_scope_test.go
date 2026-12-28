package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/billing"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// billingFixture is scopedFixture with the billing permissions for the
// operator key, which sees PEERBBB2 only, and for both devices a session
// that waits for its work report, one with a report, and a contract.
func billingFixture(t *testing.T) *Server {
	t.Helper()
	srv := scopedFixture(t)
	srv.SetBillingService(billing.NewService(srv.db, nil, 1, true))
	for _, perm := range []string{auth.PermBillingView, auth.PermBillingExport, auth.PermBillingReports} {
		if err := srv.db.SetRolePermission(auth.RoleOperator, perm, true); err != nil {
			t.Fatal(err)
		}
	}
	if err := srv.db.CreateBillingPackage(&db.BillingPackage{ID: "pkg", Name: "Support", Currency: "EUR", IncludedMinutes: 60, RoundingMinutes: 1}); err != nil {
		t.Fatal(err)
	}
	for _, device := range []string{"PEERAAA1", "PEERBBB2"} {
		for id, status := range map[string]string{"open-": billing.StatusPendingReport, "done-": billing.StatusClosed} {
			if err := srv.db.CreateBillingSession(&db.BillingSession{ID: id + device, DeviceID: device, OperatorID: "apikey:operator-key", OperatorName: "somebody",
				Transport: "relay", Status: status, BillingPhase: "included", StartedAt: httpx.TimeOf(time.Now().Add(-time.Hour)), Currency: "EUR"}); err != nil {
				t.Fatal(err)
			}
		}
		if err := srv.db.CreateBillingWorkReport(&db.BillingWorkReport{SessionID: "done-" + device, OperatorID: "somebody", Summary: "work on " + device}); err != nil {
			t.Fatal(err)
		}
		if err := srv.db.CreateBillingContract(&db.BillingContract{ID: "contract-" + device, TargetType: db.BillingTargetDevice, TargetKey: device,
			TargetName: "name of " + device, PackageID: "pkg", Status: billing.ContractActive, RemainingMinutes: 60, Currency: "EUR"}); err != nil {
			t.Fatal(err)
		}
	}
	return srv
}

// TestBillingKeepsToTheDeviceScope: on the API port a caller that sees only
// part of the devices gets the billing data of those, with and without ids
// in the query, and the console's own identity gets all of it.
func TestBillingKeepsToTheDeviceScope(t *testing.T) {
	srv := billingFixture(t)
	key := map[string]string{"X-API-Key": testOperatorKey}
	for _, path := range []string{
		"/api/billing/sessions", "/api/billing/sessions?limit=1", "/api/billing/reports", "/api/billing/reports?limit=1", "/api/billing/contracts",
		"/api/billing/sessions/export?format=csv", "/api/billing/reports/export?format=csv",
		"/api/billing/sessions/export?format=csv&device_ids=PEERAAA1,PEERBBB2", "/api/billing/reports/export?format=csv&device_ids=PEERAAA1,PEERBBB2",
		"/api/billing/packages/pkg/preview", "/api/billing/packages/pkg/preview?contract_ids=contract-PEERAAA1,contract-PEERBBB2",
	} {
		status, body := listenerCall(t, srv, http.MethodGet, path, "", key)
		if status != http.StatusOK || strings.Contains(body, "PEERAAA1") || !strings.Contains(body, "PEERBBB2") {
			t.Errorf("GET %s: %d %s, want PEERBBB2 alone", path, status, body)
		}
		if strings.Contains(path, "limit=1") {
			continue
		}
		if status, body := asConsole(t, srv, http.MethodGet, path, ""); status != http.StatusOK || !strings.Contains(body, "PEERAAA1") || !strings.Contains(body, "PEERBBB2") {
			t.Errorf("GET %s in process: %d %s, want both devices", path, status, body)
		}
	}
	for _, path := range []string{"/api/billing/sessions/export?format=csv&device_ids=PEERAAA1", "/api/billing/reports/export?format=csv&device_ids=PEERAAA1",
		"/api/billing/packages/pkg/preview?contract_ids=contract-PEERAAA1"} {
		if status, body := listenerCall(t, srv, http.MethodGet, path, "", key); status != http.StatusOK || strings.Contains(body, "PEER") {
			t.Errorf("GET %s: %d %s, want no device", path, status, body)
		}
		if status, body := asConsole(t, srv, http.MethodGet, path, ""); status != http.StatusOK || !strings.Contains(body, "PEERAAA1") || strings.Contains(body, "PEERBBB2") {
			t.Errorf("GET %s in process: %d %s, want PEERAAA1 alone", path, status, body)
		}
	}
	for _, path := range []string{"/api/billing/sessions/open-%s", "/api/billing/sessions/pending?device_id=%s", "/api/billing/check?device_id=%s"} {
		for device, want := range map[string]int{"PEERAAA1": http.StatusForbidden, "UNKNOWN9": http.StatusForbidden, "PEERBBB2": http.StatusOK} {
			if device == "UNKNOWN9" && strings.Contains(path, "open-") {
				continue
			}
			at := strings.Replace(path, "%s", device, 1)
			if status, body := listenerCall(t, srv, http.MethodGet, at, "", key); status != want {
				t.Errorf("GET %s: %d %s, want %d", at, status, body, want)
			}
		}
	}
}

// TestWorkReportsOfOwnSessions: a caller files the work report of a session
// of a device it sees, and without user.edit only when it is the session's
// operator.
func TestWorkReportsOfOwnSessions(t *testing.T) {
	srv := billingFixture(t)
	report := func(session string) int {
		status, _ := listenerCall(t, srv, http.MethodPost, "/api/billing/sessions/"+session+"/report", `{"summary":"done"}`, map[string]string{"X-API-Key": testOperatorKey})
		return status
	}
	mine, err := srv.db.GetBillingSession("open-PEERBBB2")
	if err != nil {
		t.Fatal(err)
	}
	mine.ID, mine.OperatorID, mine.OperatorName = "other-PEERBBB2", "somebody", "somebody"
	if err := srv.db.CreateBillingSession(mine); err != nil {
		t.Fatal(err)
	}
	for session, want := range map[string]int{"open-PEERAAA1": http.StatusForbidden, "other-PEERBBB2": http.StatusForbidden, "nosuch": http.StatusBadRequest, "open-PEERBBB2": http.StatusOK} {
		if got := report(session); got != want {
			t.Errorf("report of %s: %d, want %d", session, got, want)
		}
	}
	if err := srv.db.SetRolePermission(auth.RoleOperator, auth.PermUserEdit, true); err != nil {
		t.Fatal(err)
	}
	if got := report("other-PEERBBB2"); got != http.StatusOK {
		t.Errorf("report of another operator's session with user.edit: %d, want 200", got)
	}
}
