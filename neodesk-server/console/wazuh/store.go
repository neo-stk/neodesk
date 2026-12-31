package wazuh

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The table. Times are milliseconds since 1970 (UTC).
//
//	wazuh_connections  the Wazuh servers NeoDesk is connected to: scope,
//	                   addresses, users with their sealed passwords, CA
//	                   certificates, what is kept in sync, the request
//	                   budget, what the last test found, and the objects
//	                   the setup made in Wazuh for the connection
//
// A connection of the server has no organization, one of an organization
// names it; a CHECK holds that on both databases. The organizations table
// belongs to the signal server's schema, which a console can start
// without, so there is no foreign key: a connection whose organization is
// missing refuses every use, and Service.PruneOrganizations deletes it
// after the organization was missing for a day without a break
// (org_missing_since_ms). revision grows with every change, so a write
// that read an older row changes nothing.
//
// A setup or a removal claims the row with a token of its own until a
// time of the database's clock (setup_claim_token, setup_claim_until_ms);
// its saves check the token, other changes wait for the claim to end. A
// password the setup is about to give a user is saved first as pending
// (api_password_pending, indexer_password_pending) and promoted once
// Wazuh took it.
//
// pack_base is the rule id the content pack starts at on this Wazuh, a
// setting; pack_state, pack_run and pack_snapshot are the content pack
// installer's (packstate.go), and wazuh_pack_lease holds its one run at a
// time per installation.
var tables = []struct{ sqlite, postgres string }{
	{`CREATE TABLE IF NOT EXISTS wazuh_connections (
			id TEXT PRIMARY KEY,
			scope TEXT NOT NULL DEFAULT 'server',
			org_id TEXT,
			name TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			api_url TEXT NOT NULL,
			api_user TEXT NOT NULL DEFAULT '',
			api_password_sealed TEXT NOT NULL DEFAULT '',
			indexer_url TEXT NOT NULL DEFAULT '',
			indexer_user TEXT NOT NULL DEFAULT '',
			indexer_password_sealed TEXT NOT NULL DEFAULT '',
			ca_certs TEXT NOT NULL DEFAULT '',
			dashboard_url TEXT NOT NULL DEFAULT '',
			min_level INTEGER NOT NULL DEFAULT 7,
			sync_agents INTEGER NOT NULL DEFAULT 0,
			sync_alerts INTEGER NOT NULL DEFAULT 0,
			sync_vulnerabilities INTEGER NOT NULL DEFAULT 1,
			sync_sca INTEGER NOT NULL DEFAULT 1,
			sync_inventory INTEGER NOT NULL DEFAULT 1,
			request_budget INTEGER NOT NULL DEFAULT 30,
			version TEXT NOT NULL DEFAULT '',
			cluster_name TEXT NOT NULL DEFAULT '',
			detected_ms INTEGER NOT NULL DEFAULT 0,
			last_test_ms INTEGER NOT NULL DEFAULT 0,
			last_test_ok INTEGER NOT NULL DEFAULT 0,
			last_test TEXT NOT NULL DEFAULT '',
			setup_suffix TEXT NOT NULL DEFAULT '',
			setup_objects TEXT NOT NULL DEFAULT '',
			api_password_pending TEXT NOT NULL DEFAULT '',
			indexer_password_pending TEXT NOT NULL DEFAULT '',
			setup_claim_token TEXT NOT NULL DEFAULT '',
			setup_claim_until_ms INTEGER NOT NULL DEFAULT 0,
			org_missing_since_ms INTEGER NOT NULL DEFAULT 0,
			pack_base INTEGER NOT NULL DEFAULT 117000,
			pack_state TEXT NOT NULL DEFAULT '',
			pack_run TEXT NOT NULL DEFAULT '',
			pack_snapshot TEXT NOT NULL DEFAULT '',
			pack_audit TEXT NOT NULL DEFAULT '',
			revision INTEGER NOT NULL DEFAULT 1,
			created_by TEXT NOT NULL DEFAULT '',
			created_ms INTEGER NOT NULL,
			updated_ms INTEGER NOT NULL,
			CHECK ((scope = 'server' AND org_id IS NULL) OR (scope = 'organization' AND org_id IS NOT NULL AND org_id <> ''))
		)`,
		`CREATE TABLE IF NOT EXISTS wazuh_connections (
			id TEXT PRIMARY KEY,
			scope TEXT NOT NULL DEFAULT 'server',
			org_id TEXT,
			name TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1,
			api_url TEXT NOT NULL,
			api_user TEXT NOT NULL DEFAULT '',
			api_password_sealed TEXT NOT NULL DEFAULT '',
			indexer_url TEXT NOT NULL DEFAULT '',
			indexer_user TEXT NOT NULL DEFAULT '',
			indexer_password_sealed TEXT NOT NULL DEFAULT '',
			ca_certs TEXT NOT NULL DEFAULT '',
			dashboard_url TEXT NOT NULL DEFAULT '',
			min_level INTEGER NOT NULL DEFAULT 7,
			sync_agents INTEGER NOT NULL DEFAULT 0,
			sync_alerts INTEGER NOT NULL DEFAULT 0,
			sync_vulnerabilities INTEGER NOT NULL DEFAULT 1,
			sync_sca INTEGER NOT NULL DEFAULT 1,
			sync_inventory INTEGER NOT NULL DEFAULT 1,
			request_budget INTEGER NOT NULL DEFAULT 30,
			version TEXT NOT NULL DEFAULT '',
			cluster_name TEXT NOT NULL DEFAULT '',
			detected_ms BIGINT NOT NULL DEFAULT 0,
			last_test_ms BIGINT NOT NULL DEFAULT 0,
			last_test_ok INTEGER NOT NULL DEFAULT 0,
			last_test TEXT NOT NULL DEFAULT '',
			setup_suffix TEXT NOT NULL DEFAULT '',
			setup_objects TEXT NOT NULL DEFAULT '',
			api_password_pending TEXT NOT NULL DEFAULT '',
			indexer_password_pending TEXT NOT NULL DEFAULT '',
			setup_claim_token TEXT NOT NULL DEFAULT '',
			setup_claim_until_ms BIGINT NOT NULL DEFAULT 0,
			org_missing_since_ms BIGINT NOT NULL DEFAULT 0,
			pack_base INTEGER NOT NULL DEFAULT 117000,
			pack_state TEXT NOT NULL DEFAULT '',
			pack_run TEXT NOT NULL DEFAULT '',
			pack_snapshot TEXT NOT NULL DEFAULT '',
			pack_audit TEXT NOT NULL DEFAULT '',
			revision BIGINT NOT NULL DEFAULT 1,
			created_by TEXT NOT NULL DEFAULT '',
			created_ms BIGINT NOT NULL,
			updated_ms BIGINT NOT NULL,
			CHECK ((scope = 'server' AND org_id IS NULL) OR (scope = 'organization' AND org_id IS NOT NULL AND org_id <> ''))
		)`},
	{`CREATE INDEX IF NOT EXISTS idx_wazuh_connections_org ON wazuh_connections(org_id)`,
		`CREATE INDEX IF NOT EXISTS idx_wazuh_connections_org ON wazuh_connections(org_id)`},
	// One run of the content pack installer at a time per installation:
	// the one row of this table, taken with a token until a time
	{`CREATE TABLE IF NOT EXISTS wazuh_pack_lease (
			name TEXT PRIMARY KEY,
			token TEXT NOT NULL DEFAULT '',
			connection_id TEXT NOT NULL DEFAULT '',
			until_ms INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS wazuh_pack_lease (
			name TEXT PRIMARY KEY,
			token TEXT NOT NULL DEFAULT '',
			connection_id TEXT NOT NULL DEFAULT '',
			until_ms BIGINT NOT NULL DEFAULT 0
		)`},
}

