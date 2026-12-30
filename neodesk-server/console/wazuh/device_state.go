package wazuh

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

const (
	SyncVulnerabilities = "vulnerabilities"
	SyncSCA             = "sca"
	SyncInventory       = "inventory"

	stateBatchSize = 250
	stateEvery     = 30 * time.Minute
	stateMaxCount  = 1_000_000_000
)

const createDeviceState = `CREATE TABLE IF NOT EXISTS wazuh_device_state (
	connection_id TEXT NOT NULL REFERENCES wazuh_connections(id) ON DELETE CASCADE,
	agent_id TEXT NOT NULL,
	kind TEXT NOT NULL,
	row_key TEXT NOT NULL,
	device_id TEXT NOT NULL,
	device_key TEXT NOT NULL,
	org_id TEXT,
	inventory_gen BIGINT NOT NULL,
	attempt_ms BIGINT NOT NULL,
	observed_ms BIGINT NOT NULL DEFAULT 0,
	payload TEXT NOT NULL DEFAULT '',
	critical_count BIGINT NOT NULL DEFAULT 0,
	high_count BIGINT NOT NULL DEFAULT 0,
	PRIMARY KEY (connection_id, agent_id, kind)
)`

func ensureDeviceState(ctx context.Context, db *store.DB) error {
	for _, stmt := range []string{
		createDeviceState,
		`CREATE INDEX IF NOT EXISTS idx_wazuh_state_device ON wazuh_device_state(device_id)`,
	} {
		if _, err := db.Exec(ctx, stmt); err != nil {
			return fmt.Errorf("wazuh device state: %w", err)
		}
	}
	return nil
}

// VulnerabilityState counts findings on packages, as Wazuh indexes them.
type VulnerabilityState struct {
	Critical int64           `json:"critical"`
	High     int64           `json:"high"`
	Medium   int64           `json:"medium"`
	Low      int64           `json:"low"`
	Worst    *CVE            `json:"worst_cve"`
	Detected httpx.MilliTime `json:"last_detection_at"`
}

type CVE struct {
	ID       string  `json:"id"`
	Score    float64 `json:"score"`
	Severity string  `json:"severity"`
}

type stateTarget struct {
	agentID      string
	name         string
	registeredMS int64
	rowKey       string
	rev          int64
	device       device
}

// stateLinks is the identity join used by the readers and the scheduler.
// It excludes old observations even when a link was removed and rebuilt.
const stateLinks = `s.connection_id = a.connection_id AND s.agent_id = a.agent_id
	AND s.row_key = a.row_key AND s.device_id = a.device_id AND s.device_key = ` + deviceKey + `
	AND COALESCE(s.org_id, '') = COALESCE(a.org_id, '') AND s.inventory_gen = c.inventory_gen`

func stateScope() string {
	return ` AND ((c.scope = 'server' AND (COALESCE(a.org_id, '') = ''
			OR EXISTS (SELECT 1 FROM org_devices os2 WHERE os2.device_id = p.id AND os2.org_id = a.org_id)))
		OR (c.scope = 'organization' AND c.org_id = a.org_id
			AND EXISTS (SELECT 1 FROM org_devices os WHERE os.device_id = p.id AND os.org_id = c.org_id)))`
}

