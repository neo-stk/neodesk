package billing

import (
	"sync"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// anotherSession is a second running session of startAmountSession's
// contract, id, that started at started.
func anotherSession(t *testing.T, database db.Database, a *activeSession, id string, started time.Time) *activeSession {
	t.Helper()
	if err := database.CreateBillingSession(&db.BillingSession{ID: id, ContractID: "c1", DeviceID: "DEV1", OperatorID: "OP1", RelayUUID: "relay-" + id,
		Transport: "rustdesk", Status: StatusActive, BillingPhase: PhaseIncluded, StartedAt: httpx.TimeOf(started), Currency: a.Currency}); err != nil {
		t.Fatal(err)
	}
	b := *a
	b.ID, b.RelayUUID, b.StartedAt, b.MonthStartedAt = id, "relay-"+id, started, started
	return &b
}

// used are the included and overage minutes of the sessions together.
func used(t *testing.T, database db.Database, ids ...string) (included, overage int) {
	t.Helper()
	for _, id := range ids {
		sess, err := database.GetBillingSession(id)
		if err != nil || sess == nil {
			t.Fatal(err)
		}
		included, overage = included+sess.IncludedMinutesUsed, overage+sess.OverageMinutes
	}
	return included, overage
}

func monthOf(t *testing.T, database db.Database, period string) (included, overage int) {
	t.Helper()
	pt, err := database.GetBillingPeriodTotal("c1", period)
	if err != nil || pt == nil {
		t.Fatalf("total of %s: %+v %v", period, pt, err)
	}
	return pt.IncludedMinutesUsed, pt.OverageMinutes
}

// TestSessionsShareTheIncludedMinutes: sessions of one contract that run at
// the same time use its included minutes once, whether they end one after
// the other or together, and the month's total says the same.
func TestSessionsShareTheIncludedMinutes(t *testing.T) {
	started := time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)
	for _, together := range []bool{false, true} {
		eachDatabase(t, func(t *testing.T, database db.Database) {
			svc, a := startAmountSession(t, database, "EUR", 60, 0, 6000, started, started.Add(time.Hour))
			ids, sessions := []string{"s1"}, []*activeSession{a}
			for _, id := range []string{"s2", "s3", "s4"} {
				ids, sessions = append(ids, id), append(sessions, anotherSession(t, database, a, id, started))
			}
			var wg sync.WaitGroup
			for _, s := range sessions {
				wg.Add(1)
				end := func() { defer wg.Done(); svc.finalizeSession(s) }
				if together {
					go end()
				} else {
					end()
				}
			}
			wg.Wait()
			if included, overage := used(t, database, ids...); included != 60 || overage != 180 {
				t.Errorf("together %v: %d included and %d over, want 60 and 180", together, included, overage)
			}
			if included, overage := monthOf(t, database, "2026-03"); included != 60 || overage != 180 {
				t.Errorf("together %v: March has %d included and %d over, want 60 and 180", together, included, overage)
			}
			if c := mustContract(t, database); c.RemainingMinutes != 0 {
				t.Errorf("together %v: %d minutes left", together, c.RemainingMinutes)
			}
		})
	}
}

// TestMonthsKeepTheirIncludedMinutes: sessions over the end of a month use
// the included minutes of each month for their part in it, also after the
// contract went on to the new month, so the new month's minutes lose only
// what was used in it.
func TestMonthsKeepTheirIncludedMinutes(t *testing.T) {
	eachDatabase(t, func(t *testing.T, database db.Database) {
		started := time.Date(2026, 3, 31, 23, 0, 0, 0, time.UTC)
		svc, a := startAmountSession(t, database, "EUR", 100, 0, 6000, started, started.Add(90*time.Minute))
		b := anotherSession(t, database, a, "s2", started)
		svc.finalizeSession(a)
		if c := mustContract(t, database); c.CurrentPeriodYM != "2026-04" || c.RemainingMinutes != 70 {
			t.Fatalf("after the first session: %s with %d minutes left, want 2026-04 with 70", c.CurrentPeriodYM, c.RemainingMinutes)
		}
		svc.finalizeSession(b)
		if included, overage := monthOf(t, database, "2026-03"); included != 100 || overage != 20 {
			t.Errorf("March: %d included and %d over, want 100 and 20", included, overage)
		}
		if included, overage := monthOf(t, database, "2026-04"); included != 60 || overage != 0 {
			t.Errorf("April: %d included and %d over, want 60 and 0", included, overage)
		}
		if c := mustContract(t, database); c.RemainingMinutes != 40 {
			t.Errorf("April has %d minutes left, want 40", c.RemainingMinutes)
		}
		if included, overage := used(t, database, "s1", "s2"); included != 160 || overage != 20 {
			t.Errorf("the sessions: %d included and %d over, want 160 and 20", included, overage)
		}
	})
}