// addedColumns came after the table was first made: Ensure adds them to
// a table from before.
var addedColumns = []struct{ name, definition string }{
	{"pack_base", "INTEGER NOT NULL DEFAULT 117000"},
	{"pack_state", "TEXT NOT NULL DEFAULT ''"},
	{"pack_run", "TEXT NOT NULL DEFAULT ''"},
	{"pack_snapshot", "TEXT NOT NULL DEFAULT ''"},
	{"pack_audit", "TEXT NOT NULL DEFAULT ''"},
	// The group whose agents the agent sync reads, and the generation of
	// what it read (syncRun)
	{"agent_group", "TEXT NOT NULL DEFAULT ''"},
	{"inventory_gen", "BIGINT NOT NULL DEFAULT 1"},
	{"state_manager", "TEXT NOT NULL DEFAULT ''"},
	// Devices whose agent NeoDesk registered through the connection write
	// the device audit file (api/device_audit_options.go)
	{"audit_file", "INTEGER NOT NULL DEFAULT 0"},
	// The configuration-check policy for the NeoDesk client the agent job
	// places (sca_policy.go), and the client version it asks for
	{"sca_policy", "INTEGER NOT NULL DEFAULT 0"},
	{"client_min_version", "TEXT NOT NULL DEFAULT ''"},
	// An organization's connection that reads the whole manager, and what
	// the manager said of itself (shared.go)
	{"whole_manager", "INTEGER NOT NULL DEFAULT 0"},
	{"manager_host", "TEXT NOT NULL DEFAULT ''"},
	{"api_cert_sha256", "TEXT NOT NULL DEFAULT ''"},
	// When the connection last signed in under its own login (a test or
	// an agent sync); 0 until then and after its address or login changed
	{"proven_ms", "BIGINT NOT NULL DEFAULT 0"},
	// When its indexer login last worked: the connection counts by its
	// indexer address only from then (W98)
	{"indexer_proven_ms", "BIGINT NOT NULL DEFAULT 0"},
}

