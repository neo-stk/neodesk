package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/neodeskapp/neodesk/neodesk-server/cluster"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/money"
	"github.com/neodeskapp/neodesk/neodesk-server/timesync"
)

const (
	PhaseIncluded = "included"
	PhaseOverage  = "overage"

	StatusActive        = "active"
	StatusPendingReport = "pending_report"
	StatusClosed        = "closed"

	ContractActive    = "active"
	ContractSuspended = "suspended"

	LedgerSessionStart = "session_start"
	LedgerPhaseChange  = "phase_change"
	LedgerSessionEnd   = "session_end"
	// LedgerCharge comes before the first minute a session takes from its
	// contract
	LedgerCharge = "charge"

	pendingRelayTTL = 10 * time.Minute

	// lostAfter is how long after the last tick that kept a running session
	// it counts as ended
	lostAfter = 5 * time.Minute
)

// ConnectionCheckResult is returned before allowing a remote session.
type ConnectionCheckResult struct {
	Allowed          bool   `json:"allowed"`
	Reason           string `json:"reason,omitempty"`
	OrgID            string `json:"org_id,omitempty"`
	HasBilling       bool   `json:"has_billing"`
	ContractID       string `json:"contract_id,omitempty"`
	PackageID        string `json:"package_id,omitempty"`
	PackageName      string `json:"package_name,omitempty"`
	RemainingMinutes *int   `json:"remaining_minutes,omitempty"`
	Currency         string `json:"currency,omitempty"`
}

// Service manages billable remote sessions.
type Service struct {
	db    db.Database
	panel PanelContext
	clock *timesync.Service
	// now replaces the clock in tests; nil uses clock, else the system's
	now           func() time.Time
	roundMin      int
	requireReport bool

	// shared holds the pending relays for the other instances (cluster
	// mode): signal prepares a relay on one pod, and the relay pairs it on
	// the pod where its legs meet. nil when the server runs alone.
	shared cluster.KV

	mu      sync.Mutex
	pending map[string]*pendingRelay // relayUUID -> meta
	active  map[string]*activeSession
}

type pendingRelay struct {
	OrgID        string
	DeviceID     string
	OperatorID   string
	OperatorName string
	ContractID   string
	Currency     string
	createdAt    time.Time
}

type activeSession struct {
	ID         string
	OrgID      string
	ContractID string
	RelayUUID  string
	StartedAt  time.Time
	// MonthStartedAt is when the session's part in the current billing month
	// began, RemainingAtStart the contract's included minutes then. They are
	// for the phase shown while it runs: what a session uses is worked out
	// at its end (billSession).
	MonthStartedAt   time.Time
	RemainingAtStart int
	// OverageRate and HourlyRate are per hour in minor units of Currency
	OverageRate   int64
	HourlyRate    int64
	Currency      string
	Phase         string
	LastBilledMin int
}

// NewService creates a billing service.
func NewService(database db.Database, clock *timesync.Service, roundingMinutes int, requireWorkReport bool) *Service {
	if roundingMinutes <= 0 {
		roundingMinutes = money.DefaultRoundingMinutes
	}
	return &Service{
		db:            database,
		clock:         clock,
		roundMin:      roundingMinutes,
		requireReport: requireWorkReport,
		pending:       make(map[string]*pendingRelay),
		active:        make(map[string]*activeSession),
	}
}

// SetPanelSyncStore supplies folder/group membership for contract resolution.
func (s *Service) SetPanelSyncStore(panel PanelContext) {
	s.panel = panel
}

// resolveContract is the contract a session on the device is billed to and
// the organization the session is recorded for: the contract's own, else
// the device's first.
func (s *Service) resolveContract(deviceID string) (*db.BillingContract, string, error) {
	contract, err := ResolveContractForDevice(s.db, s.panel, deviceID)
	if err != nil {
		return nil, "", err
	}
	if contract != nil && contract.TargetType == db.BillingTargetOrg {
		return contract, contract.TargetKey, nil
	}
	orgID, err := s.db.GetDeviceOrgID(deviceID)
	if err != nil {
		return nil, "", err
	}
	return contract, orgID, nil
}

// Start launches the session ticker.
func (s *Service) Start(ctx context.Context) {
	go s.ticker(ctx)
}

func (s *Service) ticker(ctx context.Context) {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	for n := 1; ; n++ {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			s.tickActive()
			s.sweepStalePending()
			if n%6 == 0 {
				s.closeLostSessions()
			}
		}
	}
}

