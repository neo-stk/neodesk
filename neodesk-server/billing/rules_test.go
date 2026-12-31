package billing

import (
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

var t0 = time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)

func at(min int) time.Time { return t0.Add(time.Duration(min) * time.Minute) }

func pause(from, to int) Pause {
	end := at(to)
	return Pause{From: httpx.TimeOf(at(from)), To: httpx.TimePtr(&end)}
}

// TestUnbilledSeconds: a stretch shorter than the threshold is billed,
// a longer one is left out whole, or past the threshold only with
// IdleBillThreshold; a running pause counts until asOf; nothing is left
// out with idle exclusion off.
func TestUnbilledSeconds(t *testing.T) {
	on := Rules{IdleExclude: true, IdleThresholdMinutes: 2}
	past := on
	past.IdleBillThreshold = true
	pauses := []Pause{pause(10, 25), pause(40, 41)}
	cases := []struct {
		name   string
		pauses []Pause
		from   time.Time
		to     time.Time
		asOf   time.Time
		r      Rules
		want   int
	}{
		{"whole stretch", pauses, at(0), at(120), at(120), on, 15 * 60},
		{"past the threshold", pauses, at(0), at(120), at(120), past, 13 * 60},
		{"off", pauses, at(0), at(120), at(120), Rules{IdleThresholdMinutes: 2}, 0},
		{"clipped to the stretch", pauses, at(20), at(120), at(120), on, 5 * 60},
		{"running pause", []Pause{{From: httpx.TimeOf(at(100))}}, at(0), at(120), at(120), on, 20 * 60},
		{"running pause under threshold", []Pause{{From: httpx.TimeOf(at(119))}}, at(0), at(120), at(120), on, 0},
	}
	for _, c := range cases {
		if got := unbilledSeconds(c.pauses, c.from, c.to, c.asOf, c.r); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}

// TestBilledMinutesRules: free short sessions, the minimum charge and
// the cap, and that free and minimum wait for the end of the session.
func TestBilledMinutesRules(t *testing.T) {
	cases := []struct {
		name                         string
		secs, round, prior, sessSecs int
		final                        bool
		r                            Rules
		want                         int
		rule                         string
	}{
		{"plain", 125, 1, 0, 125, true, Rules{}, 3, ""},
		{"free", 45, 1, 0, 45, true, Rules{FreeSeconds: 60}, 0, RuleFree},
		{"not free", 61, 1, 0, 61, true, Rules{FreeSeconds: 60}, 2, ""},
		{"free waits for the end", 45, 1, 0, 45, false, Rules{FreeSeconds: 60}, 1, ""},
		{"minimum", 125, 1, 0, 125, true, Rules{MinimumMinutes: 15}, 15, RuleMinimum},
		{"minimum after a month split", 125, 1, 10, 725, true, Rules{MinimumMinutes: 15}, 5, RuleMinimum},
		{"minimum skips an idle session", 0, 1, 0, 0, true, Rules{MinimumMinutes: 15}, 0, ""},
		{"cap", 5 * 3600, 15, 0, 5 * 3600, true, Rules{CapMinutes: 240}, 240, RuleCap},
		{"cap counts earlier stretches", 3600, 1, 200, 0, false, Rules{CapMinutes: 240}, 40, RuleCap},
		{"cap reached", 3600, 1, 240, 0, false, Rules{CapMinutes: 240}, 0, RuleCap},
	}
	for _, c := range cases {
		got, rule := billedMinutes(c.secs, c.round, c.prior, c.sessSecs, c.final, c.r)
		if got != c.want || rule != c.rule {
			t.Errorf("%s: %d %q, want %d %q", c.name, got, rule, c.want, c.rule)
		}
	}
}

// TestRulesValidate refuses rules out of bounds and a minimum above the cap.
func TestRulesValidate(t *testing.T) {
	ok := DefaultRules(10, false)
	if err := ok.Validate(); err != nil {
		t.Fatalf("defaults: %v", err)
	}
	bad := []func(r *Rules){
		func(r *Rules) { r.DefaultRoundingMinutes = 0 },
		func(r *Rules) { r.FreeSeconds = -1 },
		func(r *Rules) { r.MinimumMinutes = 30; r.CapMinutes = 20 },
		func(r *Rules) { r.IdleThresholdMinutes = 0 },
		func(r *Rules) { r.CapMinutes = maxCap + 1 },
		func(r *Rules) { r.DefaultCurrency = "" },
		func(r *Rules) { r.DefaultCurrency = "eur" },
		func(r *Rules) { r.DefaultCurrency = "XAU" },
	}
	for i, f := range bad {
		r := ok
		f(&r)
		if r.Validate() == nil {
			t.Errorf("case %d: %+v passed", i, r)
		}
	}
	if ValidateOverrides(ok, &db.BillingRuleOverrides{MinimumMinutes: new(30), CapMinutes: new(20)}) == nil {
		t.Error("a package minimum above its cap passed")
	}
}

// newRulesService is a billing service on a new database with a package,
// a contract for device DEV1 and a running session of 2 hours from
// operator OP1, as the relay leaves it.
func newRulesService(t *testing.T, database db.Database, pkgRules *db.BillingRuleOverrides) (*Service, *activeSession) {
	t.Helper()
	if err := database.CreateBillingPackage(&db.BillingPackage{ID: "pkg", Name: "Support", IncludedMinutes: 600, RoundingMinutes: 1, Currency: "EUR", Rules: pkgRules}); err != nil {
		t.Fatal(err)
	}
	if err := database.CreateBillingContract(&db.BillingContract{ID: "c1", TargetType: db.BillingTargetDevice, TargetKey: "DEV1",
		PackageID: "pkg", Status: ContractActive, RemainingMinutes: 600, HourlyRateMinor: 6000}); err != nil {
		t.Fatal(err)
	}
	svc := NewService(database, nil, 1, true)
	svc.now = clearOfMonthStart(time.Now())
	_ = svc.EnsureContractPeriod(mustContract(t, database))
	started := svc.nowUTC().Add(-2 * time.Hour)
	if err := database.CreateBillingSession(&db.BillingSession{ID: "s1", ContractID: "c1", DeviceID: "DEV1", OperatorID: "OP1", RelayUUID: "r1",
		Transport: "rustdesk", Status: StatusActive, BillingPhase: PhaseIncluded, StartedAt: httpx.TimeOf(started), Currency: "EUR"}); err != nil {
		t.Fatal(err)
	}
	c := mustContract(t, database)
	return svc, &activeSession{ID: "s1", ContractID: "c1", RelayUUID: "r1", StartedAt: started,
		RemainingAtStart: c.RemainingMinutes, HourlyRate: 6000, OverageRate: 9000, Currency: "EUR", Phase: PhaseIncluded}
}

// clearOfMonthStart is a clock for sessions that started two hours ago:
// the system's time, moved past the first two hours of the month when it
// is in them, so the session doesn't cross the month boundary (where the
// billing splits it into two rounded stretches).
func clearOfMonthStart(now time.Time) func() time.Time {
	now = now.UTC()
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	offset := time.Duration(0)
	if clear := monthStart.Add(2*time.Hour + 5*time.Minute); now.Before(clear) {
		offset = clear.Sub(now)
	}
	return func() time.Time { return time.Now().UTC().Add(offset) }
}

func mustContract(t *testing.T, database db.Database) *db.BillingContract {
	t.Helper()
	c, err := database.GetBillingContract("c1")
	if err != nil || c == nil {
		t.Fatal(err)
	}
	return c
}

func addPause(t *testing.T, database db.Database, from, to time.Time) {
	t.Helper()
	if err := database.InsertBillingLedgerEntry(&db.BillingSessionLedger{SessionID: "s1", EventType: LedgerPause,
		Details: from.Format(time.RFC3339Nano) + "|" + to.Format(time.RFC3339Nano)}); err != nil {
		t.Fatal(err)
	}
}

func finished(t *testing.T, database db.Database) *db.BillingSession {
	t.Helper()
	sess, err := database.GetBillingSession("s1")
	if err != nil || sess == nil {
		t.Fatal(err)
	}
	return sess
}

// TestIdleTimeIsNotBilled is the case from the request: a session of 2
// hours with 15 minutes without input bills 105 minutes; a stretch of a
// minute stays billed; with idle exclusion off all 120 are billed.
func TestIdleTimeIsNotBilled(t *testing.T) {
	for _, tc := range []struct {
		name      string
		rules     Rules
		wantMin   int
		wantPause int
	}{
		{"whole stretch", Rules{DefaultRoundingMinutes: 1, DefaultCurrency: "EUR", IdleExclude: true, IdleThresholdMinutes: 2}, 105, 15 * 60},
		{"past the threshold", Rules{DefaultRoundingMinutes: 1, DefaultCurrency: "EUR", IdleExclude: true, IdleThresholdMinutes: 2, IdleBillThreshold: true}, 107, 13 * 60},
		{"off", Rules{DefaultRoundingMinutes: 1, DefaultCurrency: "EUR", IdleThresholdMinutes: 2}, 120, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachDatabase(t, func(t *testing.T, database db.Database) {
				svc, a := newRulesService(t, database, nil)
				if err := svc.SaveServerRules(tc.rules); err != nil {
					t.Fatal(err)
				}
				addPause(t, database, a.StartedAt.Add(30*time.Minute), a.StartedAt.Add(45*time.Minute))
				addPause(t, database, a.StartedAt.Add(60*time.Minute), a.StartedAt.Add(61*time.Minute))
				svc.finalizeSession(a)
				sess := finished(t, database)
				if sess.BilledMinutes != tc.wantMin {
					t.Errorf("billed %d minutes, want %d", sess.BilledMinutes, tc.wantMin)
				}
				if sess.Status != StatusClosed {
					t.Errorf("status %q, want closed (no report required in these rules)", sess.Status)
				}
				if c := mustContract(t, database); c.RemainingMinutes != 600-tc.wantMin {
					t.Errorf("contract has %d minutes left, want %d", c.RemainingMinutes, 600-tc.wantMin)
				}
				if b := svc.Breakdown(sess); b.UnbilledSeconds != tc.wantPause || len(b.Pauses) != 2 {
					t.Errorf("breakdown %+v, want %d unbilled seconds over 2 pauses", b, tc.wantPause)
				}
			})
		})
	}
}

