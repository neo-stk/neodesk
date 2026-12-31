package wazuh

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The agent tables. Times are milliseconds since 1970 (UTC).
//
//	wazuh_agents            the agents of each connection as the last sync
//	                        read them, each with the device it is linked
//	                        to, how it was linked and the organization of
//	                        the row
//	wazuh_link_suggestions  devices that may be an agent's, scored, open
//	                        or rejected by a person
//	wazuh_syncs             per connection and kind of sync: when it last
//	                        ran and succeeded, how long it took, what it
//	                        cost, its error, and the claim of a running one
//
// Every value in wazuh_agents that comes from Wazuh passed a strict
// pattern first (W36): one that didn't is stored empty and counted in
// hidden_count. An agent Wazuh no longer lists is marked gone (gone_ms)
// by a complete sync and removed after AgentGrace; a sync that read only
// part of the list marks nothing.
//
// A row is the agent of one registration: row_key is random per row, so
// a conditional write that read an earlier registration of the same agent
// id never matches the new one, also at the same revision. rev moves on
// with every change of the link or of a proof, the device's lifecycle
// statements included (db package). Indexes: the one linked agent per
// connection and device (unique), the device, the organization, and the
// two proof columns the device's lifecycle searches by.
//
// org_id is written with the row: a connection of an organization writes
// its organization into every row, a connection of the server writes the
// organization of the linked device, NULL while the agent is not linked
// (design rule 7). wazuh_link_suggestions carries the device's.
var agentTables = []struct{ sqlite, postgres string }{
	{`CREATE TABLE IF NOT EXISTS wazuh_agents (
			connection_id TEXT NOT NULL,
			agent_id TEXT NOT NULL,
			org_id TEXT,
			name TEXT NOT NULL DEFAULT '',
			ip TEXT NOT NULL DEFAULT '',
			register_ip TEXT NOT NULL DEFAULT '',
			os_name TEXT NOT NULL DEFAULT '',
			os_platform TEXT NOT NULL DEFAULT '',
			os_version TEXT NOT NULL DEFAULT '',
			os_arch TEXT NOT NULL DEFAULT '',
			version TEXT NOT NULL DEFAULT '',
			version_num INTEGER NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT '',
			last_keepalive_ms INTEGER NOT NULL DEFAULT 0,
			registered_ms INTEGER NOT NULL DEFAULT 0,
			agent_groups TEXT NOT NULL DEFAULT '',
			node TEXT NOT NULL DEFAULT '',
			group_config TEXT NOT NULL DEFAULT '',
			hidden_count INTEGER NOT NULL DEFAULT 0,
			label_device_id TEXT NOT NULL DEFAULT '',
			label_read_ms INTEGER NOT NULL DEFAULT 0,
			registered_device_id TEXT NOT NULL DEFAULT '',
			reported_device_id TEXT NOT NULL DEFAULT '',
			device_id TEXT NOT NULL DEFAULT '',
			link_kind TEXT NOT NULL DEFAULT '',
			linked_ms INTEGER NOT NULL DEFAULT 0,
			linked_by TEXT NOT NULL DEFAULT '',
			refused_proof TEXT NOT NULL DEFAULT '',
			first_seen_ms INTEGER NOT NULL,
			last_seen_ms INTEGER NOT NULL,
			gone_ms INTEGER NOT NULL DEFAULT 0,
			missed INTEGER NOT NULL DEFAULT 0,
			rev INTEGER NOT NULL DEFAULT 1,
			row_key TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (connection_id, agent_id)
		)`,
		`CREATE TABLE IF NOT EXISTS wazuh_agents (
			connection_id TEXT NOT NULL,
			agent_id TEXT NOT NULL,
			org_id TEXT,
			name TEXT NOT NULL DEFAULT '',
			ip TEXT NOT NULL DEFAULT '',
			register_ip TEXT NOT NULL DEFAULT '',
			os_name TEXT NOT NULL DEFAULT '',
			os_platform TEXT NOT NULL DEFAULT '',
			os_version TEXT NOT NULL DEFAULT '',
			os_arch TEXT NOT NULL DEFAULT '',
			version TEXT NOT NULL DEFAULT '',
			version_num BIGINT NOT NULL DEFAULT 0,
			status TEXT NOT NULL DEFAULT '',
			last_keepalive_ms BIGINT NOT NULL DEFAULT 0,
			registered_ms BIGINT NOT NULL DEFAULT 0,
			agent_groups TEXT NOT NULL DEFAULT '',
			node TEXT NOT NULL DEFAULT '',
			group_config TEXT NOT NULL DEFAULT '',
			hidden_count INTEGER NOT NULL DEFAULT 0,
			label_device_id TEXT NOT NULL DEFAULT '',
			label_read_ms BIGINT NOT NULL DEFAULT 0,
			registered_device_id TEXT NOT NULL DEFAULT '',
			reported_device_id TEXT NOT NULL DEFAULT '',
			device_id TEXT NOT NULL DEFAULT '',
			link_kind TEXT NOT NULL DEFAULT '',
			linked_ms BIGINT NOT NULL DEFAULT 0,
			linked_by TEXT NOT NULL DEFAULT '',
			refused_proof TEXT NOT NULL DEFAULT '',
			first_seen_ms BIGINT NOT NULL,
			last_seen_ms BIGINT NOT NULL,
			gone_ms BIGINT NOT NULL DEFAULT 0,
			missed INTEGER NOT NULL DEFAULT 0,
			rev BIGINT NOT NULL DEFAULT 1,
			row_key TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (connection_id, agent_id)
		)`},
	{`CREATE INDEX IF NOT EXISTS idx_wazuh_agents_device ON wazuh_agents(device_id)`,
		`CREATE INDEX IF NOT EXISTS idx_wazuh_agents_device ON wazuh_agents(device_id)`},
	{`CREATE INDEX IF NOT EXISTS idx_wazuh_agents_org ON wazuh_agents(org_id)`,
		`CREATE INDEX IF NOT EXISTS idx_wazuh_agents_org ON wazuh_agents(org_id)`},
	// One linked agent per connection and device
	{`CREATE UNIQUE INDEX IF NOT EXISTS idx_wazuh_agents_one_link ON wazuh_agents(connection_id, device_id) WHERE device_id <> ''`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_wazuh_agents_one_link ON wazuh_agents(connection_id, device_id) WHERE device_id <> ''`},
	// The proofs, which a device's deletion and new id search by
	{`CREATE INDEX IF NOT EXISTS idx_wazuh_agents_registered ON wazuh_agents(registered_device_id) WHERE registered_device_id <> ''`,
		`CREATE INDEX IF NOT EXISTS idx_wazuh_agents_registered ON wazuh_agents(registered_device_id) WHERE registered_device_id <> ''`},
	{`CREATE INDEX IF NOT EXISTS idx_wazuh_agents_reported ON wazuh_agents(reported_device_id) WHERE reported_device_id <> ''`,
		`CREATE INDEX IF NOT EXISTS idx_wazuh_agents_reported ON wazuh_agents(reported_device_id) WHERE reported_device_id <> ''`},
	{`CREATE TABLE IF NOT EXISTS wazuh_link_suggestions (
			connection_id TEXT NOT NULL,
			agent_id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			org_id TEXT,
			score INTEGER NOT NULL DEFAULT 0,
			reasons TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL DEFAULT 'open',
			review_key TEXT NOT NULL DEFAULT '',
			created_ms INTEGER NOT NULL,
			updated_ms INTEGER NOT NULL,
			decided_ms INTEGER NOT NULL DEFAULT 0,
			decided_by TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (connection_id, agent_id, device_id)
		)`,
		`CREATE TABLE IF NOT EXISTS wazuh_link_suggestions (
			connection_id TEXT NOT NULL,
			agent_id TEXT NOT NULL,
			device_id TEXT NOT NULL,
			org_id TEXT,
			score INTEGER NOT NULL DEFAULT 0,
			reasons TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL DEFAULT 'open',
			review_key TEXT NOT NULL DEFAULT '',
			created_ms BIGINT NOT NULL,
			updated_ms BIGINT NOT NULL,
			decided_ms BIGINT NOT NULL DEFAULT 0,
			decided_by TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (connection_id, agent_id, device_id)
		)`},
	{`CREATE INDEX IF NOT EXISTS idx_wazuh_link_suggestions_device ON wazuh_link_suggestions(device_id)`,
		`CREATE INDEX IF NOT EXISTS idx_wazuh_link_suggestions_device ON wazuh_link_suggestions(device_id)`},
	{`CREATE TABLE IF NOT EXISTS wazuh_syncs (
			connection_id TEXT NOT NULL,
			kind TEXT NOT NULL,
			org_id TEXT,
			last_run_ms INTEGER NOT NULL DEFAULT 0,
			last_ok_ms INTEGER NOT NULL DEFAULT 0,
			duration_ms INTEGER NOT NULL DEFAULT 0,
			requests INTEGER NOT NULL DEFAULT 0,
			complete INTEGER NOT NULL DEFAULT 0,
			hidden_count INTEGER NOT NULL DEFAULT 0,
			error TEXT NOT NULL DEFAULT '',
			notes TEXT NOT NULL DEFAULT '',
			capped INTEGER NOT NULL DEFAULT 0,
			claim_token TEXT NOT NULL DEFAULT '',
			claim_until_ms INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (connection_id, kind)
		)`,
		`CREATE TABLE IF NOT EXISTS wazuh_syncs (
			connection_id TEXT NOT NULL,
			kind TEXT NOT NULL,
			org_id TEXT,
			last_run_ms BIGINT NOT NULL DEFAULT 0,
			last_ok_ms BIGINT NOT NULL DEFAULT 0,
			duration_ms BIGINT NOT NULL DEFAULT 0,
			requests INTEGER NOT NULL DEFAULT 0,
			complete INTEGER NOT NULL DEFAULT 0,
			hidden_count INTEGER NOT NULL DEFAULT 0,
			error TEXT NOT NULL DEFAULT '',
			notes TEXT NOT NULL DEFAULT '',
			capped INTEGER NOT NULL DEFAULT 0,
			claim_token TEXT NOT NULL DEFAULT '',
			claim_until_ms BIGINT NOT NULL DEFAULT 0,
			PRIMARY KEY (connection_id, kind)
		)`},
}

// Link kinds: how an agent came to be linked to its device. The first
// two are proofs NeoDesk authenticates and the sync applies by itself;
// the last two are a person's.
const (
	// LinkReported: the device reports this agent as its own (part C3).
	LinkReported = "reported"
	// LinkRegistered: NeoDesk registered the agent for the device (C1).
	LinkRegistered = "registered"
	// LinkConfirmed: a person confirmed a suggestion.
	LinkConfirmed = "confirmed"
	// LinkManual: a person linked the agent to a device.
	LinkManual = "manual"
)

// LinkKinds lists them, proofs first, strongest first.
var LinkKinds = []string{LinkReported, LinkRegistered, LinkConfirmed, LinkManual}

// isProof reports whether a link kind is one the sync proves.
func isProof(kind string) bool {
	return kind == LinkReported || kind == LinkRegistered
}

// Agent states as Wazuh 4.x names them; anything else is stored empty.
var agentStates = map[string]bool{"active": true, "pending": true, "never_connected": true, "disconnected": true}

// AgentStates lists them in the order the console shows them.
var AgentStates = []string{"active", "disconnected", "pending", "never_connected"}

// AgentRow is a row of wazuh_agents.
type AgentRow struct {
	ConnectionID string
	AgentID      string
	OrgID        string
	Name         string
	IP           string
	RegisterIP   string
	OSName       string
	OSPlatform   string
	OSVersion    string
	OSArch       string
	Version      string
	VersionNum   int64
	Status       string
	// LastKeepAliveMS is 0 before the first contact and for the
	// manager's own agent, which never misses one.
	LastKeepAliveMS int64
	RegisteredMS    int64
	Groups          []string
	Node            string
	GroupConfig     string
	HiddenCount     int

	LabelDeviceID      string
	LabelReadMS        int64
	RegisteredDeviceID string
	ReportedDeviceID   string

	DeviceID string
	LinkKind string
	LinkedMS int64
	LinkedBy string
	// RefusedProof is the proof a person unlinked ("label:123"): the sync
	// doesn't apply it again while it stays the same.
	RefusedProof string

	FirstSeenMS int64
	LastSeenMS  int64
	GoneMS      int64
	// Missed counts the complete syncs in a row that didn't list the
	// agent: at two it is gone.
	Missed int
	// Rev grows with every change of the link or a proof: a write of the
	// link names the revision it read, so a person's change and the
	// sync's never overwrite each other.
	Rev int64
	// RowKey is random per row: the identity of this registration.
	RowKey        string
	InventoryMACs []string
}

const agentColumns = `connection_id, agent_id, org_id, name, ip, register_ip, os_name, os_platform, os_version, os_arch, version,
	version_num, status, last_keepalive_ms, registered_ms, agent_groups, node, group_config, hidden_count, label_device_id, label_read_ms,
	registered_device_id, reported_device_id, device_id, link_kind, linked_ms, linked_by, refused_proof, first_seen_ms, last_seen_ms,
	gone_ms, missed, rev, row_key`

func scanAgent(row scanner) (*AgentRow, error) {
	var a AgentRow
	var org sql.NullString
	var groups, macs string
	err := row.Scan(&a.ConnectionID, &a.AgentID, &org, &a.Name, &a.IP, &a.RegisterIP, &a.OSName, &a.OSPlatform, &a.OSVersion,
		&a.OSArch, &a.Version, &a.VersionNum, &a.Status, &a.LastKeepAliveMS, &a.RegisteredMS, &groups, &a.Node, &a.GroupConfig,
		&a.HiddenCount, &a.LabelDeviceID, &a.LabelReadMS, &a.RegisteredDeviceID, &a.ReportedDeviceID, &a.DeviceID, &a.LinkKind,
		&a.LinkedMS, &a.LinkedBy, &a.RefusedProof, &a.FirstSeenMS, &a.LastSeenMS, &a.GoneMS, &a.Missed, &a.Rev, &a.RowKey, &macs)
	if err != nil {
		return nil, err
	}
	a.OrgID = org.String
	a.Groups = splitGroups(groups)
	_ = json.Unmarshal([]byte(macs), &a.InventoryMACs)
	return &a, nil
}

func splitGroups(s string) []string {
	if s == "" {
		return []string{}
	}
	return strings.Split(s, ",")
}

// ErrAgentNotFound is the answer for an agent the connection doesn't
// have.
var ErrAgentNotFound = errors.New("wazuh: agent not found")

func loadAgent(ctx context.Context, q store.Querier, connID, agentID string) (*AgentRow, error) {
	a, err := scanAgent(q.QueryRow(ctx, `SELECT `+agentColumns+`, inventory_macs FROM wazuh_agents WHERE connection_id = ? AND agent_id = ?`, connID, agentID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrAgentNotFound
	}
	return a, err
}

func loadAgents(ctx context.Context, q store.Querier, where string, args ...any) ([]*AgentRow, error) {
	rows, err := q.Query(ctx, `SELECT `+agentColumns+`, inventory_macs FROM wazuh_agents WHERE `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*AgentRow{}
	for rows.Next() {
		a, err := scanAgent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func insertAgent(ctx context.Context, q store.Querier, a *AgentRow) error {
	key, err := newToken()
	if err != nil {
		return err
	}
	a.RowKey, a.Rev = key, 1
	_, err = q.Exec(ctx, `INSERT INTO wazuh_agents (`+agentColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 1, ?)`,
		a.ConnectionID, a.AgentID, nullable(a.OrgID), a.Name, a.IP, a.RegisterIP, a.OSName, a.OSPlatform, a.OSVersion, a.OSArch,
		a.Version, a.VersionNum, a.Status, a.LastKeepAliveMS, a.RegisteredMS, strings.Join(a.Groups, ","), a.Node, a.GroupConfig,
		a.HiddenCount, a.LabelDeviceID, a.LabelReadMS, a.RegisteredDeviceID, a.ReportedDeviceID, a.DeviceID, a.LinkKind, a.LinkedMS,
		a.LinkedBy, a.RefusedProof, a.FirstSeenMS, a.LastSeenMS, a.GoneMS, key)
	return err
}

// updateSeen writes what a sync read of an agent: its fields from Wazuh,
// that it was seen now, and that it is not gone.
func updateSeen(ctx context.Context, q store.Querier, a *AgentRow) error {
	// The agent's first contact: an agent that never connected had no
	// scan, and one may come now. Its configuration checks are read again
	// at once and the wait without a scan starts at an hour again
	_, err := q.Exec(ctx, `UPDATE wazuh_agents SET
		sca_attempt_ms = CASE WHEN last_keepalive_ms = 0 AND CAST(? AS BIGINT) > 0 AND sca_retry_ms > 0 THEN 0 ELSE sca_attempt_ms END,
		sca_due_ms = CASE WHEN last_keepalive_ms = 0 AND CAST(? AS BIGINT) > 0 AND sca_retry_ms > 0 THEN 0 ELSE sca_due_ms END,
		sca_retry_ms = CASE WHEN last_keepalive_ms = 0 AND CAST(? AS BIGINT) > 0 THEN 0 ELSE sca_retry_ms END,
		name = ?, ip = ?, register_ip = ?, os_name = ?, os_platform = ?, os_version = ?,
		os_arch = ?, version = ?, version_num = ?, status = ?, last_keepalive_ms = ?, registered_ms = ?, agent_groups = ?, node = ?,
		group_config = ?, hidden_count = ?, last_seen_ms = ?, gone_ms = 0, missed = 0 WHERE connection_id = ? AND agent_id = ?`,
		a.LastKeepAliveMS, a.LastKeepAliveMS, a.LastKeepAliveMS, a.Name, a.IP, a.RegisterIP, a.OSName, a.OSPlatform, a.OSVersion, a.OSArch, a.Version, a.VersionNum, a.Status,
		a.LastKeepAliveMS, a.RegisteredMS, strings.Join(a.Groups, ","), a.Node, a.GroupConfig, a.HiddenCount, a.LastSeenMS,
		a.ConnectionID, a.AgentID)
	return err
}

// sameFromWazuh reports whether two rows hold the same values from Wazuh.
func sameFromWazuh(a, b *AgentRow) bool {
	return a.Name == b.Name && a.IP == b.IP && a.RegisterIP == b.RegisterIP && a.OSName == b.OSName && a.OSPlatform == b.OSPlatform &&
		a.OSVersion == b.OSVersion && a.OSArch == b.OSArch && a.Version == b.Version && a.VersionNum == b.VersionNum &&
		a.Status == b.Status && a.LastKeepAliveMS == b.LastKeepAliveMS && a.RegisteredMS == b.RegisteredMS &&
		strings.Join(a.Groups, ",") == strings.Join(b.Groups, ",") && a.Node == b.Node && a.GroupConfig == b.GroupConfig &&
		a.HiddenCount == b.HiddenCount
}

// touchSeen marks agents whose values didn't change as seen now, a
// statement per 500 ids instead of a write per agent.
func touchSeen(ctx context.Context, q store.Querier, connID string, ids []string, now int64) error {
	for len(ids) > 0 {
		n := min(len(ids), 500)
		args := []any{now, connID}
		for _, id := range ids[:n] {
			args = append(args, id)
		}
		if _, err := q.Exec(ctx, `UPDATE wazuh_agents SET last_seen_ms = ?, missed = 0 WHERE connection_id = ? AND agent_id IN (`+
			strings.TrimSuffix(strings.Repeat("?,", n), ",")+`)`, args...); err != nil {
			return err
		}
		ids = ids[n:]
	}
	return nil
}

// errRaced is a conditional write that found the row changed since it
// was read.
var errRaced = errors.New("wazuh: the agent changed meanwhile")

// writeLink writes an agent's link and the organization of its row when
// the row is still at a.Rev, and moves the revision on; errRaced when it
// isn't.
func writeLink(ctx context.Context, q store.Querier, a *AgentRow) error {
	// A link that moves to another device, or comes back after it ended
	// (the signal server's database ends links when a device is deleted or
	// changes organization, and leaves this schedule alone), starts the
	// configuration checks' schedule again: the next read is due now
	res, err := q.Exec(ctx, `UPDATE wazuh_agents SET
		sca_attempt_ms = CASE WHEN device_id <> ? THEN 0 ELSE sca_attempt_ms END,
		sca_due_ms = CASE WHEN device_id <> ? THEN 0 ELSE sca_due_ms END,
		sca_retry_ms = CASE WHEN device_id <> ? THEN 0 ELSE sca_retry_ms END,
		device_id = ?, link_kind = ?, linked_ms = ?, linked_by = ?, refused_proof = ?,
		org_id = ?, rev = rev + 1 WHERE connection_id = ? AND agent_id = ? AND row_key = ? AND rev = ?`,
		a.DeviceID, a.DeviceID, a.DeviceID, a.DeviceID, a.LinkKind, a.LinkedMS, a.LinkedBy, a.RefusedProof, nullable(a.OrgID), a.ConnectionID, a.AgentID, a.RowKey, a.Rev)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errRaced
	}
	a.Rev++
	return nil
}