// Ensure creates the table when it is missing and adds the columns a
// table from before lacks. Running it again changes nothing.
func Ensure(ctx context.Context, db *store.DB) error {
	for _, t := range tables {
		if _, err := db.Exec(ctx, db.Pick(t.sqlite, t.postgres)); err != nil {
			return fmt.Errorf("wazuh: %w", err)
		}
	}
	if err := ensureEventSettings(ctx, db); err != nil {
		return fmt.Errorf("wazuh events: %w", err)
	}
	for _, col := range addedColumns {
		if err := ensureColumn(ctx, db, "wazuh_connections", col.name, col.definition); err != nil {
			return err
		}
	}
	if err := ensureAgents(ctx, db); err != nil {
		return err
	}
	if err := ensureDeviceState(ctx, db); err != nil {
		return err
	}
	if err := ensureStateSchedule(ctx, db); err != nil {
		return err
	}
	if err := ensureAlerts(ctx, db); err != nil {
		return err
	}
	return ensureRollout(ctx, db)
}

// ensureColumn also tolerates another instance adding the column concurrently.
func ensureColumn(ctx context.Context, db *store.DB, table, name, definition string) error {
	n, err := columnCount(ctx, db, table, name)
	if err != nil {
		return fmt.Errorf("wazuh: %w", err)
	}
	if n > 0 {
		return nil
	}
	return addColumn(ctx, db, table, name, definition)
}

func columnCount(ctx context.Context, db *store.DB, table, name string) (int, error) {
	query := db.Pick(
		`SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`,
		`SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = ? AND column_name = ?`)
	var n int
	err := db.QueryRow(ctx, query, table, name).Scan(&n)
	return n, err
}

// addColumn tolerates another instance adding the column concurrently.
func addColumn(ctx context.Context, db *store.DB, table, name, definition string) error {
	if _, err := db.Exec(ctx, "ALTER TABLE "+table+db.Pick(" ADD COLUMN ", " ADD COLUMN IF NOT EXISTS ")+name+" "+definition); err != nil {
		if n, again := columnCount(ctx, db, table, name); again != nil || n == 0 {
			return fmt.Errorf("wazuh: add %s: %w", name, err)
		}
	}
	return nil
}

// Scopes of a connection.
const (
	ScopeServer       = "server"
	ScopeOrganization = "organization"
)

