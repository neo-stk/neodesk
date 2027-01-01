package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
)

// CustomRole is a role an administrator made (table custom_roles). Its
// permissions are the granted rows of role_permissions under its name.
type CustomRole struct {
	Name        string
	Label       string
	Description string
	Permissions []string
	CreatedAt   time.Time
	CreatedBy   string
	UpdatedAt   time.Time
	UpdatedBy   string
}

// CustomRoleStore is the part of the database that keeps custom roles.
type CustomRoleStore interface {
	// ListCustomRoles returns every custom role with its permissions, by
	// label.
	ListCustomRoles() ([]*CustomRole, error)
	// CreateCustomRole stores a new role and its permissions in one
	// transaction. A taken name or label is ErrCustomRoleExists.
	CreateCustomRole(r *CustomRole) error
	// UpdateCustomRole changes the label, the description, who changed it
	// and, when Permissions is not nil, replaces the permissions, in one
	// transaction. A role that does not exist is ErrNoCustomRole, a label
	// another role has ErrCustomRoleExists.
	UpdateCustomRole(r *CustomRole) error
	// DeleteCustomRole removes the role and its permissions. A role that
	// does not exist is ErrNoCustomRole.
	DeleteCustomRole(name string) error
	// CustomRoleUses counts what still names the role.
	CustomRoleUses(name string) (CustomRoleUses, error)
}

// ErrCustomRoleExists is a custom role whose name or label another custom
// role has.
var ErrCustomRoleExists = errors.New("db: a custom role with that name or label exists")

// ErrNoCustomRole is a custom role that is not stored.
var ErrNoCustomRole = errors.New("db: no such custom role")

// CustomRoleUses is what still names a custom role: accounts that have
// it, API keys of the API port that act with it, and the sign-in settings
// that give it (Settings lists their server_config keys).
type CustomRoleUses struct {
	Accounts int      `json:"accounts"`
	APIKeys  int      `json:"api_keys"`
	Settings []string `json:"settings"`
}

// InUse reports whether anything still names the role.
func (u CustomRoleUses) InUse() bool {
	return u.Accounts > 0 || u.APIKeys > 0 || len(u.Settings) > 0
}

// roleSettingKeys are the server_config keys that hold one role, and
// roleMapKeys those that hold a group to role map. passkeyRolesKey holds a
// JSON list of roles.
var (
	roleSettingKeys = []string{"ldap.default_role", "oidc.default_role", "saml.default_role"}
	roleMapKeys     = []string{"ldap.group_role_map", "oidc.group_role_map", "saml.group_role_map"}
	passkeyRolesKey = "passkey_required_roles"
)

// settingsNaming lists the keys of the settings whose value names role.
func settingsNaming(role string, value func(key string) (string, error)) ([]string, error) {
	out := []string{}
	for _, key := range roleSettingKeys {
		v, err := value(key)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(v) == role {
			out = append(out, key)
		}
	}
	for _, key := range roleMapKeys {
		v, err := value(key)
		if err != nil {
			return nil, err
		}
		for _, named := range auth.RoleMapRoles(v) {
			if named == role {
				out = append(out, key)
				break
			}
		}
	}
	v, err := value(passkeyRolesKey)
	if err != nil {
		return nil, err
	}
	var list []string
	if json.Unmarshal([]byte(v), &list) == nil {
		for _, named := range list {
			if named == role {
				out = append(out, passkeyRolesKey)
				break
			}
		}
	}
	return out, nil
}

// sortCustomRoles puts roles in label order.
func sortCustomRoles(list []*CustomRole) {
	slices.SortFunc(list, func(a, b *CustomRole) int { return auth.CompareCustomRoles(a.Label, a.Name, b.Label, b.Name) })
}