// TestForgottenSessionStopsBilling: the device reports it has been idle
// for an hour and the session is closed later without input coming
// back; the hour is left out and the pause ends with the session.
func TestForgottenSessionStopsBilling(t *testing.T) {
	eachDatabase(t, func(t *testing.T, database db.Database) {
		svc, a := newRulesService(t, database, &db.BillingRuleOverrides{IdleExclude: new(true)})
		billed, err := svc.RecordActivity("DEV1", "OP1", "", "idle", 3600)
		if err != nil || !billed {
			t.Fatalf("RecordActivity: %v %v", billed, err)
		}
		// A second report of the same stretch keeps one pause
		if _, err := svc.RecordActivity("DEV1", "OP1", "", "idle", 3660); err != nil {
			t.Fatal(err)
		}
		svc.finalizeSession(a)
		sess := finished(t, database)
		if sess.BilledMinutes != 60 {
			t.Errorf("billed %d minutes, want 60 (the package turns idle exclusion on)", sess.BilledMinutes)
		}
		if sess.Status != StatusPendingReport {
			t.Errorf("status %q, want pending_report (the server requires reports)", sess.Status)
		}
		b := svc.Breakdown(sess)
		if len(b.Pauses) != 1 || b.Pauses[0].To == nil {
			t.Errorf("pauses %+v, want one, closed at the end of the session", b.Pauses)
		}
	})
}

