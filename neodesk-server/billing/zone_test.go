package billing

import (
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/db"
	"github.com/neo-stk/neodesk/neodesk-server/serverzone"
)

// Billing months begin and end in the server's time zone: at 11:30 UTC on
// 31 March it is already April in Auckland, so the contract's period
// rolls over and the closed month is kept under the zone's name.
func TestBillingMonthsUseTheServerZone(t *testing.T) {
	auckland, err := time.LoadLocation("Pacific/Auckland")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(serverzone.Swap(auckland))
	eachDatabase(t, func(t *testing.T, database db.Database) {
		if err := database.CreateBillingPackage(&db.BillingPackage{ID: "pkg", Name: "Support", IncludedMinutes: 600, RoundingMinutes: 1, Currency: "EUR"}); err != nil {
			t.Fatal(err)
		}
		if err := database.CreateBillingContract(&db.BillingContract{ID: "c1", TargetType: db.BillingTargetDevice, TargetKey: "DEV1",
			PackageID: "pkg", Status: ContractActive, RemainingMinutes: 500, Currency: "EUR", CurrentPeriodYM: "2026-03"}); err != nil {
			t.Fatal(err)
		}
		svc := NewService(database, nil, 1, false)
		svc.now = func() time.Time { return time.Date(2026, 3, 31, 10, 30, 0, 0, time.UTC) }
		if err := svc.EnsureContractPeriod(mustContract(t, database)); err != nil {
			t.Fatal(err)
		}
		if c := mustContract(t, database); c.CurrentPeriodYM != "2026-03" {
			t.Fatalf("at 23:30 on 31 March in Auckland the period is %s", c.CurrentPeriodYM)
		}
		svc.now = func() time.Time { return time.Date(2026, 3, 31, 11, 30, 0, 0, time.UTC) }
		if err := svc.EnsureContractPeriod(mustContract(t, database)); err != nil {
			t.Fatal(err)
		}
		if c := mustContract(t, database); c.CurrentPeriodYM != "2026-04" {
			t.Fatalf("at 00:30 on 1 April in Auckland the period is %s", c.CurrentPeriodYM)
		}
		closed, err := database.GetBillingPeriodTotal("c1", "2026-03")
		if err != nil || closed == nil || closed.Timezone != "Pacific/Auckland" {
			t.Fatalf("closed March: %+v %v, want it kept under Pacific/Auckland", closed, err)
		}
	})
}
