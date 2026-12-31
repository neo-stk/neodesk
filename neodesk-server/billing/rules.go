package billing

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/money"
)

// RulesConfigKey is the server_config row of the server-wide billing rules.
const RulesConfigKey = "billing_rules"

// The ledger events of pauses and rules. A pause_open entry holds the
// start of a pause still running, a pause entry a finished one
// ("from|to", RFC 3339), unbilled_idle the seconds a stretch of the
// session left out for idle time and rule the rule that changed the
// billed minutes ("free", "minimum" or "cap").
const (
	LedgerPauseOpen    = "pause_open"
	LedgerPause        = "pause"
	LedgerUnbilledIdle = "unbilled_idle"
	LedgerRule         = "rule"

	RuleFree    = "free"
	RuleMinimum = "minimum"
	RuleCap     = "cap"
)

// The bounds of the rules.
const (
	maxFreeSeconds   = 3600
	maxMinimum       = 24 * 60
	maxCap           = 7 * 24 * 60
	maxIdleThreshold = 120
	maxRounding      = 240
	// minPauseSeconds is the shortest stretch a device may report.
	minPauseSeconds = 60
)

// Rules are the billing rules of the server. A package can set its own
// for all but DefaultRoundingMinutes and DefaultCurrency
// (db.BillingRuleOverrides).
type Rules struct {
	// DefaultRoundingMinutes is the rounding new packages start with.
	DefaultRoundingMinutes int `json:"default_rounding_minutes"`
	// DefaultCurrency is the ISO 4217 code of a package that names none.
	DefaultCurrency string `json:"default_currency"`
	// RequireWorkReport leaves a finished session waiting for a report.
	RequireWorkReport bool `json:"require_work_report"`
	// FreeSeconds: a session with less billable time is not billed (0: off).
	FreeSeconds int `json:"free_seconds"`
	// MinimumMinutes: a billed session counts at least this long (0: off).
	MinimumMinutes int `json:"minimum_minutes"`
	// CapMinutes: a session never bills more (0: off).
	CapMinutes int `json:"cap_minutes"`
	// IdleExclude leaves stretches without input out of the billed time.
	IdleExclude bool `json:"idle_exclude"`
	// IdleThresholdMinutes is how long a stretch has to be to count.
	IdleThresholdMinutes int `json:"idle_threshold_minutes"`
	// IdleBillThreshold still bills the first IdleThresholdMinutes of a
	// stretch; off, the whole stretch is left out.
	IdleBillThreshold bool `json:"idle_bill_threshold"`
}

// DefaultRules are the rules before any save: rounding and the work
// report from the server's environment, everything else off.
func DefaultRules(roundingMinutes int, requireReport bool) Rules {
	if roundingMinutes <= 0 {
		roundingMinutes = money.DefaultRoundingMinutes
	}
	return Rules{
		DefaultRoundingMinutes: roundingMinutes,
		DefaultCurrency:        money.DefaultCurrency,
		RequireWorkReport:      requireReport,
		IdleThresholdMinutes:   2,
	}
}

// ErrInvalidRules is the refusal of a save; the message names the rule.
var ErrInvalidRules = errors.New("invalid billing rules")

func invalid(rule string) error { return fmt.Errorf("%w: %s", ErrInvalidRules, rule) }

// Validate checks the bounds of each rule.
func (r Rules) Validate() error {
	if r.DefaultRoundingMinutes < 1 || r.DefaultRoundingMinutes > maxRounding {
		return invalid("default_rounding_minutes")
	}
	if !money.Valid(r.DefaultCurrency) {
		return invalid("default_currency")
	}
	return validateCommon(r.FreeSeconds, r.MinimumMinutes, r.CapMinutes, r.IdleThresholdMinutes)
}

func validateCommon(free, minimum, cap, threshold int) error {
	switch {
	case free < 0 || free > maxFreeSeconds:
		return invalid("free_seconds")
	case minimum < 0 || minimum > maxMinimum:
		return invalid("minimum_minutes")
	case cap < 0 || cap > maxCap:
		return invalid("cap_minutes")
	case cap > 0 && minimum > cap:
		return invalid("cap_minutes")
	case threshold < 1 || threshold > maxIdleThreshold:
		return invalid("idle_threshold_minutes")
	}
	return nil
}

