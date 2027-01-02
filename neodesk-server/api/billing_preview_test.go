package api

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/serverzone"
)

// previewCall answers GET path on the internal handler as the console.
func previewCall(t *testing.T, srv *Server, path string) (int, map[string]any) {
	t.Helper()
	status, body := asConsole(t, srv, http.MethodGet, path, "")
	var out map[string]any
	_ = json.Unmarshal([]byte(body), &out)
	return status, out
}

func previewPackage(t *testing.T, database db.Database) {
	t.Helper()
	if err := database.CreateBillingPackage(&db.BillingPackage{ID: "pkg-preview", Name: "Support", IncludedMinutes: 600, Currency: "EUR"}); err != nil {
		t.Fatal(err)
	}
}

// TestBillingPackagePreviewUsesTheServerClock: the month a preview shows
// by default, and the first of the months it offers, is the server
// clock's month in the server's time zone, not the host's wall clock.
func TestBillingPackagePreviewUsesTheServerClock(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(serverzone.Swap(berlin))
	srv.now = func() time.Time { return time.Date(2025, 3, 31, 22, 30, 0, 0, time.UTC) }
	previewPackage(t, database)
	code, out := previewCall(t, srv, "/api/billing/packages/pkg-preview/preview")
	if code != http.StatusOK {
		t.Fatalf("preview: %d %v", code, out)
	}
	if out["period_ym"] != "2025-04" {
		t.Errorf("period_ym = %v, want 2025-04 (22:30 UTC on 31 March is April in Berlin)", out["period_ym"])
	}
	if periods, _ := out["available_periods"].([]any); len(periods) == 0 || periods[0] != "2025-04" {
		t.Errorf("available_periods = %v, want 2025-04 first", out["available_periods"])
	}
}

// TestBillingPackagePreviewKeepsCurrenciesApart: a month whose totals are
// in more than one currency (a total kept from before the package's
// currency changed) shows one line per currency and never adds them up.
func TestBillingPackagePreviewKeepsCurrenciesApart(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	previewPackage(t, database)
	for _, c := range []struct{ id, target string }{{"c-one", "PEERAAA1"}, {"c-two", "PEERBBB2"}, {"c-three", "ORG3"}} {
		if err := database.CreateBillingContract(&db.BillingContract{ID: c.id, TargetType: db.BillingTargetDevice, TargetKey: c.target, PackageID: "pkg-preview", Status: "active"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, pt := range []db.BillingPeriodTotal{
		{ContractID: "c-one", PackageID: "pkg-preview", PeriodYM: "2025-03", Timezone: "UTC", OverageMinutes: 10, AmountOverageMinor: 1250, Currency: "EUR"},
		{ContractID: "c-two", PackageID: "pkg-preview", PeriodYM: "2025-03", Timezone: "UTC", OverageMinutes: 5, AmountOverageMinor: 300, Currency: "JPY"},
		{ContractID: "c-three", PackageID: "pkg-preview", PeriodYM: "2025-03", Timezone: "UTC", OverageMinutes: 2, AmountOverageMinor: 50, Currency: "EUR"},
	} {
		if err := database.UpsertBillingPeriodTotal(&pt); err != nil {
			t.Fatal(err)
		}
	}
	code, out := previewCall(t, srv, "/api/billing/packages/pkg-preview/preview?period=2025-03")
	if code != http.StatusOK {
		t.Fatalf("preview: %d %v", code, out)
	}
	raw, _ := json.Marshal(out["overage_totals"])
	if want := `[{"amount_minor":1300,"currency":"EUR"},{"amount_minor":300,"currency":"JPY"}]`; string(raw) != want {
		t.Errorf("overage_totals = %s, want %s", raw, want)
	}
}

// A month keeps the limit it had: a later change of the package's minutes
// moves the current month, not a past one.
func TestBillingPackagePreviewKeepsAPastMonthsLimit(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	srv.now = func() time.Time { return time.Date(2025, 4, 10, 12, 0, 0, 0, time.UTC) }
	previewPackage(t, database)
	if err := database.CreateBillingContract(&db.BillingContract{ID: "c-one", TargetType: db.BillingTargetDevice, TargetKey: "PEERAAA1", PackageID: "pkg-preview", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertBillingPeriodTotal(&db.BillingPeriodTotal{ContractID: "c-one", PackageID: "pkg-preview", PeriodYM: "2025-03", Timezone: "UTC", IncludedMinutesUsed: 200, IncludedLimitSnapshot: 300, Currency: "EUR"}); err != nil {
		t.Fatal(err)
	}
	for period, want := range map[string]float64{"2025-03": 300, "2025-04": 600} {
		code, out := previewCall(t, srv, "/api/billing/packages/pkg-preview/preview?period="+period)
		if code != http.StatusOK || out["included_limit"] != want {
			t.Errorf("%s: %d, limit %v, want %v", period, code, out["included_limit"], want)
		}
	}
}

// Included minutes belong to a contract. What the contracts of a package have
// left is added up: one that used up its own takes nothing from another.
func TestBillingPackagePreviewAddsUpItsContracts(t *testing.T) {
	srv, database := newInternalServer(t, nil)
	now := time.Now().UTC()
	srv.now = func() time.Time { return now }
	t.Cleanup(serverzone.Swap(time.UTC))
	month := now.Format("2006-01")
	previewPackage(t, database)
	for id, used := range map[string]int{"c-one": 400, "c-two": 400, "c-full": 600, "c-unused": 0} {
		if err := database.CreateBillingContract(&db.BillingContract{ID: id, TargetType: db.BillingTargetDevice, TargetKey: id, PackageID: "pkg-preview", Status: "active", RemainingMinutes: 600}); err != nil {
			t.Fatal(err)
		}
		// c-unused is still in an earlier month, with what was left then
		from, left := month, 600
		if used == 0 {
			from, left = "2020-01", 5
		}
		if _, err := database.RollBillingPeriod(id, "", from, "UTC", left); err != nil {
			t.Fatal(err)
		}
		if used > 0 {
			if _, err := database.TakeBillingIncluded(db.BillingIncludedUse{ContractID: id, PackageID: "pkg-preview", PeriodYM: month, Timezone: "UTC", Currency: "EUR", Minutes: used, Limit: 600}); err != nil {
				t.Fatal(err)
			}
		}
		if err := database.UpsertBillingPeriodTotal(&db.BillingPeriodTotal{ContractID: id, PackageID: "pkg-preview", PeriodYM: "2025-03", Timezone: "UTC", IncludedMinutesUsed: used / 2, IncludedLimitSnapshot: 300, Currency: "EUR"}); err != nil {
			t.Fatal(err)
		}
	}
	for period, want := range map[string][3]float64{month: {2400, 1400, 1000}, "2025-03": {1200, 700, 500}, "2025-02": {600, 0, 600}} {
		_, out := previewCall(t, srv, "/api/billing/packages/pkg-preview/preview?period="+period)
		if got := [3]any{out["included_limit"], out["included_minutes_used"], out["remaining_minutes"]}; got != [3]any{want[0], want[1], want[2]} {
			t.Errorf("%s: limit, used and left are %v, want %v", period, got, want)
		}
	}
}
