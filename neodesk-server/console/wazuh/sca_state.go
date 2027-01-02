package wazuh

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

const scaEvery = 24 * time.Hour

// scaRetry is when an agent whose read failed for a passing reason is
// asked again, and the first wait for an agent without a scan result: an
// agent's first scan can end any time after NeoDesk's first read. Without
// a scan the wait doubles each time up to scaRetryMax, so agents that
// never scan (registered and never connected, or SCA switched off) don't
// hold up the daily reads of the others; a scan seen or the agent's first
// contact starts it at scaRetry again.
const (
	scaRetry    = time.Hour
	scaRetryMax = 24 * time.Hour
)

// scaReadNowAgents is how many agents a read on request reads at once.
const scaReadNowAgents = 5

// Older rows only recorded the attempt time.
const scaDueSQL = "COALESCE(NULLIF(a.sca_due_ms, 0), NULLIF(a.sca_attempt_ms, 0) + 86400000, 0)"

type SCAPolicy struct {
	ID            string          `json:"id"`
	Name          string          `json:"name"`
	Score         float64         `json:"score"`
	Pass          int64           `json:"pass_count"`
	Fail          int64           `json:"fail_count"`
	NotApplicable int64           `json:"not_applicable_count"`
	ScannedAt     httpx.MilliTime `json:"last_scan_at"`
	// FileHash is the SHA-256 of the policy file as Wazuh lists it, ""
	// when Wazuh doesn't say
	FileHash string `json:"file_hash"`
}

type SCAState struct {
	// Score is the lowest score among current policies, or null before a scan.
	Score             *float64        `json:"score"`
	ScannedAt         httpx.MilliTime `json:"last_scan_at"`
	Policies          []SCAPolicy     `json:"policies"`
	PoliciesTruncated bool            `json:"policies_truncated"`
}

// reserveSCA records the daily attempt before any request can go out.
// The attempt follows the agent's registration even if its device link
// changes while the request is in flight.
func (s *Service) reserveSCA(ctx context.Context, run *syncRun, t stateTarget, now int64) (bool, error) {
	var reserved bool
	err := s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		if err := run.guard(ctx, tx); err != nil {
			return err
		}
		r, err := tx.Exec(ctx, `UPDATE wazuh_agents AS a SET sca_attempt_ms = ?, sca_due_ms = ? WHERE connection_id = ? AND agent_id = ?
			AND row_key = ? AND rev = ? AND gone_ms = 0 AND missed = 0 AND device_id = ?
			AND `+scaDueSQL+` <= ?`, now, now+scaEvery.Milliseconds(), run.connID, t.agentID, t.rowKey, t.rev, t.device.ID, now)
		if err != nil {
			return err
		}
		n, err := r.RowsAffected()
		reserved = n == 1
		return err
	})
	return reserved, err
}