// TestActivityEndsPause: "active" after "idle" closes the pause; a
// report for another device or a stretch under a minute is not taken.
func TestActivityEndsPause(t *testing.T) {
	eachDatabase(t, func(t *testing.T, database db.Database) {
		svc, _ := newRulesService(t, database, nil)
		if billed, _ := svc.RecordActivity("OTHER", "OP1", "", "idle", 600); billed {
			t.Error("a report from a device without a session was taken")
		}
		if billed, _ := svc.RecordActivity("DEV1", "OP1", "", "idle", 30); billed {
			t.Error("a stretch of 30 seconds was taken")
		}
		if _, err := svc.RecordActivity("DEV1", "OP1", "", "idle", 300); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.RecordActivity("DEV1", "OP1", "", "active", 400); err != nil {
			t.Fatal(err)
		}
		pauses := svc.sessionPauses("s1")
		if len(pauses) != 1 || pauses[0].To == nil {
			t.Fatalf("pauses %+v, want one closed", pauses)
		}
		if d := pauses[0].To.Sub(pauses[0].From.Time); d < 299*time.Second || d > 310*time.Second {
			t.Errorf("pause of %v, want it to start at the idle report (300 s ago)", d)
		}
	})
}

// TestMinimumAndCapOnFinish: the minimum charge and the cap apply to a
// finished session and are noted in its ledger.
func TestMinimumAndCapOnFinish(t *testing.T) {
	eachDatabase(t, func(t *testing.T, database db.Database) {
		svc, a := newRulesService(t, database, &db.BillingRuleOverrides{CapMinutes: new(90)})
		svc.finalizeSession(a)
		sess := finished(t, database)
		if sess.BilledMinutes != 90 {
			t.Errorf("billed %d minutes, want the cap of 90", sess.BilledMinutes)
		}
		if b := svc.Breakdown(sess); len(b.Rules) != 1 || b.Rules[0] != RuleCap {
			t.Errorf("rules %v, want [cap]", b.Rules)
		}
	})
}