// ensureAgents creates the agent tables when they are missing.
func ensureAgents(ctx context.Context, db *store.DB) error {
	for _, t := range agentTables {
		if _, err := db.Exec(ctx, db.Pick(t.sqlite, t.postgres)); err != nil {
			return fmt.Errorf("wazuh: %w", err)
		}
	}
	const table = "wazuh_link_suggestions"
	if err := ensureColumn(ctx, db, table, "review_key", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	_, err := db.Exec(ctx, db.Pick(
		`UPDATE wazuh_link_suggestions SET review_key = lower(hex(randomblob(16))) WHERE review_key = '' AND state = 'open'`,
		`UPDATE wazuh_link_suggestions SET review_key = md5(random()::text || clock_timestamp()::text) WHERE review_key = '' AND state = 'open'`))
	return db.SkipDamaged(table, err)
}

// forgetAgents removes what was read of a connection's agents, their
// links and suggestions, and the record of its syncs: when the connection
// points at another manager or another group.
func forgetAgents(ctx context.Context, q store.Querier, connID string) error {
	// What was registered with the old manager can't be removed or
	// proven through the new one: the registrations go with the rest,
	// and the removals noted for it stay, for the admin's list (the
	// worker never deletes on another generation)
	if _, err := q.Exec(ctx, `UPDATE wazuh_removals SET manual = 1 WHERE connection_id = ?`, connID); err != nil {
		return err
	}
	for _, t := range []string{"wazuh_link_suggestions", "wazuh_agents", "wazuh_syncs", "wazuh_registrations"} {
		if _, err := q.Exec(ctx, `DELETE FROM `+t+` WHERE connection_id = ?`, connID); err != nil {
			return err
		}
	}
	return nil
}

// forgetConnectionRows removes what NeoDesk keeps of a connection's
// agents: called in the transaction that deletes the connection, so a
// failed statement keeps the connection and all of its rows.
func forgetConnectionRows(ctx context.Context, q store.Querier, connID string) error {
	for _, t := range ConnectionTables {
		if _, err := q.Exec(ctx, `DELETE FROM `+t+` WHERE connection_id = ?`, connID); err != nil {
			return err
		}
	}
	return nil
}

// deleteConnection deletes a connection and the rows it owns in one
// transaction, when the statement (a DELETE of the connection with its
// conditions) still finds it; ErrChanged when it doesn't.
func deleteConnection(ctx context.Context, db *store.DB, connID, stmt string, args ...any) error {
	return db.InTx(ctx, func(tx *store.Tx) error {
		if err := affected(tx.Exec(ctx, stmt, args...)); err != nil {
			return err
		}
		return forgetConnectionRows(ctx, tx, connID)
	})
}

// ConnectionTables are the tables whose rows a connection owns: deleting
// the connection, or the organization of one, deletes them by statement,
// not by a foreign key's cascade that a later table could lack. A test
// lists the tables with a connection_id column from the schema and fails
// for one missing here.
var ConnectionTables = []string{"wazuh_agents", "wazuh_link_suggestions", "wazuh_syncs", "wazuh_enrolments", "wazuh_agent_jobs",
	"wazuh_registrations", "wazuh_removals", "wazuh_rollouts", "wazuh_rollout_devices", "wazuh_upgrades", "wazuh_adoptions",
	"wazuh_device_state", "wazuh_alerts", "wazuh_alert_keys", "wazuh_cursors"}