// ValidateOverrides checks the rules a package sets, together with the
// server-wide ones they combine with.
func ValidateOverrides(server Rules, o *db.BillingRuleOverrides) error {
	if o.Empty() {
		return nil
	}
	r := server.With(o)
	return validateCommon(r.FreeSeconds, r.MinimumMinutes, r.CapMinutes, r.IdleThresholdMinutes)
}

// With is r with the rules o sets.
func (r Rules) With(o *db.BillingRuleOverrides) Rules {
	if o == nil {
		return r
	}
	if o.RequireWorkReport != nil {
		r.RequireWorkReport = *o.RequireWorkReport
	}
	if o.FreeSeconds != nil {
		r.FreeSeconds = *o.FreeSeconds
	}
	if o.MinimumMinutes != nil {
		r.MinimumMinutes = *o.MinimumMinutes
	}
	if o.CapMinutes != nil {
		r.CapMinutes = *o.CapMinutes
	}
	if o.IdleExclude != nil {
		r.IdleExclude = *o.IdleExclude
	}
	if o.IdleThresholdMinutes != nil {
		r.IdleThresholdMinutes = *o.IdleThresholdMinutes
	}
	if o.IdleBillThreshold != nil {
		r.IdleBillThreshold = *o.IdleBillThreshold
	}
	return r
}

// ServerRules are the stored server-wide rules, or the defaults.
func (s *Service) ServerRules() Rules {
	def := DefaultRules(s.roundMin, s.requireReport)
	raw, err := s.db.GetConfig(RulesConfigKey)
	if err != nil || strings.TrimSpace(raw) == "" {
		return def
	}
	out := def
	if json.Unmarshal([]byte(raw), &out) != nil || out.Validate() != nil {
		return def
	}
	return out
}