// permissionsInOrder are the permissions in the order of
// auth.AllPermissions, each once; names the server does not know are left
// out.
func permissionsInOrder(set []string) []string {
	have := make(map[string]bool, len(set))
	for _, p := range set {
		have[p] = true
	}
	out := []string{}
	for _, p := range auth.AllPermissions {
		if have[p] {
			out = append(out, p)
		}
	}
	return out
}

// --- SQLite ---

func (s *SQLiteDB) ListCustomRoles() ([]*CustomRole, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.db.Query(`SELECT name, label, description, created_at, created_by, updated_at, updated_by FROM custom_roles`)
	if err != nil {
		return nil, fmt.Errorf("db: list custom roles: %w", err)
	}
	var out []*CustomRole
	byName := map[string]*CustomRole{}
	for rows.Next() {
		r := &CustomRole{}
		var created, updated string
		if err := rows.Scan(&r.Name, &r.Label, &r.Description, &created, &r.CreatedBy, &updated, &r.UpdatedBy); err != nil {
			rows.Close()
			return nil, fmt.Errorf("db: list custom roles: %w", err)
		}
		r.CreatedAt, r.UpdatedAt = parseSQLiteDateTime(created), parseSQLiteDateTime(updated)
		out = append(out, r)
		byName[r.Name] = r
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("db: list custom roles: %w", err)
	}
	perms, err := s.db.Query(`SELECT p.role, p.permission FROM role_permissions p JOIN custom_roles c ON c.name = p.role WHERE p.granted = 1`)
	if err != nil {
		return nil, fmt.Errorf("db: list custom role permissions: %w", err)
	}
	defer perms.Close()
	for perms.Next() {
		var role, permission string
		if err := perms.Scan(&role, &permission); err != nil {
			return nil, fmt.Errorf("db: list custom role permissions: %w", err)
		}
		if r := byName[role]; r != nil {
			r.Permissions = append(r.Permissions, permission)
		}
	}
	if err := perms.Err(); err != nil {
		return nil, fmt.Errorf("db: list custom role permissions: %w", err)
	}
	for _, r := range out {
		r.Permissions = permissionsInOrder(r.Permissions)
	}
	sortCustomRoles(out)
	return out, nil
}

func sqliteNow() string { return time.Now().UTC().Format("2006-01-02 15:04:05") }

func (s *SQLiteDB) CreateCustomRole(r *CustomRole) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("db: create custom role: %w", err)
	}
	defer tx.Rollback()
	now := sqliteNow()
	if _, err := tx.Exec(`INSERT INTO custom_roles (name, label, description, created_at, created_by, updated_at, updated_by) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		r.Name, r.Label, r.Description, now, r.CreatedBy, now, r.CreatedBy); err != nil {
		if isUniqueViolation(err) {
			return ErrCustomRoleExists
		}
		return fmt.Errorf("db: create custom role: %w", err)
	}
	if err := sqliteReplacePermissions(tx, r.Name, r.Permissions); err != nil {
		return err
	}
	return tx.Commit()
}

func sqliteReplacePermissions(tx *sql.Tx, role string, permissions []string) error {
	if _, err := tx.Exec(`DELETE FROM role_permissions WHERE role = ?`, role); err != nil {
		return fmt.Errorf("db: replace custom role permissions: %w", err)
	}
	for _, p := range permissionsInOrder(permissions) {
		if _, err := tx.Exec(`INSERT INTO role_permissions (role, permission, granted) VALUES (?, ?, 1)`, role, p); err != nil {
			return fmt.Errorf("db: replace custom role permissions: %w", err)
		}
	}
	return nil
}

func (s *SQLiteDB) UpdateCustomRole(r *CustomRole) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("db: update custom role: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE custom_roles SET label = ?, description = ?, updated_at = ?, updated_by = ? WHERE name = ?`,
		r.Label, r.Description, sqliteNow(), r.UpdatedBy, r.Name)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrCustomRoleExists
		}
		return fmt.Errorf("db: update custom role: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoCustomRole
	}
	if r.Permissions != nil {
		if err := sqliteReplacePermissions(tx, r.Name, r.Permissions); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *SQLiteDB) DeleteCustomRole(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("db: delete custom role: %w", err)
	}
	defer tx.Rollback()
	res, err := tx.Exec(`DELETE FROM custom_roles WHERE name = ?`, name)
	if err != nil {
		return fmt.Errorf("db: delete custom role: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNoCustomRole
	}
	if _, err := tx.Exec(`DELETE FROM role_permissions WHERE role = ?`, name); err != nil {
		return fmt.Errorf("db: delete custom role: %w", err)
	}
	return tx.Commit()
}

