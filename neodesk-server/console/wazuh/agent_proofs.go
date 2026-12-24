package wazuh

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The two proofs that link an agent to a device without a person (W60,
// W70), worked out by every relink from what NeoDesk recorded and what
// the devices reported:
//
//	registered  NeoDesk registered the agent for that device row, and
//	            Wazuh still has the agent under that id with that
//	            registration time
//	reported    the device's own sealed report names the agent and the
//	            fingerprint of the key in its client.keys, and both are
//	            those of NeoDesk's registration for that device row: the
//	            device holds the key NeoDesk issued for it
//
// A report that names an agent without such a registration proves
// nothing: an administrator of the device controls what it reports. It
// becomes the strongest suggestion ("the device says it runs this
// agent"), which a person confirms. A report that is missing or older
// than ReportFresh ends `reported`.

// deviceReport is what NeoDesk reads of a device's wazuh_agent snapshot.
type deviceReport struct {
	Installed bool   `json:"installed"`
	Managed   bool   `json:"managed"`
	AgentID   string `json:"agent_id"`
	KeyFP     string `json:"key_fp"`
	// State is the agent's own state file: connected, pending, ...
	State string `json:"state"`
	// Policy is the name of the policy file NeoDesk placed ("" none);
	// nil when the report doesn't say, as before the client named it
	Policy *string `json:"policy"`
}

// ReportFresh is how old a device's report may be and still count: the
// client sends one an hour, a device that sleeps keeps its last one.
const ReportFresh = 26 * time.Hour

// deviceReportAt reads a device's last report and when it came; ok is
// false when there is none or it is older than ReportFresh. The snapshot
// table holds only what came in a verified heartbeat.
func (s *Service) deviceReportAt(ctx context.Context, deviceID string) (deviceReport, time.Time, bool) {
	var payload, received string
	if s.o.DB.QueryRow(ctx, `SELECT CAST(payload AS TEXT), CAST(received_at AS TEXT) FROM device_telemetry_snapshots WHERE device_id = ? AND kind = 'wazuh_agent'`,
		deviceID).Scan(&payload, &received) != nil {
		return deviceReport{}, time.Time{}, false
	}
	at, ok := snapshotTime(received)
	if !ok {
		return deviceReport{}, time.Time{}, false
	}
	r, ok := parseReport(payload, received, ReportFresh, s.o.Now())
	return r, at, ok
}

// formerAgent is the id of the agent the device says a NeoDesk server
// manages, when it is none of this server's: the device was on another
// server before, or on this one before its database was set up anew. It goes
// by the key's fingerprint, as agent ids are small numbers that repeat from
// one Wazuh to the next. "" for none. The device decides nothing by it but
// what becomes of its own agent, which its own record has to confirm.
func (s *Service) formerAgent(ctx context.Context, deviceID string) (string, error) {
	r, at, ok := s.deviceReportAt(ctx, deviceID)
	if !ok || !r.Installed || !r.Managed || r.AgentID == "" || r.KeyFP == "" {
		return "", nil
	}
	// A report from before a job took the agent over or away
	var doneMS int64
	if err := s.o.DB.QueryRow(ctx, `SELECT COALESCE(MAX(updated_ms), 0) FROM wazuh_agent_jobs WHERE device_id = ? AND took_over = 1 AND state IN (?, ?)`,
		deviceID, AgentInstalled, AgentRemoved).Scan(&doneMS); err != nil {
		return "", err
	}
	if at.Unix() < doneMS/1000 {
		return "", nil
	}
	var known int
	if err := s.o.DB.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM wazuh_registrations WHERE key_fp = ?) + (SELECT COUNT(*) FROM wazuh_adoptions WHERE key_fp = ?)`,
		r.KeyFP, r.KeyFP).Scan(&known); err != nil {
		return "", err
	}
	if known > 0 {
		return "", nil
	}
	return r.AgentID, nil
}

func parseReport(payload, received string, fresh time.Duration, now time.Time) (deviceReport, bool) {
	var r deviceReport
	if len(payload) > 16<<10 || json.Unmarshal([]byte(payload), &r) != nil {
		return deviceReport{}, false
	}
	if fresh > 0 {
		at, ok := snapshotTime(received)
		if !ok || now.Sub(at) > fresh {
			return deviceReport{}, false
		}
	}
	if !agentIDPattern.MatchString(r.AgentID) || !r.Installed {
		r.AgentID = ""
	}
	if !sha256Hex(r.KeyFP) {
		r.KeyFP = ""
	}
	return r, true
}

func sha256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

// snapshotTime reads the snapshot table's received_at: SQLite's
// "2006-01-02 15:04:05" or a time PostgreSQL gives as text.
func snapshotTime(s string) (time.Time, bool) {
	for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339Nano, "2006-01-02 15:04:05.999999-07", "2006-01-02 15:04:05.999999999Z07:00", "2006-01-02T15:04:05Z"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// registration is NeoDesk's record of an agent it registered.
type registration struct {
	agentID, deviceID, deviceKey, keyFP string
	registeredMS                        int64
}

// freshReports are the fresh reports of the devices a connection sees,
// by device.
func (s *Service) freshReports(ctx context.Context, devices map[string]device) (map[string]deviceReport, error) {
	out := map[string]deviceReport{}
	if len(devices) == 0 {
		return out, nil
	}
	rows, err := s.o.DB.Query(ctx, `SELECT device_id, CAST(payload AS TEXT), CAST(received_at AS TEXT) FROM device_telemetry_snapshots WHERE kind = 'wazuh_agent'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	now := s.o.Now()
	for rows.Next() {
		var id, payload, received string
		if err := rows.Scan(&id, &payload, &received); err != nil {
			return nil, err
		}
		if _, ok := devices[id]; !ok {
			continue
		}
		if r, ok := parseReport(payload, received, ReportFresh, now); ok && r.AgentID != "" {
			out[id] = r
		}
	}
	return out, rows.Err()
}

