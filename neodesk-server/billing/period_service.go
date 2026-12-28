package billing

import (
	"strconv"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
)

func (s *Service) nowUTC() time.Time {
	if s.now != nil {
		return s.now().UTC()
	}
	if s.clock != nil {
		return s.clock.NowUTC()
	}
	return time.Now().UTC()
}

// billingLocation is the zone billing months begin and end in: the
// server's time zone.
func (s *Service) billingLocation() *time.Location {
	return serverzone.Location()
}

func (s *Service) billingTimezoneName() string {
	return s.billingLocation().String()
}

// EnsureContractPeriod resets remaining_minutes at month start while keeping history
// in billing_period_totals. Limit edits only affect the current period pool,
// and a pool changed by hand counts in the month it was changed in.
func (s *Service) EnsureContractPeriod(contract *db.BillingContract) error {
	if contract == nil {
		return nil
	}
	loc := s.billingLocation()
	now := s.nowUTC()
	period := string(PeriodYMAt(now, loc))
	if contract.CurrentPeriodYM == period {
		return nil
	}

	pkg, _ := s.db.GetBillingPackage(contract.PackageID)
	included := contract.RemainingMinutes
	if pkg != nil {
		included = pkg.IncludedMinutes
	}
	rolled, err := s.db.RollBillingPeriod(contract.ID, contract.CurrentPeriodYM, period, s.billingTimezoneName(), included)
	if err != nil {
		return err
	}
	if !rolled {
		// Another session's end or connection started the month meanwhile
		now, err := s.db.GetBillingContract(contract.ID)
		if err != nil || now == nil {
			return err
		}
		period, included = now.CurrentPeriodYM, now.RemainingMinutes
	}
	contract.CurrentPeriodYM, contract.RemainingMinutes = period, included
	return nil
}

// applyUsageToPeriod adds a stretch of a session that began at from to the
// total of its billing month, in the session's currency.
func (s *Service) applyUsageToPeriod(contractID, packageID, currency string, from time.Time, includedUsed, overageMin int, amountOverageMinor int64, limitSnapshot int) {
	loc := s.billingLocation()
	period := string(PeriodYMAt(from, loc))
	_ = s.db.AddBillingPeriodUsage(contractID, packageID, period, s.billingTimezoneName(), currency, includedUsed, overageMin, amountOverageMinor, limitSnapshot)
}

// enterMonth starts a running session's part in a new billing month, for
// the phase it is shown in, and notes the boundary in its ledger. It rolls
// the contract into the month; the minutes are billed at the session's end.
func (s *Service) enterMonth(a *activeSession) {
	loc := s.billingLocation()
	for {
		boundary, ok := SplitAtMonthBoundary(a.MonthStartedAt, s.nowUTC(), loc)
		if !ok {
			return
		}
		_ = s.db.InsertBillingLedgerEntry(&db.BillingSessionLedger{
			SessionID: a.ID,
			EventType: "month_boundary",
			Details:   string(PeriodYMAt(a.MonthStartedAt, loc)) + "->" + string(PeriodYMAt(boundary, loc)),
		})
		a.MonthStartedAt, a.RemainingAtStart, a.LastBilledMin, a.Phase = boundary, 0, 0, PhaseIncluded
		if contract, err := s.db.GetBillingContract(a.ContractID); err == nil && contract != nil {
			_ = s.EnsureContractPeriod(contract)
			a.RemainingAtStart = contract.RemainingMinutes
		}
		s.mu.Lock()
		if cur, ok := s.active[a.RelayUUID]; ok {
			cur.MonthStartedAt, cur.RemainingAtStart, cur.LastBilledMin, cur.Phase = a.MonthStartedAt, a.RemainingAtStart, 0, PhaseIncluded
		}
		s.mu.Unlock()
	}
}

// recordRules notes in the ledger the idle seconds a stretch left out
// and the rule that changed its minutes.
func (s *Service) recordRules(sessionID string, unbilled int, rule string) {
	if unbilled > 0 {
		_ = s.db.InsertBillingLedgerEntry(&db.BillingSessionLedger{
			SessionID: sessionID, EventType: LedgerUnbilledIdle, Details: strconv.Itoa(unbilled),
		})
	}
	if rule != "" {
		_ = s.db.InsertBillingLedgerEntry(&db.BillingSessionLedger{SessionID: sessionID, EventType: LedgerRule, Details: rule})
	}
}

func (s *Service) roundMinForContract(contractID string) int {
	if contract, err := s.db.GetBillingContract(contractID); err == nil && contract != nil {
		if pkg, err := s.db.GetBillingPackage(contract.PackageID); err == nil && pkg != nil && pkg.RoundingMinutes > 0 {
			return pkg.RoundingMinutes
		}
	}
	return s.roundMin
}
