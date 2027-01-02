package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/serverzone"
	"github.com/neo-stk/neodesk/neodesk-server/timesync"
)

// TestBillingExportNamesTheBillingDay: an export's file name carries the
// day in the server's time zone, where the billing months begin and end:
// at 11:30 UTC it is already the next day in Auckland (BUGS CM4).
func TestBillingExportNamesTheBillingDay(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.SetTimeSyncService(timesync.NewService(database, timesync.Config{}))
	auckland, _ := time.LoadLocation("Pacific/Auckland")
	t.Cleanup(serverzone.Swap(auckland))
	srv.now = func() time.Time { return time.Date(2026, 3, 14, 11, 30, 0, 0, time.UTC) }
	for path, want := range map[string]string{
		"/api/billing/sessions/export?format=csv": `attachment; filename="billing-sessions-2026-03-15.csv"`,
		"/api/billing/reports/export?format=csv":  `attachment; filename="billing-reports-2026-03-15.csv"`,
	} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "127.0.0.1:50000"
		req = req.WithContext(WithIdentity(req.Context(), consoleBridge))
		rec := httptest.NewRecorder()
		srv.InternalHandler().ServeHTTP(rec, req)
		if got := rec.Header().Get("Content-Disposition"); rec.Code != http.StatusOK || got != want {
			t.Errorf("%s: %d %q, want %q", path, rec.Code, got, want)
		}
	}
}

// TestBillingExportsKeepToTheNamedDevices: device_ids names the devices
// whose sessions and work reports an export holds, so the console can cut
// an export to a limited account's scope as it cuts the lists; an empty
// list holds none, and without the parameter an export holds every device
// (L48).
func TestBillingExportsKeepToTheNamedDevices(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	started := time.Date(2026, 3, 14, 10, 0, 0, 0, time.UTC)
	for _, s := range []struct{ id, device string }{{"sess-one", "DEVONE01"}, {"sess-two", "DEVTWO02"}} {
		if err := database.CreateBillingSession(&db.BillingSession{ID: s.id, DeviceID: s.device, OperatorID: "op", Transport: "rustdesk", Status: "closed", BillingPhase: "included", StartedAt: httpx.TimeOf(started), Currency: "EUR"}); err != nil {
			t.Fatal(err)
		}
		if err := database.CreateBillingWorkReport(&db.BillingWorkReport{SessionID: s.id, OperatorID: "op", Summary: "work on " + s.device}); err != nil {
			t.Fatal(err)
		}
	}
	get := func(path string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.RemoteAddr = "127.0.0.1:50000"
		req = req.WithContext(WithIdentity(req.Context(), consoleBridge))
		rec := httptest.NewRecorder()
		srv.InternalHandler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}
	for _, path := range []string{"/api/billing/sessions/export?format=csv", "/api/billing/reports/export?format=csv"} {
		all := get(path)
		if !strings.Contains(all, "sess-one") || !strings.Contains(all, "sess-two") {
			t.Errorf("%s without device_ids: %q, want both sessions", path, all)
		}
		two := get(path + "&device_ids=DEVTWO02,OTHER")
		if strings.Contains(two, "sess-one") || !strings.Contains(two, "sess-two") {
			t.Errorf("%s for DEVTWO02: %q, want sess-two alone", path, two)
		}
		none := get(path + "&device_ids=")
		if strings.Contains(none, "sess-one") || strings.Contains(none, "sess-two") {
			t.Errorf("%s for no device: %q, want no session", path, none)
		}
	}
}