func (s *SQLiteDB) CustomRoleUses(name string) (CustomRoleUses, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var u CustomRoleUses
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE role = ?`, name).Scan(&u.Accounts); err != nil {
		return u, fmt.Errorf("db: custom role uses: %w", err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM api_keys WHERE role = ?`, name).Scan(&u.APIKeys); err != nil {
		return u, fmt.Errorf("db: custom role uses: %w", err)
	}
	settings, err := settingsNaming(name, s.configLocked)
	if err != nil {
		return u, fmt.Errorf("db: custom role uses: %w", err)
	}
	u.Settings = settings
	return u, nil
}

// --- PostgreSQL ---

func (pg *PostgresDB) ListCustomRoles() ([]*CustomRole, error) {
	rows, err := pg.pool.Query(pg.ctx, `SELECT name, label, description, created_at, created_by, updated_at, updated_by FROM custom_roles`)
	if err != nil {
		return nil, fmt.Errorf("db: list custom roles: %w", err)
	}
	var out []*CustomRole
	byName := map[string]*CustomRole{}
	for rows.Next() {
		r := &CustomRole{}
		if err := rows.Scan(&r.Name, &r.Label, &r.Description, &r.CreatedAt, &r.CreatedBy, &r.UpdatedAt, &r.UpdatedBy); err != nil {
			rows.Close()
			return nil, fmt.Errorf("db: list custom roles: %w", err)
		}
		out = append(out, r)
		byName[r.Name] = r
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("db: list custom roles: %w", err)
	}
	perms, err := pg.pool.Query(pg.ctx, `SELECT p.role, p.permission FROM role_permissions p JOIN custom_roles c ON c.name = p.role WHERE p.granted`)
	if err != nil {
		return nil, fmt.Errorf("db: list custom role permissions: %w", err)
	}
	defer perms.Close()
	for perms.Next() {
		var role, permission string
		if err := perms.Scan(&role, &permission); err != nil {
			return nil, fmt.Errorf("db: list custom role permissions: %w", err)
		}
		if r := byName[role]; r != nil {
			r.Permissions = append(r.Permissions, permission)
		}
	}
	if err := perms.Err(); err != nil {
		return nil, fmt.Errorf("db: list custom role permissions: %w", err)
	}
	for _, r := range out {
		r.Permissions = permissionsInOrder(r.Permissions)
	}
	sortCustomRoles(out)
	return out, nil
}

func pgReplacePermissions(ctx context.Context, tx pgx.Tx, role string, permissions []string) error {
	if _, err := tx.Exec(ctx, `DELETE FROM role_permissions WHERE role = $1`, role); err != nil {
		return fmt.Errorf("db: replace custom role permissions: %w", err)
	}
	for _, p := range permissionsInOrder(permissions) {
		if _, err := tx.Exec(ctx, `INSERT INTO role_permissions (role, permission, granted) VALUES ($1, $2, TRUE)`, role, p); err != nil {
			return fmt.Errorf("db: replace custom role permissions: %w", err)
		}
	}
	return nil
}