// TestASessionOverAMonthsEndIsOneSession: rounding, free seconds and the
// minimum charge apply once to a session over the end of a month, whether
// or not a tick saw the boundary while it ran.
func TestASessionOverAMonthsEndIsOneSession(t *testing.T) {
	started := time.Date(2026, 3, 31, 23, 59, 0, 0, time.UTC)
	for _, c := range []struct {
		name         string
		round        int
		rules        *db.BillingRuleOverrides
		length       time.Duration
		march, april int
	}{
		{"rounded up to 15 minutes", 15, nil, 2 * time.Minute, 1, 14},
		{"free below 100 seconds", 1, &db.BillingRuleOverrides{FreeSeconds: new(100)}, 90 * time.Second, 0, 0},
		{"a minimum of 10 minutes", 1, &db.BillingRuleOverrides{MinimumMinutes: new(10)}, 3 * time.Minute, 1, 9},
		{"half minutes on both sides", 1, nil, 61 * time.Second, 1, 1},
	} {
		for _, tick := range []bool{false, true} {
			eachDatabase(t, func(t *testing.T, database db.Database) {
				svc, a := startAmountSession(t, database, "EUR", 0, 0, 6000, started, started.Add(c.length))
				a.MonthStartedAt = started
				if err := database.UpdateBillingPackage(&db.BillingPackage{ID: "pkg", Name: "Support", RoundingMinutes: c.round, OverageRateMinor: 6000,
					Currency: "EUR", Rules: c.rules}); err != nil {
					t.Fatal(err)
				}
				if tick {
					svc.active[a.RelayUUID] = a
					svc.tickActive()
				}
				svc.finalizeSession(a)
				if sess := finished(t, database); sess.BilledMinutes != c.march+c.april || sess.OverageMinutes != c.march+c.april {
					t.Errorf("%s, tick %v: %d minutes, want %d", c.name, tick, sess.BilledMinutes, c.march+c.april)
				}
				_, march := monthOf(t, database, "2026-03")
				_, april := monthOf(t, database, "2026-04")
				if march != c.march || april != c.april {
					t.Errorf("%s, tick %v: March %d and April %d, want %d and %d", c.name, tick, march, april, c.march, c.april)
				}
			})
		}
	}
}