func (s *Service) sweepStalePending() {
	cutoff := time.Now().Add(-pendingRelayTTL)
	s.mu.Lock()
	defer s.mu.Unlock()
	for uuid, meta := range s.pending {
		if meta.createdAt.Before(cutoff) {
			delete(s.pending, uuid)
		}
	}
}

// PendingRelayCount returns billing metadata waiting for relay pairing.
func (s *Service) PendingRelayCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.pending)
}

// ActiveSessionCount returns in-progress billable sessions.
func (s *Service) ActiveSessionCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.active)
}

// CheckConnection evaluates whether a connection to deviceID may proceed.
func (s *Service) CheckConnection(deviceID string) ConnectionCheckResult {
	contract, orgID, err := s.resolveContract(deviceID)
	if err != nil {
		log.Printf("[billing] CheckConnection resolve: %v", err)
		return ConnectionCheckResult{Allowed: true, OrgID: orgID}
	}
	if contract == nil {
		return ConnectionCheckResult{Allowed: true, OrgID: orgID}
	}

	_ = s.EnsureContractPeriod(contract)
	contract, _, _ = s.resolveContract(deviceID)
	if contract == nil {
		return ConnectionCheckResult{Allowed: true, OrgID: orgID}
	}

	pkgName := contract.PackageName
	if pkgName == "" {
		if pkg, _ := s.db.GetBillingPackage(contract.PackageID); pkg != nil {
			pkgName = pkg.Name
		}
	}
	rem := contract.RemainingMinutes
	base := ConnectionCheckResult{
		Allowed:          true,
		OrgID:            orgID,
		HasBilling:       true,
		ContractID:       contract.ID,
		PackageID:        contract.PackageID,
		PackageName:      pkgName,
		RemainingMinutes: &rem,
		Currency:         contract.Currency,
	}

	if s.clock != nil && !s.clock.AllowsBilling() {
		base.Allowed = false
		base.Reason = "clock_unsynced"
		return base
	}
	if contract.Status == ContractSuspended {
		base.Allowed = false
		base.Reason = "billing_suspended"
		return base
	}
	return base
}

// PrepareRelay registers billing metadata when signal assigns a relay UUID.
// operatorID is the client that opened the session, operatorName the
// console account behind it ("" for none); the session records both.
func (s *Service) PrepareRelay(relayUUID, deviceID, operatorID, operatorName string) error {
	if relayUUID == "" {
		return nil
	}
	check := s.CheckConnection(deviceID)
	if !check.Allowed {
		return fmt.Errorf("billing: %s", check.Reason)
	}
	if !check.HasBilling {
		return nil
	}
	contract, _, err := s.resolveContract(deviceID)
	if err != nil || contract == nil {
		return nil
	}
	s.mu.Lock()
	s.pending[relayUUID] = &pendingRelay{
		OrgID:        check.OrgID,
		DeviceID:     deviceID,
		OperatorID:   operatorID,
		OperatorName: operatorName,
		ContractID:   contract.ID,
		Currency:     contract.Currency,
		createdAt:    time.Now(),
	}
	meta := s.pending[relayUUID]
	s.mu.Unlock()
	s.sharePending(relayUUID, meta)
	return nil
}

// sharePending hands a pending relay to the other instances.
func (s *Service) sharePending(relayUUID string, meta *pendingRelay) {
	if s.shared == nil {
		return
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return
	}
	if err := s.shared.Set(context.Background(), "billing:pend:"+relayUUID, string(raw), pendingRelayTTL); err != nil {
		log.Printf("[billing] Could not share the pending relay %s: %v", relayUUID, err)
	}
}

// SetShared shares pending relays through kv (cluster mode).
func (s *Service) SetShared(kv cluster.KV) { s.shared = kv }

// takeShared takes a pending relay another instance prepared.
func (s *Service) takeShared(relayUUID string) (*pendingRelay, bool) {
	if s.shared == nil {
		return nil, false
	}
	ctx := context.Background()
	key := "billing:pend:" + relayUUID
	raw, ok, err := s.shared.Get(ctx, key)
	if err != nil || !ok {
		return nil, false
	}
	_ = s.shared.DelIf(ctx, key, raw)
	var meta pendingRelay
	if json.Unmarshal([]byte(raw), &meta) != nil {
		return nil, false
	}
	return &meta, true
}