// Connection is a row of wazuh_connections.
type Connection struct {
	eventSettingsJSON string
	loopbackJSON      string

	ID string
	// Scope is ScopeServer or ScopeOrganization; OrgID names the
	// organization of the second. Both are fixed when the connection is
	// made.
	Scope   string
	OrgID   string
	Name    string
	Enabled bool

	APIURL            string
	APIUser           string
	APIPasswordSealed string

	IndexerURL            string
	IndexerUser           string
	IndexerPasswordSealed string

	// CACerts are PEM certificates the API's and the indexer's
	// certificates are checked against; "" is the system's.
	CACerts      string
	DashboardURL string

	// AgentGroup is the Wazuh group whose agents the sync reads; "" all
	// agents. For a connection of an organization on a manager shared by
	// several.
	AgentGroup string
	// AuditFile has the devices whose Wazuh agent NeoDesk registered
	// through this connection write the device audit file, which the
	// agent's NeoDesk block reads; off by default (W75).
	AuditFile bool
	// WholeManager is an organization's connection to a Wazuh that serves
	// only that organization: it reads every agent, its role is the full
	// one, and no other connection may use the manager. Only a
	// server-wide account sets it.
	WholeManager bool
	// ManagerHost and APICertSHA256 are what the manager said of itself
	// at the last test or state read: the host name GET / answered and
	// the fingerprint of its API's certificate (shared.go).
	ManagerHost, APICertSHA256 string
	// ProvenMS is when the connection last signed in to its manager under
	// its own login, 0 before and after its address or login changed: only
	// a proven connection counts for the one-manager rules (shared.go)
	ProvenMS int64
	// IndexerProvenMS is the same for its indexer login: the connection
	// counts by its indexer address only once that login worked there
	IndexerProvenMS int64
	// InventoryGen moves on when the API address or the agent group
	// changes: a sync that started under another generation writes
	// nothing.
	InventoryGen int64
	// SCAPolicy has the agent job place NeoDesk's configuration-check
	// policy for the NeoDesk client (sca_policy.go); off by default (W75,
	// W90). ClientMinVersion is the client version its check asks for,
	// "" for no version check.
	SCAPolicy        bool
	ClientMinVersion string

	// MinLevel is the lowest level of the alerts NeoDesk reads.
	MinLevel int
	Sync     SyncSwitches
	// Budget is how many requests the connection sends a minute.
	Budget int

	// What the last test found
	Version      string
	ClusterName  string
	StateManager string
	DetectedMS   int64
	LastTestMS   int64
	LastTestOK   bool
	LastTest     string

	// SetupSuffix names the objects the setup makes (neodesk-<suffix>),
	// Owned records them. The pending passwords are sealed values a
	// setup was about to give its users.
	SetupSuffix            string
	Owned                  Owned
	APIPasswordPending     string
	IndexerPasswordPending string
	// ClaimToken and ClaimUntilMS are a running setup's claim.
	ClaimToken   string
	ClaimUntilMS int64
	// OrgMissingSinceMS is when the organization was first seen missing,
	// 0 while it exists.
	OrgMissingSinceMS int64
	// PackBase is the rule id the content pack starts at on this Wazuh;
	// Pack is what the manager runs of the pack (pack_state), PackRun the
	// installer's run in work or its last one (pack_run), PackSnapshot
	// the sealed files of before the run in work (pack_snapshot),
	// PackAudit the id of the last run whose audit entry is written
	// (pack_audit).
	PackBase     int
	Pack         PackState
	PackRun      *runRecord
	PackSnapshot string
	PackAudit    string
	Revision     int64

	CreatedBy string
	CreatedMS int64
	UpdatedMS int64

	// Exact stored values for the restart confirmation compare-and-swap.
	packStateJSON, packRunJSON string
}

// SyncSwitches say what NeoDesk keeps in sync with a connection.
type SyncSwitches struct {
	Agents          bool `json:"agents"`
	Alerts          bool `json:"alerts"`
	Vulnerabilities bool `json:"vulnerabilities"`
	SCA             bool `json:"sca"`
	Inventory       bool `json:"inventory"`
}

