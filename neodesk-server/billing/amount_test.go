package billing

import (
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// startAmountSession is a contract for device DEV1 on a package in
// currency, with included minutes left, and a running session of
// operator OP1 that started at started; the service's clock stands at now.
func startAmountSession(t *testing.T, database db.Database, currency string, included int, hourly, overage int64, started, now time.Time) (*Service, *activeSession) {
	t.Helper()
	if err := database.CreateBillingPackage(&db.BillingPackage{ID: "pkg", Name: "Support", IncludedMinutes: included, RoundingMinutes: 1,
		OverageRateMinor: overage, Currency: currency}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateBillingContract(&db.BillingContract{ID: "c1", TargetType: db.BillingTargetDevice, TargetKey: "DEV1",
		PackageID: "pkg", Status: ContractActive, RemainingMinutes: included, HourlyRateMinor: hourly}); err != nil {
		t.Fatal(err)
	}
	svc := NewService(database, nil, 1, false)
	svc.now = func() time.Time { return started }
	_ = svc.EnsureContractPeriod(mustContract(t, database))
	svc.now = func() time.Time { return now }
	if err := database.CreateBillingSession(&db.BillingSession{ID: "s1", ContractID: "c1", DeviceID: "DEV1", OperatorID: "OP1", RelayUUID: "r1",
		Transport: "rustdesk", Status: StatusActive, BillingPhase: PhaseIncluded, StartedAt: httpx.TimeOf(started), Currency: currency}); err != nil {
		t.Fatal(err)
	}
	c := mustContract(t, database)
	if c.Currency != currency {
		t.Fatalf("contract currency %q, want the package's %q", c.Currency, currency)
	}
	return svc, &activeSession{ID: "s1", ContractID: "c1", RelayUUID: "r1", StartedAt: started,
		RemainingAtStart: c.RemainingMinutes, HourlyRate: c.HourlyRateMinor, OverageRate: overage, Currency: c.Currency, Phase: PhaseIncluded}
}

// TestSessionAmountsInMinorUnits: a session's amounts are billed minutes x
// rate per hour / 60 in the currency's minor units, rounded half away
// from zero, for a currency without minor units, with two and with
// three digits. The month's total takes the session's overage amount
// in the session's currency.
func TestSessionAmountsInMinorUnits(t *testing.T) {
	started := time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		currency                  string
		included, overageMin      int
		hourly, overage           int64
		wantIncluded, wantOverage int64
	}{
		// 3 x 1001 / 60 = 50.05 yen, 3 x 1010 / 60 = 50.5 yen
		{"JPY", 3, 3, 1001, 1010, 50, 51},
		// 1 x 99.90 / 60 = 1.665 EUR, 2 x 0.45 / 60 = 0.015 EUR
		{"EUR", 1, 2, 9990, 45, 167, 2},
		// 7 x 25.500 / 60 = 2.975 BHD, 3 x 1.230 / 60 = 0.0615 BHD
		{"BHD", 7, 3, 25500, 1230, 2975, 62},
	} {
		t.Run(tc.currency, func(t *testing.T) {
			eachDatabase(t, func(t *testing.T, database db.Database) {
				now := started.Add(time.Duration(tc.included+tc.overageMin) * time.Minute)
				svc, a := startAmountSession(t, database, tc.currency, tc.included, tc.hourly, tc.overage, started, now)
				svc.finalizeSession(a)
				sess := finished(t, database)
				if sess.BilledMinutes != tc.included+tc.overageMin || sess.OverageMinutes != tc.overageMin {
					t.Fatalf("billed %d minutes, %d over; want %d, %d", sess.BilledMinutes, sess.OverageMinutes, tc.included+tc.overageMin, tc.overageMin)
				}
				if sess.AmountIncludedMinor != tc.wantIncluded || sess.AmountOverageMinor != tc.wantOverage || sess.Currency != tc.currency {
					t.Errorf("session amounts %d + %d %s, want %d + %d %s", sess.AmountIncludedMinor, sess.AmountOverageMinor, sess.Currency,
						tc.wantIncluded, tc.wantOverage, tc.currency)
				}
				pt, err := database.GetBillingPeriodTotal("c1", "2026-03")
				if err != nil || pt == nil {
					t.Fatalf("period total: %+v, %v", pt, err)
				}
				if pt.AmountOverageMinor != tc.wantOverage || pt.Currency != tc.currency {
					t.Errorf("period total %d %s, want %d %s", pt.AmountOverageMinor, pt.Currency, tc.wantOverage, tc.currency)
				}
			})
		})
	}
}

// TestSessionAcrossMonthsIsRoundedOnce: a session that crosses into the
// next billing month is rounded once, on all its minutes, and the two
// months' totals add up to its amount. At 0.70 an hour, 1 minute in
// March and 2 in April are 0.035 EUR: rounded per month it would be
// 0.01 + 0.02.
func TestSessionAcrossMonthsIsRoundedOnce(t *testing.T) {
	eachDatabase(t, func(t *testing.T, database db.Database) {
		started := time.Date(2026, 3, 31, 23, 59, 0, 0, time.UTC)
		now := time.Date(2026, 4, 1, 0, 2, 0, 0, time.UTC)
		svc, a := startAmountSession(t, database, "EUR", 0, 0, 70, started, now)
		svc.finalizeSession(a)
		sess := finished(t, database)
		if sess.OverageMinutes != 3 || sess.AmountOverageMinor != 4 {
			t.Fatalf("session: %d minutes over for %d, want 3 for 4", sess.OverageMinutes, sess.AmountOverageMinor)
		}
		var sum int64
		for _, period := range []string{"2026-03", "2026-04"} {
			pt, err := database.GetBillingPeriodTotal("c1", period)
			if err != nil || pt == nil {
				t.Fatalf("period %s: %+v, %v", period, pt, err)
			}
			sum += pt.AmountOverageMinor
		}
		if sum != sess.AmountOverageMinor {
			t.Errorf("the months add up to %d, the session is %d", sum, sess.AmountOverageMinor)
		}
	})
}