func (pg *PostgresDB) CreateCustomRole(r *CustomRole) error {
	ctx := pg.ctx
	tx, err := pg.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("db: create custom role: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `INSERT INTO custom_roles (name, label, description, created_by, updated_by) VALUES ($1, $2, $3, $4, $4)`,
		r.Name, r.Label, r.Description, r.CreatedBy); err != nil {
		if isUniqueViolation(err) {
			return ErrCustomRoleExists
		}
		return fmt.Errorf("db: create custom role: %w", err)
	}
	if err := pgReplacePermissions(ctx, tx, r.Name, r.Permissions); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (pg *PostgresDB) UpdateCustomRole(r *CustomRole) error {
	ctx := pg.ctx
	tx, err := pg.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("db: update custom role: %w", err)
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `UPDATE custom_roles SET label = $1, description = $2, updated_at = NOW(), updated_by = $3 WHERE name = $4`,
		r.Label, r.Description, r.UpdatedBy, r.Name)
	if err != nil {
		if isUniqueViolation(err) {
			return ErrCustomRoleExists
		}
		return fmt.Errorf("db: update custom role: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNoCustomRole
	}
	if r.Permissions != nil {
		if err := pgReplacePermissions(ctx, tx, r.Name, r.Permissions); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

func (pg *PostgresDB) DeleteCustomRole(name string) error {
	ctx := pg.ctx
	tx, err := pg.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("db: delete custom role: %w", err)
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `DELETE FROM custom_roles WHERE name = $1`, name)
	if err != nil {
		return fmt.Errorf("db: delete custom role: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNoCustomRole
	}
	if _, err := tx.Exec(ctx, `DELETE FROM role_permissions WHERE role = $1`, name); err != nil {
		return fmt.Errorf("db: delete custom role: %w", err)
	}
	return tx.Commit(ctx)
}

func (pg *PostgresDB) CustomRoleUses(name string) (CustomRoleUses, error) {
	var u CustomRoleUses
	if err := pg.pool.QueryRow(pg.ctx, `SELECT COUNT(*) FROM users WHERE role = $1`, name).Scan(&u.Accounts); err != nil {
		return u, fmt.Errorf("db: custom role uses: %w", err)
	}
	if err := pg.pool.QueryRow(pg.ctx, `SELECT COUNT(*) FROM api_keys WHERE role = $1`, name).Scan(&u.APIKeys); err != nil {
		return u, fmt.Errorf("db: custom role uses: %w", err)
	}
	settings, err := settingsNaming(name, pg.GetConfig)
	if err != nil {
		return u, fmt.Errorf("db: custom role uses: %w", err)
	}
	u.Settings = settings
	return u, nil
}

// --- the copy in memory ---

// LoadCustomRoles reads the custom roles and hands them to package auth,
// whose role checks then know them. A failed read keeps what auth knew.
func LoadCustomRoles(store CustomRoleStore) error {
	list, err := store.ListCustomRoles()
	if err != nil {
		return err
	}
	roles := make([]auth.CustomRole, 0, len(list))
	for _, r := range list {
		roles = append(roles, auth.CustomRole{Name: r.Name, Label: r.Label, Description: r.Description})
	}
	auth.SetCustomRoles(roles)
	return nil
}

// CustomRoleSyncInterval is how often SyncCustomRoles reads the custom
// roles again: a role another cluster node made or deleted is known here
// at most this long after.
const CustomRoleSyncInterval = 2 * time.Second

var syncLogOnce sync.Map

// SyncCustomRoles loads the custom roles now and then every
// CustomRoleSyncInterval until ctx ends. A failed read is logged once per
// message and keeps the roles known before.
func SyncCustomRoles(ctx context.Context, store CustomRoleStore) {
	load := func() {
		if err := LoadCustomRoles(store); err != nil {
			if _, seen := syncLogOnce.LoadOrStore(err.Error(), true); !seen {
				log.Printf("[roles] Reading the custom roles failed: %v", err)
			}
		}
	}
	load()
	go func() {
		t := time.NewTicker(CustomRoleSyncInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				load()
			}
		}
	}()
}