// runSCA spaces requests over the day. The agent calls get 15% of each
// connection's budget. Occasional sign-ins use the shared bucket.
// At 30/min this permits 4.5 agents/min, compared with the 3.47/min
// needed to cover 5,000/day. Below that rate the oldest attempt goes first.
func (s *Service) runSCA(ctx context.Context) {
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	var pruned time.Time
	for {
		if s.o.SyncLease == nil || s.o.SyncLease() {
			if now := s.o.Now(); now.Sub(pruned) >= prunePolicyFilesEvery {
				if _, err := s.prunePolicyFiles(ctx); err == nil {
					pruned = now
				}
			}
			conns, err := listConnections(ctx, s.o.DB)
			if err == nil {
				now := s.o.Now()
				for _, c := range conns {
					if ctx.Err() != nil || (s.o.SyncLease != nil && !s.o.SyncLease()) {
						return
					}
					if n := stateIntervalSlots(now, c.Budget, 15, 10*time.Second); n > 0 {
						_, _ = s.syncSCAState(ctx, c, n)
					}
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s *Service) syncSCAState(ctx context.Context, c *Connection, limit int) (*SyncResult, error) {
	return s.runDeviceState(ctx, c, SyncSCA, func(ctx context.Context, cl Client, run *syncRun, started time.Time, res *SyncResult) error {
		targets, err := s.stateTargets(ctx, c, run.kind, "", started.UnixMilli(), limit)
		if err != nil {
			return err
		}
		if len(targets) > 0 {
			if err := s.beginStateRound(ctx, run, "", started.UnixMilli()); err != nil {
				return err
			}
		}
		var failed error
		for _, t := range targets {
			ok, err := s.reserveSCA(ctx, run, t, started.UnixMilli())
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			value, err := cl.SCASummary(ctx, stateAgent{ID: t.agentID, RegisteredMS: t.registeredMS})
			if err != nil {
				failed = err
				var req *RequestError
				if errors.As(err, &req) && (req.Kind == KindUnreachable || req.Kind == KindRateLimited) {
					retry := s.o.Now().Add(scaRetry)
					if req.RetryAt.After(retry) {
						retry = req.RetryAt
					}
					if err := s.retrySCA(ctx, run, t, started.UnixMilli(), retry.UnixMilli()); err != nil {
						return err
					}
				}
				// The attempt stays with the agent's last result; the error
				// goes into the sync's record with its time
				if _, err := s.writeState(ctx, c, run, []stateTarget{t}, nil, started.UnixMilli(), true); err != nil {
					return err
				}
				// Wazuh is busy: the next agents would fail like this one
				if passing(failed) {
					return failed
				}
				continue
			}
			// The kept score leaves out an earlier text's results of the
			// NeoDesk client's policy, as the device's view does
			_, hash := s.placedPolicy(ctx, t.device.ID, t.agentID)
			results := policyResults(&value, hash)
			scoreCurrent(&value, results)
			n, err := s.writeState(ctx, c, run, []stateTarget{t}, map[string]stateObservation{t.agentID: {value: value}}, started.UnixMilli(), false)
			if err != nil {
				return err
			}
			res.Agents += n
			// No scan yet, or the placed policy's results not listed yet:
			// Wazuh may list them after any of the agent's scans
			if n > 0 {
				waiting := len(value.Policies) == 0 || results == PolicyResultsEarlier || results == PolicyResultsNotListed
				if err := s.backOffSCA(ctx, run, t, started.UnixMilli(), waiting); err != nil {
					return err
				}
			}
		}
		return failed
	})
}

// backOffSCA sets when an agent read without a scan is asked again (one
// hour, doubled each time up to a day), or starts the wait at an hour
// again after a scan was seen.
func (s *Service) backOffSCA(ctx context.Context, run *syncRun, t stateTarget, attempted int64, noScan bool) error {
	return s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		if err := run.guard(ctx, tx); err != nil {
			return err
		}
		if !noScan {
			_, err := tx.Exec(ctx, `UPDATE wazuh_agents SET sca_retry_ms = 0 WHERE connection_id = ? AND agent_id = ? AND row_key = ?`,
				run.connID, t.agentID, t.rowKey)
			return err
		}
		var step int64
		err := tx.QueryRow(ctx, `SELECT sca_retry_ms FROM wazuh_agents WHERE connection_id = ? AND agent_id = ? AND row_key = ?
			AND sca_attempt_ms = ?`, run.connID, t.agentID, t.rowKey, attempted).Scan(&step)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		step = min(max(2*step, scaRetry.Milliseconds()), scaRetryMax.Milliseconds())
		_, err = tx.Exec(ctx, `UPDATE wazuh_agents SET sca_retry_ms = ?, sca_due_ms = ? WHERE connection_id = ? AND agent_id = ?
			AND row_key = ? AND sca_attempt_ms = ?`, step, s.o.Now().UnixMilli()+step, run.connID, t.agentID, t.rowKey, attempted)
		return err
	})
}

func (s *Service) retrySCA(ctx context.Context, run *syncRun, t stateTarget, attempted, due int64) error {
	return s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		if err := run.guard(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE wazuh_agents SET sca_due_ms = ? WHERE connection_id = ? AND agent_id = ?
			AND row_key = ? AND sca_attempt_ms = ?`, due, run.connID, t.agentID, t.rowKey, attempted)
		return err
	})
}

func (s *Service) readSCAState(ctx context.Context, c *Connection, a *AgentRow, out *DeviceState, unavailable string) error {
	out.SCAState = unavailable
	if unavailable != "" {
		return nil
	}
	out.SCAState = "awaiting_sync"
	raw, observed, err := s.statePayload(ctx, c, a, SyncSCA)
	if err != nil {
		return err
	}
	if observed > 0 {
		if err := json.Unmarshal([]byte(raw), &out.SCA); err != nil {
			return err
		}
		out.SCAAt, out.SCAState = httpx.MilliTime(observed), "available"
		// The placed policy's results as of this read, and the score
		// without an earlier text's results
		var hash string
		out.SCAPolicyFile, hash = s.placedPolicy(ctx, a.DeviceID, a.AgentID)
		out.SCAPolicyResults = policyResults(out.SCA, hash)
		scoreCurrent(out.SCA, out.SCAPolicyResults)
		if len(out.SCA.Policies) > 0 {
			return nil
		}
		out.SCAState = "no_scan"
	}
	out.SCANextAt, err = s.scaNextRead(ctx, c.ID, a.AgentID, a.RowKey)
	return err
}

// scaNextRead is when the scheduler reads an agent's configuration
// checks again, at the earliest in its next ten-second slot.
func (s *Service) scaNextRead(ctx context.Context, connID, agentID, rowKey string) (httpx.MilliTime, error) {
	var due int64
	err := s.o.DB.QueryRow(ctx, `SELECT `+scaDueSQL+` FROM wazuh_agents a WHERE a.connection_id = ? AND a.agent_id = ? AND a.row_key = ?`,
		connID, agentID, rowKey).Scan(&due)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return httpx.MilliTime(max(due, s.o.Now().Truncate(10*time.Second).Add(10*time.Second).UnixMilli())), nil
}

// resetSCASchedule makes the configuration checks of a connection's
// agents (or of one agent) due now. It goes with every removal of their
// stored results: the schedule lives on the agent's row, and an agent
// whose result is gone must not wait a day for its next read.
func resetSCASchedule(ctx context.Context, q store.Querier, connID, agentID string) error {
	query, args := `UPDATE wazuh_agents SET sca_attempt_ms = 0, sca_due_ms = 0, sca_retry_ms = 0 WHERE connection_id = ?`, []any{connID}
	if agentID != "" {
		query, args = query+` AND agent_id = ?`, append(args, agentID)
	}
	_, err := q.Exec(ctx, query, args...)
	return err
}

// SCAReadResult is what a read of configuration checks on request did:
// the agents read now and the ones still due, which the reader takes in
// the order of their age at its pace, within the connection's request
// budget.
type SCAReadResult struct {
	ConnectionID string `json:"connection_id"`
	Agents       int    `json:"agent_count"`
	Waiting      int    `json:"waiting_agent_count"`
	Requests     int    `json:"request_count"`
	Error        string `json:"error"`
}

// ReadSCANow makes every linked agent's configuration checks due now and
// reads the first of them at once; the scheduler reads the rest in its
// next slots, oldest first, within the connection's request budget. A
// read that can't start (version, switches) answers ErrSyncOff. When the
// scheduler holds this slot and the next, it answers ErrSyncRunning: it
// reads the agents made due itself.
func (s *Service) ReadSCANow(ctx context.Context, connID string) (*SCAReadResult, error) {
	c, err := loadConnection(ctx, s.o.DB, connID)
	if err != nil {
		return nil, err
	}
	if !stateEnabled(c, SyncSCA) || s.showsNothing(ctx, c) {
		return nil, ErrSyncOff
	}
	if err := resetSCASchedule(ctx, s.o.DB, c.ID, ""); err != nil {
		return nil, err
	}
	// What Wazuh answered is in the result and the sync's record. The
	// scheduler may hold this ten-second slot: try once in the next one
	res, err := s.syncSCAState(ctx, c, scaReadNowAgents)
	if errors.Is(err, ErrSyncRunning) {
		now := s.o.Now()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(now.Truncate(10 * time.Second).Add(10*time.Second + 100*time.Millisecond).Sub(now)):
		}
		res, err = s.syncSCAState(ctx, c, scaReadNowAgents)
	}
	if res == nil {
		if err == nil {
			err = ErrSyncOff
		}
		return nil, err
	}
	out := &SCAReadResult{ConnectionID: c.ID, Agents: res.Agents, Requests: res.Requests, Error: res.Error}
	var due int64
	if err := s.o.DB.QueryRow(ctx, `SELECT COUNT(*)`+eligibleStateLinks(s.o.DB, SyncSCA)+` AND `+scaDueSQL+` <= ?`,
		SyncSCA, c.ID, c.InventoryGen, "", s.o.Now().UnixMilli()).Scan(&due); err != nil {
		return nil, err
	}
	out.Waiting = int(due)
	return out, nil
}

func ensureStateSchedule(ctx context.Context, db *store.DB) error {
	for _, col := range []struct{ table, name, def string }{
		{"wazuh_agents", "sca_attempt_ms", "BIGINT NOT NULL DEFAULT 0"},
		{"wazuh_agents", "sca_due_ms", "BIGINT NOT NULL DEFAULT 0"},
		{"wazuh_agents", "sca_retry_ms", "BIGINT NOT NULL DEFAULT 0"},
		{"wazuh_agents", "inventory_attempt_ms", "BIGINT NOT NULL DEFAULT 0"},
		{"wazuh_agents", "inventory_macs", "TEXT NOT NULL DEFAULT '[]'"},
		{"wazuh_syncs", "device_count", "INTEGER NOT NULL DEFAULT 0"},
		{"wazuh_syncs", "error_count", "BIGINT NOT NULL DEFAULT 0"},
		{"wazuh_syncs", "page_size", "INTEGER NOT NULL DEFAULT 0"},
		{"wazuh_syncs", "last_slot_ms", "BIGINT NOT NULL DEFAULT 0"},
		{"wazuh_syncs", "round_started_ms", "BIGINT NOT NULL DEFAULT 0"},
		{"wazuh_syncs", "round_completed_ms", "BIGINT NOT NULL DEFAULT 0"},
		{"wazuh_syncs", "last_error", "TEXT NOT NULL DEFAULT ''"},
		{"wazuh_syncs", "last_error_ms", "BIGINT NOT NULL DEFAULT 0"},
	} {
		if err := store.AddColumn(ctx, db, col.table, col.name, col.def); err != nil {
			return err
		}
	}
	return nil
}