// ActivateRelay starts the authoritative billing session when relay pairs.
func (s *Service) ActivateRelay(relayUUID string) {
	if relayUUID == "" {
		return
	}
	s.mu.Lock()
	meta, ok := s.pending[relayUUID]
	delete(s.pending, relayUUID)
	s.mu.Unlock()
	if ok && s.shared != nil {
		_ = s.shared.Del(context.Background(), "billing:pend:"+relayUUID)
	}
	if !ok {
		if meta, ok = s.takeShared(relayUUID); !ok {
			return
		}
	}

	contract, err := s.db.GetBillingContract(meta.ContractID)
	if err != nil || contract == nil {
		return
	}
	_ = s.EnsureContractPeriod(contract)
	contract, err = s.db.GetBillingContract(meta.ContractID)
	if err != nil || contract == nil {
		return
	}

	now := s.nowUTC()
	sessionID := uuid.New().String()
	synced := true
	var offset int64
	if s.clock != nil {
		st := s.clock.GetStatus()
		synced = st.Synced
		offset = st.OffsetMS
	}

	sess := &db.BillingSession{
		ID:                   sessionID,
		OrgID:                meta.OrgID,
		ContractID:           meta.ContractID,
		OperatorID:           meta.OperatorID,
		OperatorName:         meta.OperatorName,
		DeviceID:             meta.DeviceID,
		DeviceName:           s.deviceName(meta.DeviceID),
		RelayUUID:            relayUUID,
		Transport:            "rustdesk",
		Status:               StatusActive,
		BillingPhase:         PhaseIncluded,
		StartedAt:            httpx.TimeOf(now),
		Currency:             meta.Currency,
		ClockOffsetMSAtStart: offset,
		ClockSyncedAtStart:   synced,
	}
	if err := s.db.CreateBillingSession(sess); err != nil {
		log.Printf("[billing] CreateBillingSession: %v", err)
		return
	}
	_ = s.db.InsertBillingLedgerEntry(&db.BillingSessionLedger{
		SessionID: sessionID,
		EventType: LedgerSessionStart,
		Details:   relayUUID,
	})

	s.mu.Lock()
	s.active[relayUUID] = &activeSession{
		ID:               sessionID,
		OrgID:            meta.OrgID,
		ContractID:       meta.ContractID,
		RelayUUID:        relayUUID,
		StartedAt:        now,
		MonthStartedAt:   now,
		RemainingAtStart: contract.RemainingMinutes,
		OverageRate:      s.overageRate(contract),
		HourlyRate:       contract.HourlyRateMinor,
		Currency:         meta.Currency,
		Phase:            PhaseIncluded,
	}
	s.mu.Unlock()
}

// overageRate is what an hour over a contract's included minutes costs, in
// minor units: the contract's own rate, else its package's, else the
// contract's hourly rate.
func (s *Service) overageRate(contract *db.BillingContract) int64 {
	if contract.OverageRateMinor != nil {
		return *contract.OverageRateMinor
	}
	if pkg, err := s.db.GetBillingPackage(contract.PackageID); err == nil && pkg != nil {
		return pkg.OverageRateMinor
	}
	return contract.HourlyRateMinor
}

// EndRelay finalizes a billing session when relay ends.
func (s *Service) EndRelay(relayUUID string) {
	if relayUUID == "" {
		return
	}
	s.mu.Lock()
	active, ok := s.active[relayUUID]
	if !ok {
		s.mu.Unlock()
		return
	}
	delete(s.active, relayUUID)
	s.mu.Unlock()
	// Another server closed it while this one couldn't reach the database
	if sess, err := s.db.GetBillingSession(active.ID); err == nil && sess != nil && sess.EndedAt != nil {
		return
	}
	s.finalizeSession(active)
}

// closeLostSessions ends the sessions no server keeps any more, because
// theirs stopped while they ran. A session is billed up to its last tick.
// One without a tick, or with minutes from its earlier months already, is
// closed as it is.
func (s *Service) closeLostSessions() {
	now := s.nowUTC()
	for range 100 {
		sess, err := s.db.TakeLostBillingSession(now.Add(-lostAfter), now)
		if err != nil {
			log.Printf("[billing] Sessions without a server: %v", err)
			return
		}
		if sess == nil {
			return
		}
		end := sess.CreatedAt.Time
		if sess.EndedAt != nil {
			end = sess.EndedAt.Time
		}
		log.Printf("[billing] Session %s ended with its server at %s", sess.ID, end.Format(time.RFC3339))
		if sess.BilledMinutes > 0 || end.Equal(sess.CreatedAt.Time) {
			sess.RawSeconds = max(int(end.Sub(sess.StartedAt.Time).Seconds()), 0)
			sess.Status = StatusClosed
			_ = s.db.UpdateBillingSession(sess)
			_ = s.db.InsertBillingLedgerEntry(&db.BillingSessionLedger{SessionID: sess.ID, EventType: LedgerSessionEnd})
			continue
		}
		a := &activeSession{ID: sess.ID, OrgID: sess.OrgID, ContractID: sess.ContractID, RelayUUID: sess.RelayUUID,
			StartedAt: sess.StartedAt.Time, Currency: sess.Currency}
		if contract, err := s.db.GetBillingContract(sess.ContractID); err == nil && contract != nil {
			a.HourlyRate, a.OverageRate = contract.HourlyRateMinor, s.overageRate(contract)
		}
		s.billSession(a, end)
	}
}