// TestActivityKeepsToItsConnection: a controller with a desktop and a
// file transfer open has two billable sessions; an idle report names its
// relay and pauses that session alone, and a report without a relay is
// not taken while the two cannot be told apart.
func TestActivityKeepsToItsConnection(t *testing.T) {
	eachDatabase(t, func(t *testing.T, database db.Database) {
		svc, _ := newRulesService(t, database, nil)
		if err := database.CreateBillingSession(&db.BillingSession{ID: "s2", ContractID: "c1", DeviceID: "DEV1", OperatorID: "OP1", RelayUUID: "r2",
			Transport: "rustdesk", Status: StatusActive, BillingPhase: PhaseIncluded, StartedAt: httpx.TimeOf(time.Now().Add(-time.Hour)), Currency: "EUR"}); err != nil {
			t.Fatal(err)
		}
		if billed, _ := svc.RecordActivity("DEV1", "OP1", "", "idle", 300); billed {
			t.Error("a report without a relay was taken with two sessions from OP1")
		}
		if billed, err := svc.RecordActivity("DEV1", "OP1", "r2", "idle", 300); err != nil || !billed {
			t.Fatalf("report for r2: %v %v", billed, err)
		}
		if p := svc.sessionPauses("s1"); len(p) != 0 {
			t.Errorf("the desktop session s1 got pauses %+v from the file transfer's report", p)
		}
		if p := svc.sessionPauses("s2"); len(p) != 1 {
			t.Errorf("s2 pauses %+v, want one", p)
		}
		if billed, _ := svc.RecordActivity("OTHER", "OP1", "r1", "idle", 300); billed {
			t.Error("a report from another device naming r1 was taken")
		}
	})
}