// applyProofs writes each live agent's registered and reported device
// from NeoDesk's registrations and the devices' fresh reports, each row
// against the revision it read and the connection's generation. It
// answers the reports that prove nothing, by agent: the suggestions.
func (s *Service) applyProofs(ctx context.Context, c *Connection, run *syncRun, devices map[string]device) (map[string][]string, error) {
	regs := map[string]registration{}
	// A registration waiting for its removal proves nothing (W74)
	rows, err := s.o.DB.Query(ctx, `SELECT r.agent_id, r.registered_ms, r.device_id, r.device_key, r.key_fp FROM wazuh_registrations r
		WHERE r.connection_id = ? AND NOT EXISTS (SELECT 1 FROM wazuh_removals m
			WHERE m.connection_id = r.connection_id AND m.agent_id = r.agent_id AND m.registered_ms = r.registered_ms)`, c.ID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var r registration
		if err := rows.Scan(&r.agentID, &r.registeredMS, &r.deviceID, &r.deviceKey, &r.keyFP); err != nil {
			rows.Close()
			return nil, err
		}
		regs[r.agentID] = r
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	reports, err := s.freshReports(ctx, devices)
	if err != nil {
		return nil, err
	}
	byAgent := map[string][]string{}
	for id, r := range reports {
		byAgent[r.AgentID] = append(byAgent[r.AgentID], id)
	}
	agents, err := loadAgents(ctx, s.o.DB, `connection_id = ? AND gone_ms = 0`, c.ID)
	if err != nil {
		return nil, err
	}
	unproven := map[string][]string{}
	for _, a := range agents {
		wantReg, wantRep := "", ""
		reg, ok := regs[a.AgentID]
		ok = ok && a.RegisteredMS != 0 && reg.registeredMS == a.RegisteredMS
		if ok {
			if d, seen := devices[reg.deviceID]; seen && d.Key == reg.deviceKey {
				wantReg = reg.deviceID
			} else {
				ok = false
			}
		}
		for _, id := range byAgent[a.AgentID] {
			if ok && id == reg.deviceID && reports[id].KeyFP == reg.keyFP {
				wantRep = id
				continue
			}
			unproven[a.AgentID] = append(unproven[a.AgentID], id)
		}
		if wantReg == a.RegisteredDeviceID && wantRep == a.ReportedDeviceID {
			continue
		}
		err := s.o.DB.InTx(ctx, func(tx *store.Tx) error {
			if err := run.guard(ctx, tx); err != nil {
				return err
			}
			if err := guardGen(ctx, tx, c.ID, c.InventoryGen); err != nil {
				return err
			}
			res, err := tx.Exec(ctx, `UPDATE wazuh_agents SET registered_device_id = ?, reported_device_id = ?, rev = rev + 1
				WHERE connection_id = ? AND agent_id = ? AND row_key = ? AND rev = ?`, wantReg, wantRep, c.ID, a.AgentID, a.RowKey, a.Rev)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return errRaced
			}
			return nil
		})
		if err != nil && !errors.Is(err, errRaced) {
			return nil, err
		}
	}
	return unproven, nil
}

// expireReports ends, before a read, the `reported` proofs whose device
// report is older than ReportFresh (W74): the proof is checked when it is
// read, not only when a sync runs, so a connection whose sync is off
// shows no proof that has run out. A `reported` link becomes
// `registered` where NeoDesk's registration for the same device still
// holds, and else ends. connID "" checks every connection. Each row's
// revision moves on, so a sync that read it before writes nothing.
func (s *Service) expireReports(ctx context.Context, connID string) {
	cutoff := s.o.Now().Add(-ReportFresh).UTC()
	var at any = cutoff.Format("2006-01-02 15:04:05")
	if s.o.DB.Pick("sqlite", "postgres") == "postgres" {
		at = cutoff
	}
	const keeps = `(registered_device_id <> '' AND registered_device_id = device_id)`
	q := `UPDATE wazuh_agents SET
			device_id = CASE WHEN link_kind = 'reported' AND NOT ` + keeps + ` THEN '' ELSE device_id END,
			org_id = CASE WHEN link_kind = 'reported' AND NOT ` + keeps + `
				THEN (SELECT c.org_id FROM wazuh_connections c WHERE c.id = wazuh_agents.connection_id) ELSE org_id END,
			linked_ms = CASE WHEN link_kind = 'reported' AND NOT ` + keeps + ` THEN 0 ELSE linked_ms END,
			linked_by = CASE WHEN link_kind = 'reported' AND NOT ` + keeps + ` THEN '' ELSE linked_by END,
			link_kind = CASE WHEN link_kind = 'reported' AND ` + keeps + ` THEN 'registered' WHEN link_kind = 'reported' THEN '' ELSE link_kind END,
			reported_device_id = '', rev = rev + 1
		WHERE reported_device_id <> '' AND NOT EXISTS (SELECT 1 FROM device_telemetry_snapshots t
			WHERE t.device_id = wazuh_agents.reported_device_id AND t.kind = 'wazuh_agent' AND t.received_at >= ?)`
	args := []any{at}
	if connID != "" {
		q += ` AND connection_id = ?`
		args = append(args, connID)
	}
	_, _ = s.o.DB.Exec(ctx, q, args...)
}