// TestAPoolChangedByHandCountsInItsMonth: a session over the end of a month
// uses what the contract had left in the first month, also when that was
// set by hand and the contract is in the new month already.
func TestAPoolChangedByHandCountsInItsMonth(t *testing.T) {
	started := time.Date(2026, 3, 31, 22, 20, 0, 0, time.UTC)
	for _, c := range []struct {
		name              string
		used, pool        int
		included, overage int
	}{
		{"set to 150, nothing used", 0, 150, 100, 0},
		{"set to 150 after 10 used", 10, 150, 100, 0},
		{"set to 0 after 10 used", 10, 0, 0, 100},
		{"set to 0, nothing used", 0, 0, 0, 100},
	} {
		eachDatabase(t, func(t *testing.T, database db.Database) {
			svc, a := startAmountSession(t, database, "CHF", 60, 0, 6000, started, started.Add(105*time.Minute))
			a.MonthStartedAt = started
			svc.active[a.RelayUUID] = a
			use := db.BillingIncludedUse{ContractID: "c1", PackageID: "pkg", PeriodYM: "2026-03", Timezone: "UTC", Currency: "CHF", Minutes: c.used, Limit: 60}
			if got, err := database.TakeBillingIncluded(use); err != nil || got != c.used {
				t.Fatal(got, err)
			}
			contract := mustContract(t, database)
			contract.RemainingMinutes = c.pool
			if err := database.UpdateBillingContract(contract, true); err != nil {
				t.Fatal(err)
			}
			svc.tickActive()
			if c := mustContract(t, database); c.CurrentPeriodYM != "2026-04" || c.RemainingMinutes != 60 {
				t.Fatalf("after the tick: %s with %d minutes left, want 2026-04 with 60", c.CurrentPeriodYM, c.RemainingMinutes)
			}
			b := anotherSession(t, database, a, "s2", started.Add(99*time.Minute))
			svc.now = func() time.Time { return started.Add(130 * time.Minute) }
			svc.finalizeSession(a)
			if included, overage := used(t, database, "s1"); included != c.included+30 || overage != c.overage {
				t.Errorf("%s: %d included and %d over, want %d and %d", c.name, included, overage, c.included+30, c.overage)
			}
			// What is left of March for the minute of another session
			left := min(max(c.pool-c.included, 0), 1)
			svc.finalizeSession(b)
			if included, overage := monthOf(t, database, "2026-03"); included != c.used+c.included+left || overage != c.overage+1-left {
				t.Errorf("%s: March has %d included and %d over, want %d and %d", c.name, included, overage, c.used+c.included+left, c.overage+1-left)
			}
			if total, err := database.GetBillingPeriodTotal("c1", "2026-03"); err != nil || total.Currency != "CHF" {
				t.Errorf("%s: March's total %+v %v, want it in CHF", c.name, total, err)
			}
		})
	}
}

// TestSessionsOfAStoppedServer: a session whose server stopped is billed
// once, up to the last tick that kept it, by whichever server finds it. One
// a server keeps goes on, and one without a tick is closed without minutes.
func TestSessionsOfAStoppedServer(t *testing.T) {
	eachDatabase(t, func(t *testing.T, database db.Database) {
		started := time.Date(2036, 3, 10, 9, 0, 0, 0, time.UTC)
		stopped, a := startAmountSession(t, database, "EUR", 30, 1200, 6000, started, started.Add(50*time.Minute))
		stopped.active[a.RelayUUID] = a
		stopped.tickActive()

		other, next := NewService(database, nil, 1, false), NewService(database, nil, 1, false)
		now := started.Add(54 * time.Minute)
		other.now, next.now = func() time.Time { return now }, func() time.Time { return now }
		kept := anotherSession(t, database, a, "kept", started)
		other.active[kept.RelayUUID] = kept
		anotherSession(t, database, a, "unseen", time.Now().UTC().Add(-time.Hour))

		other.tickActive()
		next.closeLostSessions()
		if sess, err := database.GetBillingSession("s1"); err != nil || sess.Status != StatusActive || sess.EndedAt != nil {
			t.Fatalf("four minutes after its last tick: %+v %v", sess, err)
		}
		now = now.Add(3 * time.Minute)
		other.tickActive()
		var wg sync.WaitGroup
		for _, svc := range []*Service{other, next, other, next} {
			wg.Add(1)
			go func() { defer wg.Done(); svc.closeLostSessions() }()
		}
		wg.Wait()
		sess, err := database.GetBillingSession("s1")
		if err != nil || sess.EndedAt == nil || !sess.EndedAt.Equal(started.Add(50*time.Minute)) || sess.RawSeconds != 3000 {
			t.Fatalf("the session of the stopped server: %+v %v", sess, err)
		}
		if sess.IncludedMinutesUsed != 30 || sess.OverageMinutes != 20 || sess.AmountIncludedMinor != 600 || sess.AmountOverageMinor != 2000 || sess.Status == StatusActive {
			t.Errorf("the session of the stopped server: %+v", sess)
		}
		if included, overage := monthOf(t, database, "2036-03"); included != 30 || overage != 20 {
			t.Errorf("March: %d included and %d over, want 30 and 20", included, overage)
		}
		if sess, err := database.GetBillingSession("kept"); err != nil || sess.Status != StatusActive || sess.EndedAt != nil {
			t.Errorf("the session a server keeps: %+v %v", sess, err)
		}
		if sess, err := database.GetBillingSession("unseen"); err != nil || sess.Status != StatusClosed || sess.BilledMinutes != 0 {
			t.Errorf("the session without a tick: %+v %v", sess, err)
		}

		// The first server is back and hears of the end
		stopped.EndRelay(a.RelayUUID)
		if included, overage := monthOf(t, database, "2036-03"); included != 30 || overage != 20 {
			t.Errorf("after a second end March has %d included and %d over, want 30 and 20", included, overage)
		}
	})
}

