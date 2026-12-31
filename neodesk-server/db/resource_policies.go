package db

import (
	"encoding/json"
	"fmt"
)

// Resource control (issue #384). Table resource_policies holds the rules
// for what a device may use, one row per kind of rule (usb, optical,
// monitors, disks, quotas) with its settings as a JSON object. Scope
// "device" rows are one device's own rules (scope_id is its ID) and
// follow an ID change and go with a hard delete; scope "default" rows
// (scope_id "") are the server's default, which a device follows for
// every kind it has no rule of its own for. Scope "report" rows are what
// a device last reported about the rules it follows, one per kind
// (scope_id is its ID); they follow the device like its own rules. So do
// the scope "dlp_report" rows, what a device last reported about the Data
// protection rules (#1464), one per type of rule.

const (
	ResourceScopeDevice    = "device"
	ResourceScopeDefault   = "default"
	ResourceScopeReport    = "report"
	ResourceScopeDLPReport = "dlp_report"
)

// ResourcePolicy is one kind of rule of a device or of the default.
type ResourcePolicy struct {
	Scope   string `json:"scope"`
	ScopeID string `json:"scope_id"`
	Kind    string `json:"kind"`
	// Settings is the rule as a JSON object
	Settings  string `json:"settings"`
	UpdatedAt string `json:"updated_at"`
	UpdatedBy string `json:"updated_by"`
}

const resourcePolicyColumns = `scope, scope_id, kind, settings, updated_at, updated_by`

type resourcePolicyRows interface {
	Scan(dest ...any) error
	Next() bool
	Err() error
}

