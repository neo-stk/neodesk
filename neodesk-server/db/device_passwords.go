package db

import (
	"database/sql"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// Device passwords set from the console (tables device_passwords and
// device_password_policies). The password is sealed by the caller
// (crypto/devicevault); this layer stores it as it comes and never sees a
// readable password. The salt is no secret: the device hands it to every
// viewer.

// States of a device password.
const (
	// DevicePasswordPending: the device has not confirmed it yet
	DevicePasswordPending = "pending"
	// DevicePasswordApplied: the device confirmed it
	DevicePasswordApplied = "applied"
	// DevicePasswordChanged: someone changed the password at the device
	// after it took this one; the stored one no longer opens it
	DevicePasswordChanged = "changed"
	// DevicePasswordRefused: the device did not take it (StateReason says why)
	DevicePasswordRefused = "refused"
)

// What a device password row asks of the device.
const (
	DevicePasswordOpSet   = "set"
	DevicePasswordOpClear = "clear"
)

// Targets of a device password policy and of setting passwords for many
// devices at once.
const (
	DevicePasswordTargetDevice = "device"
	DevicePasswordTargetGroup  = "group"
	DevicePasswordTargetFolder = "folder"
	DevicePasswordTargetOrg    = "org"
)

// DevicePassword is the password the console set for a device, the one
// before it while the device has not confirmed the new one, and what the
// device reported.
type DevicePassword struct {
	DeviceID string
	// Nonce, Cipher and KeyID seal the password (devicevault); empty for a
	// clear
	Nonce  string
	Cipher string
	KeyID  string
	// Salt is the salt the device stores with the password
	Salt string
	// PrevNonce, PrevCipher and PrevSalt are the password before it, kept
	// until the device confirms the new one, so Connect works while the
	// device is offline
	PrevNonce  string
	PrevCipher string
	PrevSalt   string
	// Serial grows with every change; the device takes no lower one
	Serial int64
	Op     string
	// Source: typed, generated or shared (the same for many devices)
	Source string
	// Reason: manual, schedule, after_session or policy
	Reason      string
	State       string
	StateReason string
	SetAt       string
	SetBy       string
	AppliedAt   string
	DeliveredAt string
	ChangedAt   string
}

// DevicePasswordPolicy is how the server keeps the passwords of a device,
// group, folder or organization: generated for each device, and changed
// every RotateDays days and after each session.
type DevicePasswordPolicy struct {
	TargetType         string
	TargetID           string
	Generate           bool
	RotateDays         int
	RotateAfterSession bool
	UpdatedAt          string
	UpdatedBy          string
}

// DeviceMemberships are what a device belongs to, for its effective
// device password policy.
type DeviceMemberships struct {
	FolderID   int64
	GroupGUIDs []string
	OrgIDs     []string
}

// devicePasswordSchema makes the two tables; bigint is the dialect's
// 64-bit integer type.
func devicePasswordSchema(bigint string) []string {
	return []string{
		`CREATE TABLE IF NOT EXISTS device_passwords (
			device_id TEXT PRIMARY KEY,
			nonce TEXT NOT NULL DEFAULT '',
			cipher TEXT NOT NULL DEFAULT '',
			key_id TEXT NOT NULL DEFAULT '',
			salt TEXT NOT NULL DEFAULT '',
			prev_nonce TEXT NOT NULL DEFAULT '',
			prev_cipher TEXT NOT NULL DEFAULT '',
			prev_salt TEXT NOT NULL DEFAULT '',
			serial ` + bigint + ` NOT NULL DEFAULT 0,
			op TEXT NOT NULL DEFAULT 'set',
			source TEXT NOT NULL DEFAULT '',
			reason TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL DEFAULT 'pending',
			state_reason TEXT NOT NULL DEFAULT '',
			set_at TEXT NOT NULL DEFAULT '',
			set_by TEXT NOT NULL DEFAULT '',
			applied_at TEXT NOT NULL DEFAULT '',
			delivered_at TEXT NOT NULL DEFAULT '',
			changed_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS device_password_policies (
			target_type TEXT NOT NULL,
			target_id TEXT NOT NULL,
			generate ` + bigint + ` NOT NULL DEFAULT 0,
			rotate_days ` + bigint + ` NOT NULL DEFAULT 0,
			rotate_after_session ` + bigint + ` NOT NULL DEFAULT 0,
			updated_at TEXT NOT NULL DEFAULT '',
			updated_by TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (target_type, target_id)
		)`,
	}
}

const devicePasswordColumns = `device_id, nonce, cipher, key_id, salt, prev_nonce, prev_cipher, prev_salt, serial, op, source, reason, state, state_reason, set_at, set_by, applied_at, delivered_at, changed_at`

const devicePasswordPolicyColumns = `target_type, target_id, generate, rotate_days, rotate_after_session, updated_at, updated_by`

type devpwScanner interface{ Scan(dest ...any) error }

func scanDevicePassword(row devpwScanner) (*DevicePassword, error) {
	var p DevicePassword
	if err := row.Scan(&p.DeviceID, &p.Nonce, &p.Cipher, &p.KeyID, &p.Salt, &p.PrevNonce, &p.PrevCipher, &p.PrevSalt,
		&p.Serial, &p.Op, &p.Source, &p.Reason, &p.State, &p.StateReason, &p.SetAt, &p.SetBy, &p.AppliedAt, &p.DeliveredAt, &p.ChangedAt); err != nil {
		return nil, err
	}
	return &p, nil
}

func scanDevicePasswordPolicy(row devpwScanner) (*DevicePasswordPolicy, error) {
	var p DevicePasswordPolicy
	var generate, after int64
	var days int64
	if err := row.Scan(&p.TargetType, &p.TargetID, &generate, &days, &after, &p.UpdatedAt, &p.UpdatedBy); err != nil {
		return nil, err
	}
	p.Generate, p.RotateDays, p.RotateAfterSession = generate != 0, int(days), after != 0
	return &p, nil
}

func devicePasswordArgs(p *DevicePassword) []any {
	return []any{p.DeviceID, p.Nonce, p.Cipher, p.KeyID, p.Salt, p.PrevNonce, p.PrevCipher, p.PrevSalt,
		p.Serial, p.Op, p.Source, p.Reason, p.State, p.StateReason, p.SetAt, p.SetBy, p.AppliedAt, p.DeliveredAt, p.ChangedAt}
}

const devicePasswordUpsert = `INSERT INTO device_passwords (` + devicePasswordColumns + `)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	ON CONFLICT (device_id) DO UPDATE SET
	nonce = excluded.nonce, cipher = excluded.cipher, key_id = excluded.key_id, salt = excluded.salt,
	prev_nonce = excluded.prev_nonce, prev_cipher = excluded.prev_cipher, prev_salt = excluded.prev_salt,
	serial = excluded.serial, op = excluded.op, source = excluded.source, reason = excluded.reason,
	state = excluded.state, state_reason = excluded.state_reason, set_at = excluded.set_at, set_by = excluded.set_by,
	applied_at = excluded.applied_at, delivered_at = excluded.delivered_at, changed_at = excluded.changed_at`

const devicePasswordPolicyUpsertTail = ` ON CONFLICT (target_type, target_id) DO UPDATE SET
	generate = excluded.generate, rotate_days = excluded.rotate_days, rotate_after_session = excluded.rotate_after_session,
	updated_at = excluded.updated_at, updated_by = excluded.updated_by`

// devicePasswordAck is the change an acknowledgement makes to row p, or
// false when it changes nothing: an acknowledgement of another serial
// than the row's (an older push), or one that repeats what the row says.
func devicePasswordAck(p *DevicePassword, serial int64, state, reason, at string) bool {
	if p == nil || serial != p.Serial {
		return false
	}
	switch state {
	case DevicePasswordApplied:
		if p.State == DevicePasswordApplied || p.State == DevicePasswordChanged {
			return false
		}
		p.State, p.StateReason, p.AppliedAt = DevicePasswordApplied, "", at
		p.PrevNonce, p.PrevCipher, p.PrevSalt = "", "", ""
	case DevicePasswordChanged:
		if p.State == DevicePasswordChanged || p.Op != DevicePasswordOpSet {
			return false
		}
		p.State, p.StateReason, p.ChangedAt = DevicePasswordChanged, "", at
		p.PrevNonce, p.PrevCipher, p.PrevSalt = "", "", ""
	case DevicePasswordRefused:
		if p.State == DevicePasswordRefused && p.StateReason == reason {
			return false
		}
		if p.State == DevicePasswordApplied || p.State == DevicePasswordChanged {
			return false
		}
		p.State, p.StateReason = DevicePasswordRefused, reason
	default:
		return false
	}
	return true
}

// SQLite

func (s *SQLiteDB) GetDevicePassword(deviceID string) (*DevicePassword, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, err := scanDevicePassword(s.db.QueryRow(`SELECT `+devicePasswordColumns+` FROM device_passwords WHERE device_id = ?`, deviceID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

func (s *SQLiteDB) SaveDevicePassword(p *DevicePassword) error {
	if p == nil || p.DeviceID == "" {
		return errors.New("db: SaveDevicePassword: no device")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(devicePasswordUpsert, devicePasswordArgs(p)...)
	return err
}

func (s *SQLiteDB) DeleteDevicePassword(deviceID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`DELETE FROM device_passwords WHERE device_id = ?`, deviceID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *SQLiteDB) MarkDevicePasswordDelivered(deviceID string, serial int64, at string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE device_passwords SET delivered_at = ? WHERE device_id = ? AND serial = ?`, at, deviceID, serial)
	return err
}

func (s *SQLiteDB) AckDevicePassword(deviceID string, serial int64, state, reason, at string) (*DevicePassword, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	p, err := scanDevicePassword(tx.QueryRow(`SELECT `+devicePasswordColumns+` FROM device_passwords WHERE device_id = ?`, deviceID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !devicePasswordAck(p, serial, state, reason, at) {
		return p, false, nil
	}
	if p.Op == DevicePasswordOpClear && p.State == DevicePasswordApplied {
		// The device cleared it: nothing is left to keep
		if _, err := tx.Exec(`DELETE FROM device_passwords WHERE device_id = ? AND serial = ?`, deviceID, serial); err != nil {
			return nil, false, err
		}
	} else if _, err := tx.Exec(devicePasswordUpsert, devicePasswordArgs(p)...); err != nil {
		return nil, false, err
	}
	return p, true, tx.Commit()
}

func (s *SQLiteDB) GetDevicePasswordPolicy(targetType, targetID string) (*DevicePasswordPolicy, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	p, err := scanDevicePasswordPolicy(s.db.QueryRow(`SELECT `+devicePasswordPolicyColumns+` FROM device_password_policies WHERE target_type = ? AND target_id = ?`, targetType, targetID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

func (s *SQLiteDB) SaveDevicePasswordPolicy(p *DevicePasswordPolicy) error {
	if p == nil || p.TargetType == "" || p.TargetID == "" {
		return errors.New("db: SaveDevicePasswordPolicy: no target")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`INSERT INTO device_password_policies (`+devicePasswordPolicyColumns+`) VALUES (?, ?, ?, ?, ?, ?, ?)`+devicePasswordPolicyUpsertTail,
		p.TargetType, p.TargetID, boolInt(p.Generate), int64(p.RotateDays), boolInt(p.RotateAfterSession), p.UpdatedAt, p.UpdatedBy)
	return err
}

func (s *SQLiteDB) DeleteDevicePasswordPolicy(targetType, targetID string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`DELETE FROM device_password_policies WHERE target_type = ? AND target_id = ?`, targetType, targetID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

func (s *SQLiteDB) ListDevicePasswordPolicies() ([]*DevicePasswordPolicy, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.db.Query(`SELECT ` + devicePasswordPolicyColumns + ` FROM device_password_policies ORDER BY target_type, target_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*DevicePasswordPolicy
	for rows.Next() {
		p, err := scanDevicePasswordPolicy(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// devicePasswordTargetQuery is the query for the IDs of the devices of a
// target, with one parameter: the target's ID. Soft-deleted devices are
// left out.
func devicePasswordTargetQuery(targetType, live string, param func(int) string) (string, bool) {
	live = " AND " + live
	switch targetType {
	case DevicePasswordTargetDevice:
		return `SELECT p.id FROM peers p WHERE p.id = ` + param(1) + live, true
	case DevicePasswordTargetGroup:
		return `SELECT p.id FROM peers p JOIN device_group_members m ON m.peer_id = p.id
			JOIN device_groups g ON g.id = m.device_group_id WHERE g.guid = ` + param(1) + live, true
	case DevicePasswordTargetFolder:
		return `SELECT p.id FROM peers p JOIN device_folder_assignments f ON f.device_id = p.id
			WHERE CAST(f.folder_id AS TEXT) = ` + param(1) + live, true
	case DevicePasswordTargetOrg:
		return `SELECT p.id FROM peers p JOIN org_devices o ON o.device_id = p.id WHERE o.org_id = ` + param(1) + live, true
	}
	return "", false
}

func (s *SQLiteDB) DevicePasswordTargetDevices(targetType, targetID string) ([]string, error) {
	q, ok := devicePasswordTargetQuery(targetType, "COALESCE(p.soft_deleted, 0) = 0", func(int) string { return "?" })
	if !ok {
		return nil, errors.New("db: unknown device password target " + targetType)
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	rows, err := s.db.Query(q+` ORDER BY p.id`, targetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return devpwStrings(rows)
}

type devpwStringRows interface {
	Next() bool
	Scan(dest ...any) error
	Err() error
}

func devpwStrings(rows devpwStringRows) ([]string, error) {
	var out []string
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *SQLiteDB) DeviceMembershipsOf(deviceID string) (DeviceMemberships, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var m DeviceMemberships
	err := s.db.QueryRow(`SELECT folder_id FROM device_folder_assignments WHERE device_id = ?`, deviceID).Scan(&m.FolderID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return m, err
	}
	rows, err := s.db.Query(`SELECT g.guid FROM device_group_members m JOIN device_groups g ON g.id = m.device_group_id
		WHERE m.peer_id = ? ORDER BY g.guid`, deviceID)
	if err != nil {
		return m, err
	}
	m.GroupGUIDs, err = devpwStrings(rows)
	rows.Close()
	if err != nil {
		return m, err
	}
	rows, err = s.db.Query(`SELECT org_id FROM org_devices WHERE device_id = ? ORDER BY org_id`, deviceID)
	if err != nil {
		return m, err
	}
	defer rows.Close()
	m.OrgIDs, err = devpwStrings(rows)
	return m, err
}

func (s *SQLiteDB) DeviceSessionEndedSince(deviceID string, since time.Time) (bool, error) {
	at := since.UTC().Format("2006-01-02 15:04:05")
	s.mu.RLock()
	defer s.mu.RUnlock()
	var n int
	err := s.db.QueryRow(`SELECT
		(SELECT COUNT(*) FROM peer_connection_sessions WHERE host_id = ? AND ended_at IS NOT NULL AND ended_at > ?) +
		(SELECT COUNT(*) FROM audit_connections WHERE host_id = ? AND action = 'close' AND created_at > ?)`,
		deviceID, at, deviceID, at).Scan(&n)
	return n > 0, err
}

// PostgreSQL

func (pg *PostgresDB) GetDevicePassword(deviceID string) (*DevicePassword, error) {
	p, err := scanDevicePassword(pg.pool.QueryRow(pg.ctx, `SELECT `+devicePasswordColumns+` FROM device_passwords WHERE device_id = $1`, deviceID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

func (pg *PostgresDB) SaveDevicePassword(p *DevicePassword) error {
	if p == nil || p.DeviceID == "" {
		return errors.New("db: SaveDevicePassword: no device")
	}
	_, err := pg.pool.Exec(pg.ctx, postgresPlaceholders(devicePasswordUpsert), devicePasswordArgs(p)...)
	return err
}

func (pg *PostgresDB) DeleteDevicePassword(deviceID string) (bool, error) {
	tag, err := pg.pool.Exec(pg.ctx, `DELETE FROM device_passwords WHERE device_id = $1`, deviceID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (pg *PostgresDB) MarkDevicePasswordDelivered(deviceID string, serial int64, at string) error {
	_, err := pg.pool.Exec(pg.ctx, `UPDATE device_passwords SET delivered_at = $1 WHERE device_id = $2 AND serial = $3`, at, deviceID, serial)
	return err
}

func (pg *PostgresDB) AckDevicePassword(deviceID string, serial int64, state, reason, at string) (*DevicePassword, bool, error) {
	tx, err := pg.pool.Begin(pg.ctx)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback(pg.ctx)
	p, err := scanDevicePassword(tx.QueryRow(pg.ctx, `SELECT `+devicePasswordColumns+` FROM device_passwords WHERE device_id = $1 FOR UPDATE`, deviceID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !devicePasswordAck(p, serial, state, reason, at) {
		return p, false, nil
	}
	if p.Op == DevicePasswordOpClear && p.State == DevicePasswordApplied {
		if _, err := tx.Exec(pg.ctx, `DELETE FROM device_passwords WHERE device_id = $1 AND serial = $2`, deviceID, serial); err != nil {
			return nil, false, err
		}
	} else if _, err := tx.Exec(pg.ctx, postgresPlaceholders(devicePasswordUpsert), devicePasswordArgs(p)...); err != nil {
		return nil, false, err
	}
	return p, true, tx.Commit(pg.ctx)
}

func (pg *PostgresDB) GetDevicePasswordPolicy(targetType, targetID string) (*DevicePasswordPolicy, error) {
	p, err := scanDevicePasswordPolicy(pg.pool.QueryRow(pg.ctx, `SELECT `+devicePasswordPolicyColumns+` FROM device_password_policies WHERE target_type = $1 AND target_id = $2`, targetType, targetID))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return p, err
}

func (pg *PostgresDB) SaveDevicePasswordPolicy(p *DevicePasswordPolicy) error {
	if p == nil || p.TargetType == "" || p.TargetID == "" {
		return errors.New("db: SaveDevicePasswordPolicy: no target")
	}
	_, err := pg.pool.Exec(pg.ctx, `INSERT INTO device_password_policies (`+devicePasswordPolicyColumns+`) VALUES ($1, $2, $3, $4, $5, $6, $7)`+devicePasswordPolicyUpsertTail,
		p.TargetType, p.TargetID, boolInt(p.Generate), int64(p.RotateDays), boolInt(p.RotateAfterSession), p.UpdatedAt, p.UpdatedBy)
	return err
}

func (pg *PostgresDB) DeleteDevicePasswordPolicy(targetType, targetID string) (bool, error) {
	tag, err := pg.pool.Exec(pg.ctx, `DELETE FROM device_password_policies WHERE target_type = $1 AND target_id = $2`, targetType, targetID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

func (pg *PostgresDB) ListDevicePasswordPolicies() ([]*DevicePasswordPolicy, error) {
	rows, err := pg.pool.Query(pg.ctx, `SELECT `+devicePasswordPolicyColumns+` FROM device_password_policies ORDER BY target_type, target_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*DevicePasswordPolicy
	for rows.Next() {
		p, err := scanDevicePasswordPolicy(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (pg *PostgresDB) DevicePasswordTargetDevices(targetType, targetID string) ([]string, error) {
	q, ok := devicePasswordTargetQuery(targetType, "p.soft_deleted = FALSE", func(i int) string { return "$" + itoa(i) })
	if !ok {
		return nil, errors.New("db: unknown device password target " + targetType)
	}
	rows, err := pg.pool.Query(pg.ctx, q+` ORDER BY p.id`, targetID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return devpwStrings(rows)
}

func (pg *PostgresDB) DeviceMembershipsOf(deviceID string) (DeviceMemberships, error) {
	var m DeviceMemberships
	err := pg.pool.QueryRow(pg.ctx, `SELECT folder_id FROM device_folder_assignments WHERE device_id = $1`, deviceID).Scan(&m.FolderID)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return m, err
	}
	rows, err := pg.pool.Query(pg.ctx, `SELECT g.guid FROM device_group_members m JOIN device_groups g ON g.id = m.device_group_id
		WHERE m.peer_id = $1 ORDER BY g.guid`, deviceID)
	if err != nil {
		return m, err
	}
	m.GroupGUIDs, err = devpwStrings(rows)
	rows.Close()
	if err != nil {
		return m, err
	}
	rows, err = pg.pool.Query(pg.ctx, `SELECT org_id FROM org_devices WHERE device_id = $1 ORDER BY org_id`, deviceID)
	if err != nil {
		return m, err
	}
	defer rows.Close()
	m.OrgIDs, err = devpwStrings(rows)
	return m, err
}

func (pg *PostgresDB) DeviceSessionEndedSince(deviceID string, since time.Time) (bool, error) {
	var n int
	err := pg.pool.QueryRow(pg.ctx, `SELECT
		(SELECT COUNT(*) FROM peer_connection_sessions WHERE host_id = $1 AND ended_at IS NOT NULL AND ended_at > $2) +
		(SELECT COUNT(*) FROM audit_connections WHERE host_id = $1 AND action = 'close' AND created_at > $2)`,
		deviceID, since.UTC()).Scan(&n)
	return n > 0, err
}