func (s *Service) tickActive() {
	s.mu.Lock()
	snap := make([]*activeSession, 0, len(s.active))
	ids := make([]string, 0, len(s.active))
	for _, a := range s.active {
		cp := *a
		snap = append(snap, &cp)
		ids = append(ids, a.ID)
	}
	s.mu.Unlock()

	if len(ids) > 0 {
		if err := s.db.KeepBillingSessions(ids, s.nowUTC()); err != nil {
			log.Printf("[billing] KeepBillingSessions: %v", err)
		}
	}
	for _, a := range snap {
		s.enterMonth(a)
		s.updateActiveProgress(a)
	}
}

func (s *Service) updateActiveProgress(a *activeSession) {
	now := s.nowUTC()
	rules := s.rulesForContract(a.ContractID)
	billedMin, _ := billedMinutes(billableSeconds(s.sessionPauses(a.ID), a.MonthStartedAt, now, now, rules), s.roundMinForContract(a.ContractID), 0, 0, false, rules)

	s.mu.Lock()
	cur, ok := s.active[a.RelayUUID]
	if !ok {
		s.mu.Unlock()
		return
	}
	cur.LastBilledMin = billedMin

	overageMin := 0
	if billedMin > cur.RemainingAtStart {
		overageMin = billedMin - cur.RemainingAtStart
	}
	newPhase := PhaseIncluded
	if overageMin > 0 {
		newPhase = PhaseOverage
	}
	if newPhase != cur.Phase {
		cur.Phase = newPhase
		s.mu.Unlock()
		_ = s.db.InsertBillingLedgerEntry(&db.BillingSessionLedger{
			SessionID: cur.ID,
			EventType: LedgerPhaseChange,
			Details:   newPhase,
		})
		s.mu.Lock()
	}
	s.mu.Unlock()
}

// finalizeSession bills a session that ends now.
func (s *Service) finalizeSession(a *activeSession) {
	s.billSession(a, s.nowUTC())
}

// billSession bills a session that ended at now. Its minutes are worked out
// once, on the whole of it, and then given to the billing months it ran in:
// to each month but the last the whole minutes of its part, to the last one
// the rest. The included minutes of a month come from that month. A session
// charges its contract once: one whose server stopped while it did is
// closed with its minutes as included ones.
func (s *Service) billSession(a *activeSession, now time.Time) {
	sess, err := s.db.GetBillingSession(a.ID)
	if err != nil || sess == nil {
		return
	}
	rules := s.rulesForContract(a.ContractID)
	pauses := s.closeOpenPause(a.ID, s.sessionPauses(a.ID), now)
	billable := billableSeconds(pauses, a.StartedAt, now, now, rules)
	total, rule := billedMinutes(billable, s.roundMinForContract(a.ContractID), 0, billable, true, rules)

	status := StatusPendingReport
	if !rules.RequireWorkReport || rule == RuleFree {
		status = StatusClosed
	}
	charged := s.hasCharged(a.ID)
	if !charged {
		s.recordRules(a.ID, unbilledSeconds(pauses, a.StartedAt, now, now, rules), rule)
		_ = s.db.InsertBillingLedgerEntry(&db.BillingSessionLedger{SessionID: a.ID, EventType: LedgerCharge, Details: strconv.Itoa(total)})
	} else {
		addSessionUsage(sess, a, total, total, 0)
	}

	contract, _ := s.db.GetBillingContract(a.ContractID)
	packageID, limit := "", 0
	if contract != nil {
		packageID, limit = contract.PackageID, contract.RemainingMinutes
		if pkg, _ := s.db.GetBillingPackage(packageID); pkg != nil {
			limit = pkg.IncludedMinutes
		}
	}
	loc, left := s.billingLocation(), total
	for from := a.StartedAt; !charged; {
		boundary, crosses := SplitAtMonthBoundary(from, now, loc)
		minutes := left
		if crosses {
			whole := billableSeconds(pauses, a.StartedAt, boundary, now, rules) / 60
			minutes = max(min(whole-(total-left), left), 0)
		} else if contract != nil {
			_ = s.EnsureContractPeriod(contract)
		}
		s.billStretch(sess, a, packageID, limit, from, minutes)
		left -= minutes
		if !crosses {
			break
		}
		from = boundary
	}

	sess.EndedAt = httpx.TimePtr(&now)
	sess.RawSeconds = max(int(now.Sub(sess.StartedAt.Time).Seconds()), 0)
	sess.BillingPhase = PhaseIncluded
	if sess.OverageMinutes > 0 {
		sess.BillingPhase = PhaseOverage
	}
	sess.Status = status
	_ = s.db.UpdateBillingSession(sess)
	_ = s.db.InsertBillingLedgerEntry(&db.BillingSessionLedger{
		SessionID: a.ID,
		EventType: LedgerSessionEnd,
	})
}