func scanResourcePolicies(rows resourcePolicyRows) ([]*ResourcePolicy, error) {
	out := []*ResourcePolicy{}
	for rows.Next() {
		p := &ResourcePolicy{}
		if err := rows.Scan(&p.Scope, &p.ScopeID, &p.Kind, &p.Settings, &p.UpdatedAt, &p.UpdatedBy); err != nil {
			return nil, fmt.Errorf("db: read resource policy: %w", err)
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *SQLiteDB) ResourcePolicies(scope, scopeID string) ([]*ResourcePolicy, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.db.Query(`SELECT `+resourcePolicyColumns+` FROM resource_policies
		WHERE scope = ? AND scope_id = ? ORDER BY kind`, scope, scopeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanResourcePolicies(rows)
}

func (s *SQLiteDB) ListResourcePolicies() ([]*ResourcePolicy, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.db.Query(`SELECT ` + resourcePolicyColumns + ` FROM resource_policies ORDER BY scope, scope_id, kind`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanResourcePolicies(rows)
}

func (s *SQLiteDB) SaveResourcePolicy(p *ResourcePolicy) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`INSERT INTO resource_policies (`+resourcePolicyColumns+`) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(scope, scope_id, kind) DO UPDATE SET settings = excluded.settings,
			updated_at = excluded.updated_at, updated_by = excluded.updated_by`,
		p.Scope, p.ScopeID, p.Kind, p.Settings, p.UpdatedAt, p.UpdatedBy)
	return err
}

func (s *SQLiteDB) DeleteResourcePolicy(scope, scopeID, kind string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`DELETE FROM resource_policies WHERE scope = ? AND scope_id = ? AND kind = ?`, scope, scopeID, kind)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *SQLiteDB) ReplaceResourcePolicies(scope, scopeID string, list []*ResourcePolicy) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM resource_policies WHERE scope = ? AND scope_id = ?`, scope, scopeID); err != nil {
		return err
	}
	for _, p := range list {
		if _, err := tx.Exec(`INSERT INTO resource_policies (`+resourcePolicyColumns+`) VALUES (?, ?, ?, ?, ?, ?)`,
			scope, scopeID, p.Kind, p.Settings, p.UpdatedAt, p.UpdatedBy); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (pg *PostgresDB) ResourcePolicies(scope, scopeID string) ([]*ResourcePolicy, error) {
	ctx, cancel := pg.opCtx()
	defer cancel()
	rows, err := pg.pool.Query(ctx, `SELECT `+resourcePolicyColumns+` FROM resource_policies
		WHERE scope = $1 AND scope_id = $2 ORDER BY kind`, scope, scopeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanResourcePolicies(rows)
}

func (pg *PostgresDB) ListResourcePolicies() ([]*ResourcePolicy, error) {
	ctx, cancel := pg.opCtx()
	defer cancel()
	rows, err := pg.pool.Query(ctx, `SELECT `+resourcePolicyColumns+` FROM resource_policies ORDER BY scope, scope_id, kind`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanResourcePolicies(rows)
}

func (pg *PostgresDB) SaveResourcePolicy(p *ResourcePolicy) error {
	ctx, cancel := pg.opCtx()
	defer cancel()
	_, err := pg.pool.Exec(ctx, `INSERT INTO resource_policies (`+resourcePolicyColumns+`) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (scope, scope_id, kind) DO UPDATE SET settings = EXCLUDED.settings,
			updated_at = EXCLUDED.updated_at, updated_by = EXCLUDED.updated_by`,
		p.Scope, p.ScopeID, p.Kind, p.Settings, p.UpdatedAt, p.UpdatedBy)
	return err
}

func (pg *PostgresDB) DeleteResourcePolicy(scope, scopeID, kind string) (bool, error) {
	ctx, cancel := pg.opCtx()
	defer cancel()
	tag, err := pg.pool.Exec(ctx, `DELETE FROM resource_policies WHERE scope = $1 AND scope_id = $2 AND kind = $3`, scope, scopeID, kind)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (pg *PostgresDB) ReplaceResourcePolicies(scope, scopeID string, list []*ResourcePolicy) error {
	ctx, cancel := pg.opCtx()
	defer cancel()
	tx, err := pg.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `DELETE FROM resource_policies WHERE scope = $1 AND scope_id = $2`, scope, scopeID); err != nil {
		return err
	}
	for _, p := range list {
		if _, err := tx.Exec(ctx, `INSERT INTO resource_policies (`+resourcePolicyColumns+`) VALUES ($1, $2, $3, $4, $5, $6)`,
			scope, scopeID, p.Kind, p.Settings, p.UpdatedAt, p.UpdatedBy); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// The fields of the rules before their names carried the unit, with the
// name and the factor each takes now: bandwidth_limit was Mbit/s and
// disk_quota GB, the others percent.
var resourceUnitRenames = map[string][]struct {
	from, to string
	factor   int64
}{
	"monitors": {{"brightness", "brightness_percent", 1}},
	"quotas": {
		{"cpu_limit", "cpu_limit_percent", 1},
		{"ram_limit", "ram_limit_percent", 1},
		{"bandwidth_limit", "bandwidth_limit_bps", 1_000_000},
		{"disk_quota", "disk_quota_bytes", 1_000_000_000},
	},
}

// The highest values of the renamed limits, as the API takes them.
var resourceUnitMax = map[string]int64{
	"bandwidth_limit_bps": 100_000_000_000,
	"disk_quota_bytes":    1_000_000_000_000_000,
}

// resourceSettingsWithUnits gives a stored rule with the field names that
// carry their unit, and whether anything changed. Settings that are no
// JSON object stay as they are.
func resourceSettingsWithUnits(kind, settings string) (string, bool) {
	renames := resourceUnitRenames[kind]
	if len(renames) == 0 {
		return settings, false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(settings), &fields); err != nil || fields == nil {
		return settings, false
	}
	changed := false
	for _, r := range renames {
		old, ok := fields[r.from]
		if !ok {
			continue
		}
		delete(fields, r.from)
		changed = true
		var n int64
		if err := json.Unmarshal(old, &n); err != nil {
			// A value the rule can't take: the field is left out and
			// takes the value that allows everything.
			continue
		}
		n *= r.factor
		if max, ok := resourceUnitMax[r.to]; ok && n > max {
			n = max
		}
		fields[r.to] = json.RawMessage(fmt.Sprint(n))
	}
	if !changed {
		return settings, false
	}
	out, err := json.Marshal(fields)
	if err != nil {
		return settings, false
	}
	return string(out), true
}

type resourcePolicyStore interface {
	ListResourcePolicies() ([]*ResourcePolicy, error)
	SaveResourcePolicy(p *ResourcePolicy) error
}

// migrateResourcePolicyUnits renames the stored rules' fields to the names
// with their unit (cpu_limit to cpu_limit_percent, bandwidth_limit in
// Mbit/s to bandwidth_limit_bps, disk_quota in GB to disk_quota_bytes,
// brightness to brightness_percent). Rules already renamed stay as they
// are, so it runs at every start.
func migrateResourcePolicyUnits(store resourcePolicyStore) error {
	list, err := store.ListResourcePolicies()
	if err != nil {
		return fmt.Errorf("db: read resource policies: %w", err)
	}
	for _, p := range list {
		if p.Scope == ResourceScopeReport || p.Scope == ResourceScopeDLPReport {
			continue
		}
		settings, changed := resourceSettingsWithUnits(p.Kind, p.Settings)
		if !changed {
			continue
		}
		p.Settings = settings
		if err := store.SaveResourcePolicy(p); err != nil {
			return fmt.Errorf("db: rename the units of resource policy %s/%s/%s: %w", p.Scope, p.ScopeID, p.Kind, err)
		}
	}
	return nil
}