// TestASessionChargesItsContractOnce: a session whose server stopped after
// it took its minutes from the contract, but before it closed the session,
// is closed by the next one without taking them again.
func TestASessionChargesItsContractOnce(t *testing.T) {
	eachDatabase(t, func(t *testing.T, database db.Database) {
		started := time.Date(2036, 3, 10, 9, 0, 0, 0, time.UTC)
		svc, a := startAmountSession(t, database, "EUR", 60, 0, 6000, started, started.Add(40*time.Minute))
		svc.active[a.RelayUUID] = a
		svc.tickActive()
		if err := database.InsertBillingLedgerEntry(&db.BillingSessionLedger{SessionID: "s1", EventType: LedgerCharge}); err != nil {
			t.Fatal(err)
		}
		if _, err := database.TakeBillingIncluded(db.BillingIncludedUse{ContractID: "c1", PackageID: "pkg", PeriodYM: "2036-03",
			Timezone: "UTC", Currency: "EUR", Minutes: 40, Limit: 60}); err != nil {
			t.Fatal(err)
		}
		next := NewService(database, nil, 1, false)
		next.now = func() time.Time { return started.Add(time.Hour) }
		next.closeLostSessions()
		if sess, err := database.GetBillingSession("s1"); err != nil || sess.EndedAt == nil || sess.BilledMinutes != 40 || sess.AmountOverageMinor != 0 || sess.Status == StatusActive {
			t.Errorf("the session: %+v %v", sess, err)
		}
		if c := mustContract(t, database); c.RemainingMinutes != 20 {
			t.Errorf("%d minutes left, want 20", c.RemainingMinutes)
		}
		if included, overage := monthOf(t, database, "2036-03"); included != 40 || overage != 0 {
			t.Errorf("March: %d included and %d over, want 40 and 0", included, overage)
		}
	})
}

// TestAnEditKeepsTheMinutesASessionTook: an administrator saves a contract's
// rate while a session ends. The minutes the session took stay taken, and the
// month it began stays; minutes the administrator sets count.
func TestAnEditKeepsTheMinutesASessionTook(t *testing.T) {
	started := time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)
	eachDatabase(t, func(t *testing.T, database db.Database) {
		svc, a := startAmountSession(t, database, "EUR", 60, 0, 6000, started, started.Add(40*time.Minute))
		edited := mustContract(t, database)
		svc.finalizeSession(a)
		edited.HourlyRateMinor, edited.CurrentPeriodYM = 999, "2026-02"
		for _, want := range []struct {
			pool bool
			left int
		}{{false, 20}, {true, 60}} {
			if err := database.UpdateBillingContract(edited, want.pool); err != nil {
				t.Fatal(err)
			}
			if c := mustContract(t, database); c.RemainingMinutes != want.left || c.HourlyRateMinor != 999 || c.CurrentPeriodYM != "2026-03" {
				t.Errorf("minutes set %v: %+v, want %d left in 2026-03 and the new rate", want.pool, c, want.left)
			}
		}
	})
}