// TestBillingExportsHoldEverySession: an export holds the sessions and
// reports of every page, and a report names its session's device however old
// the session is.
func TestBillingExportsHoldEverySession(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	const sessions = 620
	for i := range sessions {
		id := fmt.Sprintf("sess-%04d", i)
		if err := database.CreateBillingSession(&db.BillingSession{ID: id, DeviceID: "DEVONE01", OperatorID: "op", Transport: "rustdesk", Status: "closed",
			BillingPhase: "included", StartedAt: httpx.TimeOf(time.Date(2026, 3, 14, 10, 0, i, 0, time.UTC)), Currency: "EUR"}); err != nil {
			t.Fatal(err)
		}
		if err := database.CreateBillingWorkReport(&db.BillingWorkReport{SessionID: id, OperatorID: "op", Summary: "work"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"/api/billing/sessions/export?format=csv", "/api/billing/reports/export?format=csv"} {
		status, body := asConsole(t, srv, http.MethodGet, path, "")
		if got := strings.Count(body, "DEVONE01"); status != http.StatusOK || got != sessions || !strings.Contains(body, "sess-0000") {
			t.Errorf("%s: %d with %d rows, want %d", path, status, got, sessions)
		}
	}
}

// TestAnExportKnowsOfOlderRows: an export stops at its limit and knows
// whether there are older rows.
func TestAnExportKnowsOfOlderRows(t *testing.T) {
	for total, want := range map[int]bool{0: false, exportPage: false, exportRows: false, exportRows + 1: true} {
		rows, more, err := exportPages(func(limit, offset int) ([]int, error) {
			var page []int
			for i := offset; i < min(offset+limit, total); i++ {
				page = append(page, i)
			}
			return page, nil
		}, strconv.Itoa)
		if err != nil || more != want || len(rows) != min(total, exportRows) {
			t.Errorf("%d rows: %d in the export, more %v (%v)", total, len(rows), more, err)
		}
	}
}

// TestBillingReportsExportIsCSVAlone: the API writes the CSV; the PDF is
// the console's, in its reader's language and formats.
func TestBillingReportsExportIsCSVAlone(t *testing.T) {
	srv, _ := newInternalServer(t, nil)
	for format, want := range map[string]int{"csv": http.StatusOK, "": http.StatusOK, "pdf": http.StatusBadRequest, "xml": http.StatusBadRequest} {
		req := httptest.NewRequest(http.MethodGet, "/api/billing/reports/export?format="+format, nil)
		req.RemoteAddr = "127.0.0.1:50000"
		req = req.WithContext(WithIdentity(req.Context(), consoleBridge))
		rec := httptest.NewRecorder()
		srv.InternalHandler().ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("format %q: %d %s, want %d", format, rec.Code, rec.Body.String(), want)
		}
	}
}

// TestBillingSessionsByDeviceAndStatus: the list and the export narrow to a
// device by a part of its ID or name, in any case, and to a status, also when
// its last session is older than the newest hundred.
func TestBillingSessionsByDeviceAndStatus(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	add := func(id, device, name, status string, minute int) {
		if err := database.CreateBillingSession(&db.BillingSession{ID: id, DeviceID: device, DeviceName: name, OperatorID: "op", Transport: "rustdesk", Status: status,
			BillingPhase: "included", StartedAt: httpx.TimeOf(time.Date(2026, 3, 14, 10, minute, 0, 0, time.UTC)), Currency: "EUR"}); err != nil {
			t.Fatal(err)
		}
	}
	add("old-closed", "DEVOLD01", "BÜRO 100%", "closed", 0)
	add("old-pending", "DEVOLD01", "BÜRO 100%", "pending_report", 1)
	for i := range 120 {
		add(fmt.Sprintf("new-%03d", i), "DEVNEW02", "Reception", "closed", 2+i)
	}
	for query, want := range map[string]int{
		"device=old01": 2, "device=b%C3%BCro": 2, "device=0%25": 2, "device=+DEVOLD01+": 2, "device=old01&status=closed": 1,
		"status=pending_report": 1, "device=_": 0, "device=nosuch": 0,
	} {
		for _, path := range []string{"/api/billing/sessions?", "/api/billing/sessions/export?format=csv&"} {
			status, body := asConsole(t, srv, http.MethodGet, path+query, "")
			if got := strings.Count(body, "DEVOLD01"); status != http.StatusOK || got != want || strings.Contains(body, "DEVNEW02") {
				t.Errorf("%s%s: %d with %d sessions of the device, want %d and no others", path, query, status, got, want)
			}
		}
	}
}
