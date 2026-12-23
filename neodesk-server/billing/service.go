package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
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

	pendingRelayTTL = 10 * time.Minute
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
	ID               string
	OrgID            string
	ContractID       string
	RelayUUID        string
	StartedAt        time.Time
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
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			s.tickActive()
			s.sweepStalePending()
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
	overageRate := contract.HourlyRateMinor
	if contract.OverageRateMinor != nil {
		overageRate = *contract.OverageRateMinor
	} else if pkg, err := s.db.GetBillingPackage(contract.PackageID); err == nil && pkg != nil {
		overageRate = pkg.OverageRateMinor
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
		RemainingAtStart: contract.RemainingMinutes,
		OverageRate:      overageRate,
		HourlyRate:       contract.HourlyRateMinor,
		Currency:         meta.Currency,
		Phase:            PhaseIncluded,
	}
	s.mu.Unlock()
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
	s.finalizeSession(active)
}

func (s *Service) tickActive() {
	s.mu.Lock()
	snap := make([]*activeSession, 0, len(s.active))
	for _, a := range s.active {
		cp := *a
		snap = append(snap, &cp)
	}
	s.mu.Unlock()

	for _, a := range snap {
		s.settleCrossingMonth(a)
		s.updateActiveProgress(a)
	}
}

func (s *Service) updateActiveProgress(a *activeSession) {
	now := s.nowUTC()
	rawSecs := int(now.Sub(a.StartedAt).Seconds())
	if rawSecs < 0 {
		rawSecs = 0
	}
	rules := s.rulesForContract(a.ContractID)
	unbilled := unbilledSeconds(s.sessionPauses(a.ID), a.StartedAt, now, now, rules)
	prior := 0
	if sess, err := s.db.GetBillingSession(a.ID); err == nil && sess != nil {
		prior = sess.BilledMinutes
	}
	billedMin, _ := billedMinutes(rawSecs-unbilled, s.roundMinForContract(a.ContractID), prior, 0, false, rules)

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

func (s *Service) finalizeSession(a *activeSession) {
	// Settle month-boundary segments first (mutates a.StartedAt / RemainingAtStart).
	s.settleCrossingMonth(a)

	sess, err := s.db.GetBillingSession(a.ID)
	if err != nil || sess == nil {
		return
	}
	now := s.nowUTC()
	rules := s.rulesForContract(a.ContractID)
	pauses := s.closeOpenPause(a.ID, s.sessionPauses(a.ID), now)
	rawSecs := int(now.Sub(a.StartedAt).Seconds())
	if rawSecs < 0 {
		rawSecs = 0
	}
	unbilled := unbilledSeconds(pauses, a.StartedAt, now, now, rules)
	sessionBillable := int(now.Sub(sess.StartedAt.Time).Seconds()) - unbilledSeconds(pauses, sess.StartedAt.Time, now, now, rules)
	roundMin := s.roundMinForContract(a.ContractID)
	billedMin, rule := billedMinutes(rawSecs-unbilled, roundMin, sess.BilledMinutes, sessionBillable, true, rules)
	includedUsed := min(billedMin, a.RemainingAtStart)
	overageMin := 0
	if billedMin > a.RemainingAtStart {
		overageMin = billedMin - a.RemainingAtStart
	}
	phase := PhaseIncluded
	if overageMin > 0 {
		phase = PhaseOverage
	}

	status := StatusPendingReport
	if !rules.RequireWorkReport || rule == RuleFree {
		status = StatusClosed
	}
	s.recordRules(a.ID, unbilled, rule)

	sess.EndedAt = httpx.TimePtr(&now)
	sess.RawSeconds = int(now.Sub(sess.StartedAt.Time).Seconds())
	if sess.RawSeconds < 0 {
		sess.RawSeconds = 0
	}
	sess.BillingPhase = phase
	periodOverage := addSessionUsage(sess, a, billedMin, includedUsed, overageMin)
	sess.Status = status
	_ = s.db.UpdateBillingSession(sess)
	_ = s.db.InsertBillingLedgerEntry(&db.BillingSessionLedger{
		SessionID: a.ID,
		EventType: LedgerSessionEnd,
	})

	if contract, err := s.db.GetBillingContract(a.ContractID); err == nil && contract != nil {
		_ = s.EnsureContractPeriod(contract)
		contract, _ = s.db.GetBillingContract(a.ContractID)
		if contract == nil {
			return
		}
		newRemaining := contract.RemainingMinutes - includedUsed
		if newRemaining < 0 {
			newRemaining = 0
		}
		contract.RemainingMinutes = newRemaining
		_ = s.db.UpdateBillingContract(contract)

		limitSnap := contract.RemainingMinutes + includedUsed
		if pkg, _ := s.db.GetBillingPackage(contract.PackageID); pkg != nil {
			limitSnap = pkg.IncludedMinutes
		}
		s.applyUsageToPeriod(contract.ID, contract.PackageID, a.Currency, a.StartedAt, includedUsed, overageMin, periodOverage, limitSnap)
	}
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