// SaveServerRules validates and stores the server-wide rules.
func (s *Service) SaveServerRules(r Rules) error {
	if err := r.Validate(); err != nil {
		return err
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return s.db.SetConfig(RulesConfigKey, string(raw))
}

// rulesForContract are the rules a session of the contract is billed by.
func (s *Service) rulesForContract(contractID string) Rules {
	r := s.ServerRules()
	if contract, err := s.db.GetBillingContract(contractID); err == nil && contract != nil {
		if pkg, err := s.db.GetBillingPackage(contract.PackageID); err == nil && pkg != nil {
			r = r.With(pkg.Rules)
		}
	}
	return r
}

// Pause is a stretch of a session without input. To is nil while it runs.
type Pause struct {
	From httpx.Time  `json:"from"`
	To   *httpx.Time `json:"to,omitempty"`
}

// pausesFromLedger reads the pauses of a session out of its ledger.
func pausesFromLedger(entries []*db.BillingSessionLedger) []Pause {
	var out []Pause
	var open *time.Time
	for _, e := range entries {
		switch e.EventType {
		case LedgerPauseOpen:
			if t, err := time.Parse(time.RFC3339Nano, e.Details); err == nil {
				open = &t
			}
		case LedgerPause:
			from, to, ok := strings.Cut(e.Details, "|")
			if !ok {
				continue
			}
			f, err1 := time.Parse(time.RFC3339Nano, from)
			t, err2 := time.Parse(time.RFC3339Nano, to)
			if err1 != nil || err2 != nil || !t.After(f) {
				continue
			}
			out = append(out, Pause{From: httpx.TimeOf(f), To: httpx.TimePtr(&t)})
			open = nil
		}
	}
	if open != nil {
		out = append(out, Pause{From: httpx.TimeOf(*open)})
	}
	return out
}

// unbilledSeconds is how much of [from, to) the pauses leave out under r.
// A pause still running counts as running until asOf.
func unbilledSeconds(pauses []Pause, from, to, asOf time.Time, r Rules) int {
	if !r.IdleExclude || !to.After(from) {
		return 0
	}
	threshold := time.Duration(r.IdleThresholdMinutes) * time.Minute
	var total time.Duration
	for _, p := range pauses {
		end := asOf
		if p.To != nil {
			end = p.To.Time
		}
		if end.Sub(p.From.Time) < threshold {
			continue
		}
		start := p.From
		if r.IdleBillThreshold {
			start = httpx.TimeOf(start.Add(threshold))
		}
		lo, hi := maxTime(start.Time, from), minTime(end, to)
		if hi.After(lo) {
			total += hi.Sub(lo)
		}
	}
	return int(total.Seconds())
}

// billableSeconds is how long [from, to) is without the idle time the
// pauses leave out under r.
func billableSeconds(pauses []Pause, from, to, asOf time.Time, r Rules) int {
	return max(int(to.Sub(from).Seconds())-unbilledSeconds(pauses, from, to, asOf, r), 0)
}

// billedMinutes applies the rules to one stretch of a session.
// billableSecs is the stretch's time less idle time; priorBilled the
// minutes earlier stretches of the session billed (a session split at a
// month boundary); sessionBillable the billable seconds of the whole
// session so far; final whether the stretch ends the session (the free
// and minimum rules wait for the end). It returns the minutes and the
// rule that changed them ("" for none).
func billedMinutes(billableSecs, roundMin, priorBilled, sessionBillable int, final bool, r Rules) (int, string) {
	if billableSecs < 0 {
		billableSecs = 0
	}
	billed := roundUpMinutes(billableSecs, roundMin)
	rule := ""
	if final && r.FreeSeconds > 0 && priorBilled == 0 && sessionBillable < r.FreeSeconds {
		return 0, RuleFree
	}
	if final && r.MinimumMinutes > 0 && sessionBillable > 0 && priorBilled+billed < r.MinimumMinutes {
		billed = r.MinimumMinutes - priorBilled
		rule = RuleMinimum
	}
	if r.CapMinutes > 0 && priorBilled+billed > r.CapMinutes {
		billed = r.CapMinutes - priorBilled
		if billed < 0 {
			billed = 0
		}
		rule = RuleCap
	}
	return billed, rule
}

// RecordActivity takes what the client on a controlled device reports
// for one of its connections: idle when it has had idleSeconds without
// remote input, active when input came back after a stretch of
// idleSeconds. relayUUID names the connection's relay, which is the
// billable session; without it the report counts only when the device
// has exactly one running session from peerID, since a controller with a
// desktop and a file transfer open has two connections that go idle
// apart. It returns whether a running billable session took it.
func (s *Service) RecordActivity(deviceID, peerID, relayUUID, state string, idleSeconds int) (bool, error) {
	if idleSeconds < minPauseSeconds {
		return false, nil
	}
	sess, err := s.activeSessionFor(deviceID, peerID, relayUUID)
	if err != nil || sess == nil {
		return false, err
	}
	now := s.nowUTC()
	from := now.Add(-time.Duration(idleSeconds) * time.Second)
	if from.Before(sess.StartedAt.Time) {
		from = sess.StartedAt.Time
	}
	entries, err := s.db.ListBillingLedger(sess.ID)
	if err != nil {
		return false, err
	}
	pauses := pausesFromLedger(entries)
	var open *Pause
	if n := len(pauses); n > 0 && pauses[n-1].To == nil {
		open = &pauses[n-1]
	}
	switch state {
	case "idle":
		if open != nil {
			return true, nil
		}
		return true, s.db.InsertBillingLedgerEntry(&db.BillingSessionLedger{
			SessionID: sess.ID, EventType: LedgerPauseOpen, Details: from.Format(time.RFC3339Nano),
		})
	case "active":
		if open != nil {
			from = open.From.Time
		}
		if !now.After(from) {
			return true, nil
		}
		return true, s.db.InsertBillingLedgerEntry(&db.BillingSessionLedger{
			SessionID: sess.ID, EventType: LedgerPause, Details: from.Format(time.RFC3339Nano) + "|" + now.Format(time.RFC3339Nano),
		})
	}
	return false, fmt.Errorf("unknown state %q", state)
}

// activeSessionFor is the running billable session of the device on
// relayUUID, or without one the device's only running session from
// peerID; nil when there is none or more than one.
func (s *Service) activeSessionFor(deviceID, peerID, relayUUID string) (*db.BillingSession, error) {
	if deviceID == "" {
		return nil, nil
	}
	if relayUUID != "" {
		sess, err := s.db.GetBillingSessionByRelayUUID(relayUUID)
		if err != nil || sess == nil || sess.DeviceID != deviceID || sess.Status != StatusActive || sess.EndedAt != nil {
			return nil, nil
		}
		return sess, nil
	}
	list, err := s.db.ListBillingSessions(db.BillingSessionFilter{DeviceID: deviceID, Status: StatusActive, Limit: 50})
	if err != nil {
		return nil, err
	}
	var found *db.BillingSession
	for _, sess := range list {
		if sess.EndedAt != nil || sess.Status != StatusActive || sess.OperatorID != peerID {
			continue
		}
		if found != nil {
			return nil, nil
		}
		found = sess
	}
	return found, nil
}

// closeOpenPause ends a pause still running when the session ends.
func (s *Service) closeOpenPause(sessionID string, pauses []Pause, end time.Time) []Pause {
	n := len(pauses)
	if n == 0 || pauses[n-1].To != nil {
		return pauses
	}
	if end.After(pauses[n-1].From.Time) {
		_ = s.db.InsertBillingLedgerEntry(&db.BillingSessionLedger{
			SessionID: sessionID, EventType: LedgerPause,
			Details: pauses[n-1].From.Format(time.RFC3339Nano) + "|" + end.Format(time.RFC3339Nano),
		})
		pauses[n-1].To = httpx.TimePtr(&end)
		return pauses
	}
	return pauses[:n-1]
}

// sessionPauses are the pauses of a session from its ledger.
func (s *Service) sessionPauses(sessionID string) []Pause {
	entries, err := s.db.ListBillingLedger(sessionID)
	if err != nil {
		return nil
	}
	return pausesFromLedger(entries)
}

// SessionPause is a pause as the session sheet shows it.
type SessionPause struct {
	From            httpx.Time  `json:"from"`
	To              *httpx.Time `json:"to,omitempty"`
	Seconds         int         `json:"seconds"`
	UnbilledSeconds int         `json:"unbilled_seconds"`
}

// SessionBreakdown is what a session's ledger says about its billing:
// its pauses, the idle seconds left out and the rules that changed the
// billed minutes.
type SessionBreakdown struct {
	Pauses          []SessionPause `json:"pauses"`
	UnbilledSeconds int            `json:"unbilled_seconds"`
	Rules           []string       `json:"rules"`
}

// Breakdown reads a session's pauses and rules from its ledger.
func (s *Service) Breakdown(sess *db.BillingSession) SessionBreakdown {
	out := SessionBreakdown{Pauses: []SessionPause{}, Rules: []string{}}
	if sess == nil {
		return out
	}
	entries, err := s.db.ListBillingLedger(sess.ID)
	if err != nil {
		return out
	}
	recorded := false
	for _, e := range entries {
		switch e.EventType {
		case LedgerUnbilledIdle:
			var n int
			if _, err := fmt.Sscan(e.Details, &n); err == nil {
				out.UnbilledSeconds += n
				recorded = true
			}
		case LedgerRule:
			out.Rules = append(out.Rules, e.Details)
		}
	}
	end := s.nowUTC()
	if sess.EndedAt != nil {
		end = sess.EndedAt.Time
	}
	r := s.rulesForContract(sess.ContractID)
	for _, p := range pausesFromLedger(entries) {
		pe := end
		if p.To != nil {
			pe = p.To.Time
		}
		sp := SessionPause{From: p.From, To: p.To, Seconds: int(pe.Sub(p.From.Time).Seconds())}
		sp.UnbilledSeconds = unbilledSeconds([]Pause{p}, sess.StartedAt.Time, end, end, r)
		out.Pauses = append(out.Pauses, sp)
	}
	if !recorded && sess.EndedAt == nil {
		for _, p := range out.Pauses {
			out.UnbilledSeconds += p.UnbilledSeconds
		}
	}
	return out
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
