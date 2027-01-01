package db

import (
	"fmt"
	"strings"
	"time"
)

// Devices without a desktop (A283, A284). Table headless_devices holds
// the account a device runs its shell as when the console set one; the
// account the device was joined with comes in its signed heartbeat and
// lives with its verified identity. A device's row follows an ID change
// and goes with a hard delete.

func (s *SQLiteDB) HeadlessShellUser(deviceID string) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var user string
	err := s.db.QueryRow(`SELECT shell_user FROM headless_devices WHERE device_id = ?`, deviceID).Scan(&user)
	if IsNoRows(err) {
		return "", nil
	}
	return user, err
}

func (s *SQLiteDB) SetHeadlessShellUser(deviceID, user, by, at string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if user == "" {
		_, err := s.db.Exec(`DELETE FROM headless_devices WHERE device_id = ?`, deviceID)
		return err
	}
	_, err := s.db.Exec(`INSERT INTO headless_devices (device_id, shell_user, updated_at, updated_by) VALUES (?, ?, ?, ?)
		ON CONFLICT(device_id) DO UPDATE SET shell_user = excluded.shell_user,
			updated_at = excluded.updated_at, updated_by = excluded.updated_by`, deviceID, user, at, by)
	return err
}

func (s *SQLiteDB) MarkConnectionSessionKind(relayUUID, hostID, kind, username string) error {
	relayUUID = strings.TrimSpace(relayUUID)
	if relayUUID == "" || hostID == "" {
		return fmt.Errorf("db: connection session kind needs a relay uuid and a device")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec(`UPDATE peer_connection_sessions SET kind = ?, unattended = 'yes',
			username = CASE WHEN ? != '' THEN ? ELSE username END
		WHERE relay_uuid = ?`, kind, username, username, relayUUID)
	if err != nil {
		return fmt.Errorf("db: mark connection session: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n > 0 {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO peer_connection_sessions
			(host_id, peer_id, peer_name, peer_ip, username, transport, relay_uuid, started_at, source, kind, unattended, reported)
		VALUES (?, '', '', '', ?, 'request_relay', ?, ?, 'shell', ?, 'yes', ?)`,
		hostID, username, relayUUID, time.Now().UTC().Format("2006-01-02 15:04:05"), kind, SessionReportedNone)
	if err != nil {
		return fmt.Errorf("db: add connection session: %w", err)
	}
	return nil
}

func (pg *PostgresDB) HeadlessShellUser(deviceID string) (string, error) {
	ctx, cancel := pg.opCtx()
	defer cancel()
	var user string
	err := pg.pool.QueryRow(ctx, `SELECT shell_user FROM headless_devices WHERE device_id = $1`, deviceID).Scan(&user)
	if IsNoRows(err) {
		return "", nil
	}
	return user, err
}

func (pg *PostgresDB) SetHeadlessShellUser(deviceID, user, by, at string) error {
	ctx, cancel := pg.opCtx()
	defer cancel()
	if user == "" {
		_, err := pg.pool.Exec(ctx, `DELETE FROM headless_devices WHERE device_id = $1`, deviceID)
		return err
	}
	_, err := pg.pool.Exec(ctx, `INSERT INTO headless_devices (device_id, shell_user, updated_at, updated_by) VALUES ($1, $2, $3, $4)
		ON CONFLICT (device_id) DO UPDATE SET shell_user = EXCLUDED.shell_user,
			updated_at = EXCLUDED.updated_at, updated_by = EXCLUDED.updated_by`, deviceID, user, at, by)
	return err
}

func (pg *PostgresDB) MarkConnectionSessionKind(relayUUID, hostID, kind, username string) error {
	relayUUID = strings.TrimSpace(relayUUID)
	if relayUUID == "" || hostID == "" {
		return fmt.Errorf("db: connection session kind needs a relay uuid and a device")
	}
	ctx, cancel := pg.opCtx()
	defer cancel()
	tag, err := pg.pool.Exec(ctx, `UPDATE peer_connection_sessions SET kind = $1, unattended = 'yes',
			username = CASE WHEN $2 != '' THEN $2 ELSE username END
		WHERE relay_uuid = $3`, kind, username, relayUUID)
	if err != nil {
		return fmt.Errorf("db: mark connection session: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}
	_, err = pg.pool.Exec(ctx, `INSERT INTO peer_connection_sessions
			(host_id, peer_id, peer_name, peer_ip, username, transport, relay_uuid, started_at, source, kind, unattended, reported)
		VALUES ($1, '', '', '', $2, 'request_relay', $3, $6, 'shell', $4, 'yes', $5)`,
		hostID, username, relayUUID, kind, SessionReportedNone, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("db: add connection session: %w", err)
	}
	return nil
}
