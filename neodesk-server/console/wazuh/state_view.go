package wazuh

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

type StateSyncView struct {
	State             string          `json:"state"`
	LastCompleteRound httpx.MilliTime `json:"last_complete_round_at"`
	StateAgentCount   int             `json:"state_agent_count"`
	WaitingAgentCount int             `json:"waiting_agent_count"`
	LastError         string          `json:"last_error"`
	LastErrorAt       httpx.MilliTime `json:"last_error_at"`
	PageAgentCount    int             `json:"page_agent_count,omitempty"`
	LastRun           httpx.MilliTime `json:"last_run_at"`
	LastRunDurationMS int64           `json:"last_run_duration_ms"`
	LastRunAgents     int             `json:"last_run_agent_count"`
	LastRunRequests   int             `json:"last_run_request_count"`
	Running           bool            `json:"running"`
	// Configuration checks only: the agents whose last read found no scan
	// in Wazuh, and when the next of them, or of the agents still
	// waiting, is read.
	NoScanAgentCount int             `json:"no_scan_agent_count,omitempty"`
	NextReadAt       httpx.MilliTime `json:"next_read_at,omitempty"`
}

func (s *Service) StateSyncs(ctx context.Context, c *Connection) (map[string]StateSyncView, error) {
	out := make(map[string]StateSyncView, 3)
	cl := newestClient()
	v := s.stateVersion(ctx, c, cl)
	db := s.o.DB
	for _, kind := range []string{SyncVulnerabilities, SyncSCA, SyncInventory} {
		var view StateSyncView
		var currentError, token string
		var until int64
		var pageSize int
		err := db.QueryRow(ctx, `SELECT last_run_ms, duration_ms, device_count, requests, error, claim_token, claim_until_ms,
			round_completed_ms, last_error, last_error_ms, page_size FROM wazuh_syncs WHERE connection_id = ? AND kind = ?`,
			c.ID, kind).Scan(&view.LastRun, &view.LastRunDurationMS, &view.LastRunAgents, &view.LastRunRequests,
			&currentError, &token, &until, &view.LastCompleteRound, &view.LastError, &view.LastErrorAt, &pageSize)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		view.Running = token != "" && until > s.o.Now().UnixMilli()
		if size := map[string]int{SyncVulnerabilities: stateBatchSize, SyncInventory: inventoryBatchSize}[kind]; pageSize > 0 && pageSize < size {
			view.PageAgentCount = pageSize
		}
		view.State = stateAvailability(c, cl, v, kind)
		if view.State == "" {
			err := db.QueryRow(ctx, `SELECT COUNT(CASE WHEN s.observed_ms > 0 THEN 1 END),
				COUNT(CASE WHEN COALESCE(s.observed_ms, 0) = 0 THEN 1 END)`+eligibleStateLinks(db, kind),
				kind, c.ID, c.InventoryGen, stateExcludedAgent(cl, kind)).Scan(&view.StateAgentCount, &view.WaitingAgentCount)
			// A console without the signal server's peers table has no linked devices.
			if err != nil && !strings.Contains(err.Error(), db.Pick("no such table: peers", `relation "peers" does not exist`)) {
				return nil, err
			}
			if kind == SyncSCA {
				if err := s.scaWaiting(ctx, c, &view); err != nil {
					return nil, err
				}
			}
			switch {
			case view.StateAgentCount > 0 || view.LastCompleteRound != 0:
				view.State = "available"
			case currentError == errStateIndexMissing.Error():
				view.State = "index_missing"
			case currentError != "":
				view.State = "error"
			default:
				view.State = "awaiting_sync"
			}
		}
		out[kind] = view
	}
	return out, nil
}

// scaNoScanSQL is a stored result of configuration checks without a scan.
const scaNoScanSQL = `s.observed_ms > 0 AND s.payload LIKE '%"policies":[]%'`

// scaWaiting counts the agents without a scan result and finds the next
// read of them or of the agents still waiting for a first read.
func (s *Service) scaWaiting(ctx context.Context, c *Connection, view *StateSyncView) error {
	db := s.o.DB
	var next sql.NullInt64
	err := db.QueryRow(ctx, `SELECT COUNT(CASE WHEN `+scaNoScanSQL+` THEN 1 END),
		MIN(CASE WHEN COALESCE(s.observed_ms, 0) = 0 OR (`+scaNoScanSQL+`) THEN `+scaDueSQL+` END)`+eligibleStateLinks(db, SyncSCA),
		SyncSCA, c.ID, c.InventoryGen, "").Scan(&view.NoScanAgentCount, &next)
	if err != nil {
		if strings.Contains(err.Error(), db.Pick("no such table: peers", `relation "peers" does not exist`)) {
			return nil
		}
		return err
	}
	if next.Valid {
		view.NextReadAt = httpx.MilliTime(max(next.Int64, s.o.Now().Truncate(10*time.Second).Add(10*time.Second).UnixMilli()))
	}
	return nil
}

// A round tracks the links eligible when it starts. New links join the
// next round, and links that leave the connection cannot hold it open.
func eligibleStateLinks(db *store.DB, kind string) string {
	where := ` FROM wazuh_agents a JOIN peers p ON p.id = a.device_id
		JOIN wazuh_connections c ON c.id = a.connection_id
		LEFT JOIN wazuh_device_state s ON ` + stateLinks + ` AND s.kind = ?
		WHERE c.id = ? AND c.inventory_gen = ? AND a.agent_id <> ? AND a.registered_ms > 0
		AND a.gone_ms = 0 AND a.missed = 0 AND ` + peersAlive(db) + stateScope()
	if kind == SyncInventory {
		where += " AND a.name <> ''"
	}
	return where
}