const columns = `id, scope, org_id, name, enabled, api_url, api_user, api_password_sealed, indexer_url, indexer_user,
	indexer_password_sealed, ca_certs, dashboard_url, min_level, sync_agents, sync_alerts, sync_vulnerabilities, sync_sca,
	sync_inventory, request_budget, version, cluster_name, detected_ms, last_test_ms, last_test_ok, last_test, setup_suffix,
	setup_objects, api_password_pending, indexer_password_pending, setup_claim_token, setup_claim_until_ms, org_missing_since_ms,
	pack_base, pack_state, pack_run, pack_snapshot, pack_audit, revision, created_by, created_ms, updated_ms`

const connectionSelectColumns = columns + `, event_settings, event_loopback, agent_group, inventory_gen, state_manager, audit_file, sca_policy, client_min_version, whole_manager, manager_host, api_cert_sha256, proven_ms, indexer_proven_ms`

type scanner interface{ Scan(dest ...any) error }

func scanConnection(row scanner) (*Connection, error) {
	var c Connection
	var org sql.NullString
	var enabled, agents, alerts, vulns, sca, inventory, ok, auditFile, scaPolicy, whole int
	var owned string
	err := row.Scan(&c.ID, &c.Scope, &org, &c.Name, &enabled, &c.APIURL, &c.APIUser, &c.APIPasswordSealed, &c.IndexerURL,
		&c.IndexerUser, &c.IndexerPasswordSealed, &c.CACerts, &c.DashboardURL, &c.MinLevel, &agents, &alerts, &vulns, &sca,
		&inventory, &c.Budget, &c.Version, &c.ClusterName, &c.DetectedMS, &c.LastTestMS, &ok, &c.LastTest, &c.SetupSuffix,
		&owned, &c.APIPasswordPending, &c.IndexerPasswordPending, &c.ClaimToken, &c.ClaimUntilMS, &c.OrgMissingSinceMS,
		&c.PackBase, &c.packStateJSON, &c.packRunJSON, &c.PackSnapshot, &c.PackAudit, &c.Revision, &c.CreatedBy, &c.CreatedMS, &c.UpdatedMS, &c.eventSettingsJSON, &c.loopbackJSON, &c.AgentGroup, &c.InventoryGen, &c.StateManager, &auditFile, &scaPolicy, &c.ClientMinVersion, &whole, &c.ManagerHost, &c.APICertSHA256, &c.ProvenMS, &c.IndexerProvenMS)
	if err != nil {
		return nil, err
	}
	c.AuditFile = auditFile != 0
	c.OrgID = org.String
	c.SCAPolicy = scaPolicy != 0
	c.Enabled, c.LastTestOK, c.WholeManager = enabled != 0, ok != 0, whole != 0
	c.Sync = SyncSwitches{Agents: agents != 0, Alerts: alerts != 0, Vulnerabilities: vulns != 0, SCA: sca != 0, Inventory: inventory != 0}
	if owned != "" {
		if err := json.Unmarshal([]byte(owned), &c.Owned); err != nil {
			return nil, fmt.Errorf("wazuh: the setup's record of %s can't be read: %w", c.ID, err)
		}
	}
	if c.packRunJSON != "" {
		c.PackRun = &runRecord{}
		if err := json.Unmarshal([]byte(c.packRunJSON), c.PackRun); err != nil {
			return nil, fmt.Errorf("wazuh: the pack installer's run of %s can't be read: %w", c.ID, err)
		}
	}
	if c.packStateJSON != "" {
		if err := json.Unmarshal([]byte(c.packStateJSON), &c.Pack); err != nil {
			return nil, fmt.Errorf("wazuh: the pack installer's record of %s can't be read: %w", c.ID, err)
		}
	}
	return &c, nil
}

// ErrNotFound is the answer for a connection that is not there.
var ErrNotFound = errors.New("wazuh: connection not found")