func (s *Service) stateTargets(ctx context.Context, c *Connection, kind, skipAgentID string, due int64, limit int) ([]stateTarget, error) {
	db := s.o.DB
	attempt := "COALESCE(s.attempt_ms, 0)"
	if kind == SyncSCA {
		attempt = scaDueSQL
	}
	rows, err := db.Query(ctx, `SELECT a.agent_id, a.registered_ms, a.row_key, a.rev, p.id, `+deviceKey+`, COALESCE(a.org_id, '')`+
		eligibleStateLinks(db, kind)+` AND `+attempt+` <= ? ORDER BY `+attempt+`, a.agent_id LIMIT ?`,
		kind, c.ID, c.InventoryGen, skipAgentID, due, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []stateTarget
	for rows.Next() {
		var t stateTarget
		if err := rows.Scan(&t.agentID, &t.registeredMS, &t.rowKey, &t.rev, &t.device.ID, &t.device.Key, &t.device.OrgID); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

type stateObservation struct {
	value          any
	critical, high int64
}

func (s *Service) writeState(ctx context.Context, c *Connection, run *syncRun, targets []stateTarget, values map[string]stateObservation, now int64, mark bool) (int, error) {
	db := s.o.DB
	written := 0
	err := db.InTx(ctx, func(tx *store.Tx) error {
		if err := run.guard(ctx, tx); err != nil {
			return err
		}
		var fields []*devicefields.Field
		if s.o.Fields != nil && len(values) > 0 {
			all, err := devicefields.KeptFieldsIn(ctx, tx, keeperOf(c.ID))
			if err != nil {
				return err
			}
			for _, f := range all {
				if fieldStateKind(f.Key) == run.kind {
					fields = append(fields, f)
				}
			}
		}
		var sets []devicefields.Set
		for _, t := range targets {
			// Device lifecycle and link changes take the same agent lock
			// before clearing or moving rows. Match the exact link read.
			r, err := tx.Exec(ctx, `UPDATE wazuh_agents SET rev = rev WHERE connection_id = ? AND agent_id = ?
				AND row_key = ? AND rev = ? AND device_id = ? AND gone_ms = 0 AND missed = 0`,
				c.ID, t.agentID, t.rowKey, t.rev, t.device.ID)
			if err != nil {
				return err
			}
			if n, err := r.RowsAffected(); err != nil {
				return err
			} else if n == 0 {
				continue
			}
			if err := sameDevice(ctx, tx, db, c, t.device); err != nil {
				continue
			}
			value, measured := values[t.agentID]
			if !mark && !measured {
				continue
			}
			var observed int64
			var payload string
			if measured {
				raw, err := json.Marshal(value.value)
				if err != nil {
					return err
				}
				observed, payload = now, string(raw)
			}
			// A failed refresh records its attempt time and keeps a last
			// good result only when the stored row has the same identity.
			if !measured {
				_, err = tx.Exec(ctx, `DELETE FROM wazuh_device_state WHERE connection_id = ? AND agent_id = ? AND kind = ?
					AND (row_key <> ? OR device_id <> ? OR device_key <> ? OR COALESCE(org_id, '') <> ? OR inventory_gen <> ?)`,
					c.ID, t.agentID, run.kind, t.rowKey, t.device.ID, t.device.Key, t.device.OrgID, c.InventoryGen)
				if err != nil {
					return err
				}
			}
			_, err = tx.Exec(ctx, `INSERT INTO wazuh_device_state
				(connection_id, agent_id, kind, row_key, device_id, device_key, org_id, inventory_gen, attempt_ms, observed_ms, payload, critical_count, high_count)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (connection_id, agent_id, kind) DO UPDATE SET
				row_key = excluded.row_key, device_id = excluded.device_id, device_key = excluded.device_key,
				org_id = excluded.org_id, inventory_gen = excluded.inventory_gen, attempt_ms = excluded.attempt_ms,
				observed_ms = CASE WHEN excluded.observed_ms > 0 THEN excluded.observed_ms ELSE wazuh_device_state.observed_ms END,
				payload = CASE WHEN excluded.observed_ms > 0 THEN excluded.payload ELSE wazuh_device_state.payload END,
				critical_count = CASE WHEN excluded.observed_ms > 0 THEN excluded.critical_count ELSE wazuh_device_state.critical_count END,
				high_count = CASE WHEN excluded.observed_ms > 0 THEN excluded.high_count ELSE wazuh_device_state.high_count END`,
				c.ID, t.agentID, run.kind, t.rowKey, t.device.ID, t.device.Key, nullable(t.device.OrgID),
				c.InventoryGen, now, observed, payload, value.critical, value.high)
			if err != nil {
				return err
			}
			if measured {
				written++
				for _, f := range fields {
					p, err := parseKeptState(f, value.value)
					if err != nil {
						return err
					}
					sets = append(sets, devicefields.Set{Field: f, DeviceID: t.device.ID, Value: p})
				}
			}
		}
		if len(sets) > 0 {
			_, err := s.o.Fields.WriteKeptIn(ctx, tx, keeperOf(c.ID), sets)
			return err
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return written, nil
}

func stateEnabled(c *Connection, kind string) bool {
	if !c.Enabled || !c.Sync.Agents {
		return false
	}
	switch kind {
	case SyncVulnerabilities:
		return c.Sync.Vulnerabilities
	case SyncSCA:
		return c.Sync.SCA
	case SyncInventory:
		return c.Sync.Inventory
	}
	return false
}

func stateAvailability(c *Connection, cl Client, v Version, kind string) string {
	switch {
	case !stateEnabled(c, kind):
		return "sync_disabled"
	case kind != SyncSCA && (c.IndexerURL == "" || c.IndexerUser == "" || c.IndexerPasswordSealed == ""):
		return "no_indexer_login"
	case v == (Version{}):
		return "version_unknown"
	case !cl.DeviceStateAvailable(v, kind):
		return "unsupported_version"
	case kind != SyncSCA && c.StateManager == "":
		return "manager_unknown"
	default:
		return ""
	}
}

func (s *Service) stateVersion(ctx context.Context, c *Connection, cl Client) Version {
	var raw string
	_ = s.o.DB.QueryRow(ctx, `SELECT version FROM wazuh_agents WHERE connection_id = ? AND agent_id = ? AND gone_ms = 0`,
		c.ID, cl.ManagerAgent()).Scan(&raw)
	if v, ok := ParseVersion(raw); ok {
		return v
	}
	v, _ := ParseVersion(c.Version)
	return v
}

// stateSlots gives a bounded share of the connection's requests per minute.
// Carry fractions across minute boundaries so a small budget still advances.
func stateSlots(now time.Time, budget, share int) int {
	return stateIntervalSlots(now, budget, share, time.Minute)
}

func stateIntervalSlots(now time.Time, budget, share int, interval time.Duration) int {
	index := now.UnixNano() / int64(interval)
	period := int64(100 * (time.Minute / interval))
	rate := int64(budget * share)
	return int((index+1)*rate/period - index*rate/period)
}

// RunDeviceState dispatches a bounded pass each minute on the sync lease.
func (s *Service) RunDeviceState(ctx context.Context) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.runSCA(ctx)
	}()
	defer func() { <-done }()
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		if s.o.SyncLease == nil || s.o.SyncLease() {
			s.syncDeviceStateDue(ctx)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s *Service) syncDeviceStateDue(ctx context.Context) {
	conns, err := listConnections(ctx, s.o.DB)
	if err != nil {
		return
	}
	now := s.o.Now()
	for _, c := range conns {
		if ctx.Err() != nil || (s.o.SyncLease != nil && !s.o.SyncLease()) {
			return
		}
		if n := stateSlots(now, c.Budget, 10); n > 0 {
			_, _ = s.syncVulnerabilityState(ctx, c, n)
		}
		if n := stateSlots(now, c.Budget, 10); n > 0 {
			_, _ = s.syncInventoryState(ctx, c, n)
		}
	}
}

func (s *Service) statePageSize(ctx context.Context, run *syncRun, maxSize int) (int, error) {
	var size int
	err := s.o.DB.QueryRow(ctx, `SELECT page_size FROM wazuh_syncs WHERE connection_id = ? AND kind = ?`, run.connID, run.kind).Scan(&size)
	if err != nil {
		return 0, err
	}
	if size < 1 || size > maxSize {
		size = maxSize
	}
	return size, nil
}

func smallerStatePage(size int, err error) int {
	var r *RequestError
	if errors.As(err, &r) && (r.Kind == KindPartial || r.Kind == KindTooLarge || r.Kind == KindInvalid) {
		return max(size/2, 1)
	}
	return size
}

// claimStateSync reserves this feature's request allowance for its time
// slot even when the previous worker stopped or changed mid-slot.
// ErrSyncRunning when the slot is taken or the connection changed.
func (s *Service) claimStateSync(ctx context.Context, c *Connection, kind, token string, slot time.Time) error {
	db := s.o.DB
	err := db.InTx(ctx, func(tx *store.Tx) error {
		r, err := tx.Exec(ctx, `UPDATE wazuh_connections SET inventory_gen = inventory_gen
			WHERE id = ? AND inventory_gen = ? AND revision = ? AND enabled = 1 AND sync_agents = 1`, c.ID, c.InventoryGen, c.Revision)
		if err != nil {
			return err
		}
		if n, _ := r.RowsAffected(); n == 0 {
			return errSuperseded
		}
		if _, err := tx.Exec(ctx, `INSERT INTO wazuh_syncs (connection_id, kind) VALUES (?, ?) ON CONFLICT DO NOTHING`, c.ID, kind); err != nil {
			return err
		}
		return affected(tx.Exec(ctx, `UPDATE wazuh_syncs SET claim_token = ?, claim_until_ms = `+dbNow(db)+` + ?, last_slot_ms = ?
			WHERE connection_id = ? AND kind = ? AND last_slot_ms < ? AND (claim_token = '' OR claim_until_ms < `+dbNow(db)+`)`,
			token, agentSyncClaim.Milliseconds(), slot.UnixMilli(), c.ID, kind, slot.UnixMilli()))
	})
	if errors.Is(err, ErrChanged) || errors.Is(err, errSuperseded) {
		return ErrSyncRunning
	}
	return err
}

func (s *Service) syncVulnerabilityState(ctx context.Context, c *Connection, limit int) (*SyncResult, error) {
	return s.runDeviceState(ctx, c, SyncVulnerabilities, func(ctx context.Context, cl Client, run *syncRun, started time.Time, res *SyncResult) error {
		size, err := s.statePageSize(ctx, run, stateBatchSize)
		if err != nil {
			return err
		}
		res.PageSize = size
		targets, err := s.stateTargets(ctx, c, run.kind, cl.ManagerAgent(), started.Add(-stateEvery).UnixMilli(), size*limit)
		if err != nil {
			return err
		}
		if len(targets) > 0 {
			if err := s.beginStateRound(ctx, run, cl.ManagerAgent(), started.UnixMilli()); err != nil {
				return err
			}
		}
		var failed error
		for i := 0; i < len(targets); i += size {
			batch := targets[i:min(i+size, len(targets))]
			agents := make([]stateAgent, 0, len(batch))
			for _, t := range batch {
				agents = append(agents, stateAgent{ID: t.agentID, RegisteredMS: t.registeredMS})
			}
			observations := make(map[string]stateObservation, len(batch))
			found, readErr := cl.VulnerabilitySummary(ctx, c.StateManager, agents)
			if readErr != nil {
				failed = readErr
				res.PageSize = min(res.PageSize, smallerStatePage(size, readErr))
			} else {
				for _, agent := range agents {
					v := found[agent.ID]
					observations[agent.ID] = stateObservation{v, v.Critical, v.High}
				}
			}
			written, err := s.writeState(ctx, c, run, batch, observations, started.UnixMilli(), true)
			if err != nil {
				return err
			}
			res.Agents += written
		}
		if failed == nil && len(targets) > 0 {
			res.PageSize = min(stateBatchSize, size*2)
		}
		return failed
	})
}

func (s *Service) runDeviceState(ctx context.Context, c *Connection, kind string, read func(context.Context, Client, *syncRun, time.Time, *SyncResult) error) (*SyncResult, error) {
	if !stateEnabled(c, kind) || s.showsNothing(ctx, c) {
		return nil, ErrSyncOff
	}
	cl, err := s.clientFor(c)
	if err != nil {
		return nil, err
	}
	if stateAvailability(c, cl, s.stateVersion(ctx, c, cl), kind) != "" {
		return nil, nil
	}
	token, err := newToken()
	if err != nil {
		return nil, err
	}
	started := s.o.Now()
	interval := time.Minute
	if kind == SyncSCA {
		interval = 10 * time.Second
	}
	if err := s.claimStateSync(ctx, c, kind, token, started.Truncate(interval)); err != nil {
		return nil, err
	}
	run := &syncRun{connID: c.ID, gen: c.InventoryGen, token: token, kind: kind, db: s.o.DB}
	work, cancel := context.WithTimeout(ctx, agentSyncDeadline-syncReserve)
	defer cancel()
	var requests int64
	result := &SyncResult{ConnectionID: c.ID}
	readErr := read(withRequestCounter(work, &requests), cl, run, started, result)
	result.Requests = int(atomic.LoadInt64(&requests))
	result.DurationMS = s.o.Now().Sub(started).Milliseconds()
	result.Complete = readErr == nil
	if readErr != nil {
		result.Error = stateError(readErr)
	}
	final, done := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer done()
	finished := s.o.Now().UnixMilli()
	if err := s.finishStateRun(final, c, run, stateExcludedAgent(cl, kind), started.UnixMilli(), finished, result); err != nil && readErr == nil {
		readErr = err
		result.Complete, result.Error = false, stateError(err)
	}
	s.releaseSync(final, c.ID, kind, token)
	return result, readErr
}

func stateError(err error) string {
	var request *RequestError
	switch {
	case errors.As(err, &request), errors.Is(err, errSuperseded), errors.Is(err, errStateIndexMissing):
		return err.Error()
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "the state read ran out of time"
	default:
		return "the device state could not be saved or read"
	}
}

// DeviceState is the per-link answer for the device panel.
type DeviceState struct {
	Vulnerabilities      *VulnerabilityState `json:"vulnerabilities"`
	VulnerabilitiesAt    httpx.MilliTime     `json:"vulnerabilities_at"`
	VulnerabilitiesState string              `json:"vulnerabilities_state"`
	SCA                  *SCAState           `json:"sca"`
	SCAAt                httpx.MilliTime     `json:"sca_at"`
	SCAState             string              `json:"sca_state"`
	// SCANextAt is when NeoDesk asks Wazuh again while it has no scan
	// result for the agent; 0 otherwise.
	SCANextAt httpx.MilliTime `json:"sca_next_at"`
	// SCAPolicyFile is the NeoDesk client's policy file the device's
	// report says NeoDesk placed for this agent, "" none; SCAPolicyResults
	// where its results stand in what NeoDesk last read from Wazuh:
	// current, earlier, not_listed, "" when that can't be told
	SCAPolicyFile    string          `json:"sca_policy_file"`
	SCAPolicyResults string          `json:"sca_policy_results"`
	Inventory        *InventoryState `json:"inventory"`
	InventoryAt      httpx.MilliTime `json:"inventory_at"`
	InventoryState   string          `json:"inventory_state"`
}

func (s *Service) deviceState(ctx context.Context, c *Connection, a *AgentRow) (*DeviceState, error) {
	out := &DeviceState{}
	cl := newestClient()
	v := s.stateVersion(ctx, c, cl)
	reason := func(kind string) string {
		if kind != SyncSCA && a.AgentID == cl.ManagerAgent() {
			return "manager_agent"
		}
		return stateAvailability(c, cl, v, kind)
	}
	if err := s.readSCAState(ctx, c, a, out, reason(SyncSCA)); err != nil {
		return nil, err
	}
	if err := s.readInventoryState(ctx, c, a, out, reason(SyncInventory)); err != nil {
		return nil, err
	}
	out.VulnerabilitiesState = reason(SyncVulnerabilities)
	if out.VulnerabilitiesState != "" {
		return out, nil
	}
	out.VulnerabilitiesState = "awaiting_sync"
	raw, observed, err := s.statePayload(ctx, c, a, SyncVulnerabilities)
	if err != nil {
		return nil, err
	}
	if observed == 0 {
		st, err := s.SyncStateOf(ctx, c.ID, SyncVulnerabilities)
		if err != nil {
			return nil, err
		}
		if st.Error == errStateIndexMissing.Error() {
			out.VulnerabilitiesState = "index_missing"
		}
		return out, nil
	}
	if err := json.Unmarshal([]byte(raw), &out.Vulnerabilities); err != nil {
		return nil, err
	}
	out.VulnerabilitiesAt, out.VulnerabilitiesState = httpx.MilliTime(observed), "available"
	return out, nil
}

func (s *Service) statePayload(ctx context.Context, c *Connection, a *AgentRow, kind string) (string, int64, error) {
	db := s.o.DB
	var raw string
	var observed int64
	err := db.QueryRow(ctx, `SELECT s.payload, s.observed_ms FROM wazuh_device_state s
		JOIN wazuh_agents a ON a.connection_id = s.connection_id AND a.agent_id = s.agent_id
		JOIN wazuh_connections c ON c.id = a.connection_id JOIN peers p ON p.id = a.device_id
		WHERE `+stateLinks+` AND c.id = ? AND c.inventory_gen = ? AND a.agent_id = ? AND a.row_key = ?
		AND a.device_id = ? AND a.gone_ms = 0 AND (c.agent_group = '' OR a.missed = 0) AND s.kind = ? AND `+peersAlive(db)+stateScope(),
		c.ID, c.InventoryGen, a.AgentID, a.RowKey, a.DeviceID, kind).Scan(&raw, &observed)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return raw, observed, err
}

func clearDeviceState(ctx context.Context, q store.Querier, connID string, kinds ...string) error {
	if len(kinds) == 0 || containsString(kinds, SyncSCA) {
		if err := resetSCASchedule(ctx, q, connID, ""); err != nil {
			return err
		}
	}
	args := []any{connID}
	query := `DELETE FROM wazuh_device_state WHERE connection_id = ?`
	if len(kinds) > 0 {
		query += ` AND kind IN (?` + strings.Repeat(", ?", len(kinds)-1) + `)`
		for _, k := range kinds {
			args = append(args, k)
		}
	}
	_, err := q.Exec(ctx, query, args...)
	return err
}