// hasCharged reports whether a session began to take minutes from its
// contract.
func (s *Service) hasCharged(sessionID string) bool {
	entries, err := s.db.ListBillingLedger(sessionID)
	return err == nil && slices.ContainsFunc(entries, func(e *db.BillingSessionLedger) bool { return e.EventType == LedgerCharge })
}

// billStretch adds the minutes of the part of a session that began at from
// to the session and to the total of its billing month.
func (s *Service) billStretch(sess *db.BillingSession, a *activeSession, packageID string, limit int, from time.Time, minutes int) {
	use := db.BillingIncludedUse{ContractID: a.ContractID, PackageID: packageID, PeriodYM: string(PeriodYMAt(from, s.billingLocation())),
		Timezone: s.billingTimezoneName(), Currency: a.Currency, Minutes: minutes, Limit: limit}
	included, err := s.db.TakeBillingIncluded(use)
	if err != nil {
		// The customer isn't charged for what the contract couldn't be asked
		log.Printf("[billing] Included minutes of session %s for %s: %v", a.ID, use.PeriodYM, err)
		included = minutes
	}
	overage := addSessionUsage(sess, a, minutes, included, minutes-included)
	s.applyUsageToPeriod(a.ContractID, packageID, a.Currency, from, 0, minutes-included, overage, limit)
}

// SubmitWorkReport attaches a technician report and closes the session.
func (s *Service) SubmitWorkReport(sessionID, operatorID, summary, category, ticketRef string) error {
	summary = trim(summary, 8000)
	if summary == "" {
		return errors.New("summary required")
	}
	sess, err := s.db.GetBillingSession(sessionID)
	if err != nil {
		return err
	}
	if sess.Status == StatusClosed {
		return errors.New("session already closed")
	}
	if _, err := s.db.GetBillingWorkReportBySession(sessionID); err == nil {
		return errors.New("report already submitted")
	}
	if err := s.db.CreateBillingWorkReport(&db.BillingWorkReport{
		SessionID:  sessionID,
		OperatorID: operatorID,
		Summary:    summary,
		Category:   trim(category, 128),
		TicketRef:  trim(ticketRef, 128),
	}); err != nil {
		return err
	}
	sess.Status = StatusClosed
	return s.db.UpdateBillingSession(sess)
}

// deviceName is the name the console shows for a device: the alias set in
// the console, else the hostname it reports; "" for an unknown device.
func (s *Service) deviceName(id string) string {
	p, err := s.db.GetPeer(id)
	if err != nil || p == nil {
		return ""
	}
	if name := strings.TrimSpace(p.DisplayName); name != "" {
		return name
	}
	return strings.TrimSpace(p.Hostname)
}

// addSessionUsage adds a stretch of a session (the whole of it, or the
// part in one billing month) to its minutes and works out its amounts
// again from all its minutes, so a session's amount is rounded once. It
// returns what the stretch adds to the overage amount, for the month's
// total: the months of a session add up to its amount.
func addSessionUsage(sess *db.BillingSession, a *activeSession, billedMin, includedUsed, overageMin int) int64 {
	before := sess.AmountOverageMinor
	sess.BilledMinutes += billedMin
	sess.IncludedMinutesUsed += includedUsed
	sess.OverageMinutes += overageMin
	sess.AmountIncludedMinor = money.Amount(sess.IncludedMinutesUsed, a.HourlyRate)
	sess.AmountOverageMinor = money.Amount(sess.OverageMinutes, a.OverageRate)
	return sess.AmountOverageMinor - before
}

func roundUpMinutes(seconds, roundMin int) int {
	if roundMin <= 0 {
		roundMin = money.DefaultRoundingMinutes
	}
	mins := float64(seconds) / 60.0
	return int(math.Ceil(mins/float64(roundMin))) * roundMin
}

func trim(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max]
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