func stateExcludedAgent(cl Client, kind string) string {
	if kind == SyncSCA {
		return ""
	}
	return cl.ManagerAgent()
}

func (s *Service) beginStateRound(ctx context.Context, run *syncRun, exclude string, started int64) error {
	db := s.o.DB
	return db.InTx(ctx, func(tx *store.Tx) error {
		if err := run.guard(ctx, tx); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE wazuh_syncs SET round_started_ms = ?
			WHERE connection_id = ? AND kind = ? AND round_started_ms = 0
			AND EXISTS (SELECT 1`+eligibleStateLinks(db, run.kind)+` AND a.linked_ms <= ?)`,
			started, run.connID, run.kind, run.kind, run.connID, run.gen, exclude, started)
		return err
	})
}

func (s *Service) finishStateRun(ctx context.Context, c *Connection, run *syncRun, exclude string, started, finished int64, res *SyncResult) error {
	db := s.o.DB
	return db.InTx(ctx, func(tx *store.Tx) error {
		if err := run.guard(ctx, tx); err != nil {
			return err
		}
		if res.Requests > 0 || res.Error != "" {
			msg := clip(res.Error, 500)
			_, err := tx.Exec(ctx, `UPDATE wazuh_syncs SET org_id = ?, last_run_ms = ?, duration_ms = ?, requests = ?,
				device_count = ?, error_count = error_count + ?, page_size = CASE WHEN ? > 0 THEN ? ELSE page_size END, error = ?,
				last_error = CASE WHEN ? <> '' THEN ? ELSE last_error END,
				last_error_ms = CASE WHEN ? <> '' THEN ? ELSE last_error_ms END WHERE connection_id = ? AND kind = ?`,
				store.NullIfEmpty(c.OrgID), started, res.DurationMS, res.Requests, res.Agents, store.BoolInt(msg != ""), res.PageSize, res.PageSize, msg,
				msg, msg, msg, finished, run.connID, run.kind)
			if err != nil {
				return err
			}
		}
		var round int64
		if err := tx.QueryRow(ctx, `SELECT round_started_ms FROM wazuh_syncs WHERE connection_id = ? AND kind = ?`,
			run.connID, run.kind).Scan(&round); err != nil || round == 0 {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE wazuh_syncs SET round_completed_ms = ?, round_started_ms = 0, last_ok_ms = ?
			WHERE connection_id = ? AND kind = ?
			AND NOT EXISTS (SELECT 1`+eligibleStateLinks(db, run.kind)+` AND a.linked_ms <= ? AND COALESCE(s.observed_ms, 0) < ?)`,
			finished, finished, run.connID, run.kind, run.kind, run.connID, run.gen, exclude, round, round)
		return err
	})
}

type VulnerableDevice struct {
	DeviceID     string          `json:"device_id"`
	DeviceName   string          `json:"device_name"`
	Worst        *CVE            `json:"worst_cve"`
	ConnectionID string          `json:"connection_id"`
	Critical     int64           `json:"critical"`
	High         int64           `json:"high"`
	ObservedAt   httpx.MilliTime `json:"observed_at"`
}

// MostVulnerable returns the highest counts among devices that allowed
// admits. When a device has multiple feeds its highest-ranked feed wins.
func (s *Service) MostVulnerable(ctx context.Context, limit int, allowed func(string) bool) ([]VulnerableDevice, error) {
	db := s.o.DB
	rows, err := db.Query(ctx, `WITH ranked AS (
		SELECT s.device_id, s.connection_id, s.critical_count, s.high_count, s.observed_ms, s.payload,
 COALESCE(NULLIF(p.display_name, ''), p.hostname, '') AS device_name,
			ROW_NUMBER() OVER (PARTITION BY s.device_id ORDER BY s.critical_count DESC, s.high_count DESC, s.connection_id) AS rank
		FROM wazuh_device_state s JOIN wazuh_agents a ON a.connection_id = s.connection_id AND a.agent_id = s.agent_id
		JOIN wazuh_connections c ON c.id = s.connection_id JOIN peers p ON p.id = s.device_id
		WHERE `+stateLinks+` AND s.kind = ? AND a.gone_ms = 0 AND c.enabled = 1 AND c.sync_agents = 1 AND c.sync_vulnerabilities = 1
			AND (s.critical_count > 0 OR s.high_count > 0) AND `+peersAlive(db)+stateScope()+`)
		SELECT device_id, connection_id, critical_count, high_count, observed_ms, payload, device_name FROM ranked WHERE rank = 1
		ORDER BY critical_count DESC, high_count DESC, device_id`, SyncVulnerabilities)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []VulnerableDevice{}
	for len(out) < limit && rows.Next() {
		var d VulnerableDevice
		var payload string
		if err := rows.Scan(&d.DeviceID, &d.ConnectionID, &d.Critical, &d.High, &d.ObservedAt, &payload, &d.DeviceName); err != nil {
			return nil, err
		}
		if !allowed(d.DeviceID) {
			continue
		}
		var state VulnerabilityState
		if err := json.Unmarshal([]byte(payload), &state); err != nil {
			return nil, err
		}
		d.Worst = state.Worst
		out = append(out, d)
	}
	return out, rows.Err()
}

// VulnerabilitySyncAvailable reports whether an active connection syncs vulnerabilities.
func (s *Service) VulnerabilitySyncAvailable(ctx context.Context) (bool, error) {
	var enabled bool
	err := s.o.DB.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM wazuh_connections c
		WHERE c.enabled = 1 AND c.sync_agents = 1 AND c.sync_vulnerabilities = 1
		AND (c.scope = 'server' OR EXISTS (
			SELECT 1 FROM organizations o WHERE o.id = c.org_id)))`).Scan(&enabled)
	return enabled, err
}