func loadConnection(ctx context.Context, q store.Querier, id string) (*Connection, error) {
	c, err := scanConnection(q.QueryRow(ctx, `SELECT `+connectionSelectColumns+` FROM wazuh_connections WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return c, err
}

func listConnections(ctx context.Context, q store.Querier) ([]*Connection, error) {
	rows, err := q.Query(ctx, `SELECT `+connectionSelectColumns+` FROM wazuh_connections ORDER BY created_ms, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Connection{}
	for rows.Next() {
		c, err := scanConnection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func ownedJSON(o Owned) string {
	if o.IsEmpty() {
		return ""
	}
	raw, _ := json.Marshal(o)
	return string(raw)
}

func insertConnection(ctx context.Context, q store.Querier, c *Connection) error {
	_, err := q.Exec(ctx, `INSERT INTO wazuh_connections (`+columns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.Scope, store.NullIfEmpty(c.OrgID), c.Name, store.BoolInt(c.Enabled), c.APIURL, c.APIUser, c.APIPasswordSealed, c.IndexerURL,
		c.IndexerUser, c.IndexerPasswordSealed, c.CACerts, c.DashboardURL, c.MinLevel, store.BoolInt(c.Sync.Agents),
		store.BoolInt(c.Sync.Alerts), store.BoolInt(c.Sync.Vulnerabilities), store.BoolInt(c.Sync.SCA), store.BoolInt(c.Sync.Inventory), c.Budget,
		c.Version, c.ClusterName, c.DetectedMS, c.LastTestMS, store.BoolInt(c.LastTestOK), c.LastTest, c.SetupSuffix,
		ownedJSON(c.Owned), c.APIPasswordPending, c.IndexerPasswordPending, c.ClaimToken, c.ClaimUntilMS, c.OrgMissingSinceMS,
		c.PackBase, packJSON(c.Pack), runJSON(c.PackRun), c.PackSnapshot, c.PackAudit, c.Revision, c.CreatedBy, c.CreatedMS, c.UpdatedMS)
	return err
}

func packJSON(p PackState) string {
	if p.IsEmpty() {
		return ""
	}
	raw, _ := json.Marshal(p)
	return string(raw)
}

// ErrChanged is a write to a connection that changed since it was read,
// or that a setup is working on.
var ErrChanged = errors.New("wazuh: the connection changed meanwhile")

func affected(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrChanged
	}
	return nil
}

// dbNow is the database's clock in milliseconds since 1970, for claims:
// instances whose clocks differ still agree when a claim ends.
func dbNow(db *store.DB) string {
	return db.Pick(`CAST((julianday('now') - 2440587.5) * 86400000 AS INTEGER)`,
		`CAST(EXTRACT(EPOCH FROM clock_timestamp()) * 1000 AS BIGINT)`)
}

// unclaimed is the condition of a row no setup holds now.
func unclaimed(db *store.DB) string {
	return `(setup_claim_token = '' OR setup_claim_until_ms < ` + dbNow(db) + `)`
}

// updateSettingsIn writes what people set, when the row is still at
// c.Revision and no setup holds it; it moves the revision on. A change of
// the API address holds only while no run of the content pack left files
// to put back (pack_snapshot): that check is in the write itself, since
// a run can leave its snapshot after the row was read.
// addressChanged asks for it. q is db or a transaction of the caller's.
func updateSettingsIn(ctx context.Context, db *store.DB, q store.Querier, c *Connection, addressChanged bool) error {
	cond := ""
	if addressChanged {
		cond = ` AND pack_snapshot = ''`
	}
	err := affected(q.Exec(ctx, `UPDATE wazuh_connections SET name = ?, enabled = ?, api_url = ?, api_user = ?,
		api_password_sealed = ?, indexer_url = ?, indexer_user = ?, indexer_password_sealed = ?, ca_certs = ?, dashboard_url = ?,
		min_level = ?, sync_agents = ?, sync_alerts = ?, sync_vulnerabilities = ?, sync_sca = ?, sync_inventory = ?,
		request_budget = ?, pack_base = ?, agent_group = ?, audit_file = ?, sca_policy = ?, client_min_version = ?, whole_manager = ?, proven_ms = ?, indexer_proven_ms = ?, manager_host = ?, api_cert_sha256 = ?, updated_ms = ?, revision = revision + 1 WHERE id = ? AND revision = ? AND `+unclaimed(db)+cond,
		c.Name, store.BoolInt(c.Enabled), c.APIURL, c.APIUser, c.APIPasswordSealed, c.IndexerURL, c.IndexerUser,
		c.IndexerPasswordSealed, c.CACerts, c.DashboardURL, c.MinLevel, store.BoolInt(c.Sync.Agents), store.BoolInt(c.Sync.Alerts),
		store.BoolInt(c.Sync.Vulnerabilities), store.BoolInt(c.Sync.SCA), store.BoolInt(c.Sync.Inventory), c.Budget, c.PackBase, c.AgentGroup, store.BoolInt(c.AuditFile), store.BoolInt(c.SCAPolicy), c.ClientMinVersion, store.BoolInt(c.WholeManager), c.ProvenMS, c.IndexerProvenMS, c.ManagerHost, c.APICertSHA256, c.UpdatedMS, c.ID,
		c.Revision))
	if err == nil {
		c.Revision++
	}
	return err
}

// updateFindings writes what a test found, when the row is still at the
// revision the test started from.
func updateFindings(ctx context.Context, q store.Querier, c *Connection) error {
	return affected(q.Exec(ctx, `UPDATE wazuh_connections SET version = ?, cluster_name = ?, detected_ms = ?, last_test_ms = ?,
		last_test_ok = ?, last_test = ?, manager_host = ?, api_cert_sha256 = ?, proven_ms = ?, indexer_proven_ms = ? WHERE id = ? AND revision = ?`,
		c.Version, c.ClusterName, c.DetectedMS, c.LastTestMS, store.BoolInt(c.LastTestOK), c.LastTest, c.ManagerHost, c.APICertSHA256, c.ProvenMS, c.IndexerProvenMS, c.ID, c.Revision))
}

// saveSetup writes what a running setup or removal did: its suffix, its
// objects, the users and their passwords, pending and live. It needs the
// claim's token; it moves the revision on.
func saveSetup(ctx context.Context, q store.Querier, c *Connection, token string, nowMS int64) error {
	err := affected(q.Exec(ctx, `UPDATE wazuh_connections SET api_user = ?, api_password_sealed = ?, indexer_user = ?,
		indexer_password_sealed = ?, api_password_pending = ?, indexer_password_pending = ?, setup_suffix = ?, setup_objects = ?,
		updated_ms = ?, revision = revision + 1 WHERE id = ? AND setup_claim_token = ?`,
		c.APIUser, c.APIPasswordSealed, c.IndexerUser, c.IndexerPasswordSealed, c.APIPasswordPending, c.IndexerPasswordPending,
		c.SetupSuffix, ownedJSON(c.Owned), nowMS, c.ID, token))
	if err == nil {
		c.Revision++
		c.UpdatedMS = nowMS
	}
	return err
}

// claimSetup takes the connection for a setup or a removal, for d by the
// database's clock, with token; ErrChanged when another claim holds, on
// any instance.
func claimSetup(ctx context.Context, db *store.DB, id, token string, d time.Duration) error {
	return affected(db.Exec(ctx, `UPDATE wazuh_connections SET setup_claim_token = ?, setup_claim_until_ms = `+dbNow(db)+` + ?
		WHERE id = ? AND `+unclaimed(db), token, d.Milliseconds(), id))
}

func runJSON(r *runRecord) string {
	if r == nil {
		return ""
	}
	raw, _ := json.Marshal(r)
	return string(raw)
}

// The writes of a pack run. Each holds only while the writer's token is
// the lease's: a run the recovery job took over writes nothing more. None
// moves the connection's revision, so the event target's and the
// loopback's saves against that revision never collide with a run.
const packLeaseName = "pack"

func leaseHeld(db *store.DB) string {
	return `EXISTS (SELECT 1 FROM wazuh_pack_lease WHERE name = '` + packLeaseName + `' AND token = ? AND until_ms >= ` + dbNow(db) + `)`
}

// savePackRun writes a run's progress: pack_run and nothing else. It
// takes a runInWork, which has no end: a progress write can't say that a
// run ended.
func savePackRun(ctx context.Context, db *store.DB, id string, w *runInWork) error {
	raw, _ := json.Marshal(w)
	return affected(db.Exec(ctx, `UPDATE wazuh_connections SET pack_run = ? WHERE id = ? AND `+leaseHeld(db), string(raw), id, w.Lease))
}

// saveSnapshot writes the run's progress and its sealed snapshot in one
// write.
func saveSnapshot(ctx context.Context, db *store.DB, id string, w *runInWork, sealed string) error {
	raw, _ := json.Marshal(w)
	return affected(db.Exec(ctx, `UPDATE wazuh_connections SET pack_run = ?, pack_snapshot = ? WHERE id = ? AND `+leaseHeld(db),
		string(raw), sealed, id, w.Lease))
}

// terminalWrite ends a run: what the manager runs, the run with its end,
// and the snapshot dropped, in one write. The run's audit entry is owed
// from then on until pack_audit names the run.
func terminalWrite(ctx context.Context, db *store.DB, id string, st PackState, w *runInWork, end runEnd) error {
	return affected(db.Exec(ctx, `UPDATE wazuh_connections SET pack_state = ?, pack_run = ?, pack_snapshot = '' WHERE id = ? AND `+leaseHeld(db),
		packJSON(st), runJSON(&runRecord{runInWork: *w, End: &end}), id, w.Lease))
}

// saveAudited records that the audit entry of run is written.
func saveAudited(ctx context.Context, db *store.DB, id, run, lease string) error {
	return affected(db.Exec(ctx, `UPDATE wazuh_connections SET pack_audit = ? WHERE id = ? AND `+leaseHeld(db), run, id, lease))
}

// acquirePackLease takes the installation's pack lease for d with token,
// for a run on a connection: a free lease, or one that ran out more than
// margin ago (a holder that stopped renewing has stopped sending by then,
// see packTiming); false when another holder has it.
func acquirePackLease(ctx context.Context, db *store.DB, token, connection string, d, margin time.Duration) (bool, error) {
	if _, err := db.Exec(ctx, db.Pick(`INSERT OR IGNORE INTO wazuh_pack_lease (name) VALUES (?)`,
		`INSERT INTO wazuh_pack_lease (name) VALUES (?) ON CONFLICT (name) DO NOTHING`), packLeaseName); err != nil {
		return false, err
	}
	err := affected(db.Exec(ctx, `UPDATE wazuh_pack_lease SET token = ?, connection_id = ?, until_ms = `+dbNow(db)+` + ?
		WHERE name = ? AND (token = '' OR until_ms + ? < `+dbNow(db)+`)`, token, connection, d.Milliseconds(), packLeaseName, margin.Milliseconds()))
	if errors.Is(err, ErrChanged) {
		return false, nil
	}
	return err == nil, err
}

// renewPackLease extends the lease while its token holds it.
func renewPackLease(ctx context.Context, db *store.DB, token string, d time.Duration) error {
	return affected(db.Exec(ctx, `UPDATE wazuh_pack_lease SET until_ms = `+dbNow(db)+` + ? WHERE name = ? AND token = ?`,
		d.Milliseconds(), packLeaseName, token))
}

func releasePackLease(ctx context.Context, db *store.DB, token string) {
	_, _ = db.Exec(ctx, `UPDATE wazuh_pack_lease SET token = '', connection_id = '', until_ms = 0 WHERE name = ? AND token = ?`, packLeaseName, token)
}

// claimClean takes the connection for a setup or a deletion, like
// claimSetup, but only while no run of the content pack left files to put
// back on it: the check is in the claim's own write. A run in work holds
// the claim itself.
// ErrPackInWork when that is what stops it.
func claimClean(ctx context.Context, db *store.DB, id, token string, d time.Duration) error {
	err := affected(db.Exec(ctx, `UPDATE wazuh_connections SET setup_claim_token = ?, setup_claim_until_ms = `+dbNow(db)+` + ?
		WHERE id = ? AND `+unclaimed(db)+` AND pack_snapshot = ''`, token, d.Milliseconds(), id))
	if !errors.Is(err, ErrChanged) {
		return err
	}
	if c, lerr := loadConnection(ctx, db, id); lerr == nil && packInWork(c) {
		return ErrPackInWork
	}
	return ErrBusy
}

func releaseSetup(ctx context.Context, q store.Querier, id, token string) {
	_, _ = q.Exec(ctx, `UPDATE wazuh_connections SET setup_claim_token = '', setup_claim_until_ms = 0 WHERE id = ? AND setup_claim_token = ?`, id, token)
}
