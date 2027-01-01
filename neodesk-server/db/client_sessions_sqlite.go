package db

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// clientSessionsSQLiteDDL creates the RustDesk client session table.
const clientSessionsSQLiteDDL = `CREATE TABLE IF NOT EXISTS client_sessions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			token_hash TEXT UNIQUE NOT NULL,
			user_id INTEGER NOT NULL,
			client_id TEXT DEFAULT '',
			client_uuid TEXT DEFAULT '',
			expires_at TEXT NOT NULL,
			last_used TEXT DEFAULT (datetime('now')),
			created_at TEXT DEFAULT (datetime('now')),
			revoked INTEGER DEFAULT 0,
			ip_address TEXT DEFAULT '',
			FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
		)`

// EnsureClientSessionsSchema creates client_sessions + indexes if missing (idempotent).
func (s *SQLiteDB) EnsureClientSessionsSchema() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	statements := []string{
		clientSessionsSQLiteDDL,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_client_sessions_hash ON client_sessions(token_hash)`,
		`CREATE INDEX IF NOT EXISTS idx_client_sessions_user ON client_sessions(user_id)`,
		`CREATE INDEX IF NOT EXISTS idx_client_sessions_expires ON client_sessions(expires_at)`,
	}
	for _, stmt := range statements {
		if _, err := s.db.Exec(stmt); err != nil {
			return fmt.Errorf("db: EnsureClientSessionsSchema: %w", err)
		}
	}
	return nil
}

// CreateClientSession inserts a new RustDesk client session.
func (s *SQLiteDB) CreateClientSession(sess *ClientSession) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	res, err := s.db.Exec(`INSERT INTO client_sessions
		(token_hash, user_id, client_id, client_uuid, expires_at, last_used, created_at, revoked, ip_address)
		VALUES (?, ?, ?, ?, ?, COALESCE(NULLIF(?, ''), datetime('now')), datetime('now'), 0, ?)`,
		sess.TokenHash, sess.UserID, sess.ClientID, sess.ClientUUID,
		sqliteText(sess.ExpiresAt), sqliteText(sess.LastUsed), sess.IPAddress)
	if err != nil {
		return fmt.Errorf("db: CreateClientSession: %w", err)
	}
	sess.ID, _ = res.LastInsertId()
	return nil
}

// GetClientSessionByTokenHash returns an active (non-revoked, non-expired) session or nil.
func (s *SQLiteDB) GetClientSessionByTokenHash(tokenHash string) (*ClientSession, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	sess := &ClientSession{}
	var revoked int
	err := s.db.QueryRow(`SELECT id, token_hash, user_id, client_id, client_uuid, expires_at,
		last_used, created_at, revoked, ip_address
		FROM client_sessions
		WHERE token_hash = ? AND revoked = 0 AND expires_at > datetime('now')`,
		tokenHash).Scan(
		&sess.ID, &sess.TokenHash, &sess.UserID, &sess.ClientID, &sess.ClientUUID,
		&sess.ExpiresAt, &sess.LastUsed, &sess.CreatedAt, &revoked, &sess.IPAddress)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sess.Revoked = revoked != 0
	return sess, nil
}

// GetActiveClientSessionByClient returns the newest active session for a RustDesk
// client id and/or uuid, or nil when none match.
func (s *SQLiteDB) GetActiveClientSessionByClient(clientID, clientUUID string) (*ClientSession, error) {
	clientID = strings.TrimSpace(clientID)
	clientUUID = strings.TrimSpace(clientUUID)
	if clientID == "" && clientUUID == "" {
		return nil, nil
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	sess := &ClientSession{}
	var revoked int
	err := s.db.QueryRow(`SELECT id, token_hash, user_id, client_id, client_uuid, expires_at,
		last_used, created_at, revoked, ip_address
		FROM client_sessions
		WHERE revoked = 0 AND expires_at > datetime('now')
		  AND (
		    (? != '' AND client_id = ?)
		    OR (? != '' AND client_uuid = ?)
		  )
		ORDER BY COALESCE(last_used, created_at) DESC, id DESC
		LIMIT 1`,
		clientID, clientID, clientUUID, clientUUID).Scan(
		&sess.ID, &sess.TokenHash, &sess.UserID, &sess.ClientID, &sess.ClientUUID,
		&sess.ExpiresAt, &sess.LastUsed, &sess.CreatedAt, &revoked, &sess.IPAddress)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	sess.Revoked = revoked != 0
	return sess, nil
}

// TouchClientSession updates expiry and last_used for sliding session renewal.
func (s *SQLiteDB) TouchClientSession(id int64, expiresAt, lastUsed string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE client_sessions SET expires_at = ?, last_used = ? WHERE id = ? AND revoked = 0`,
		expiresAt, lastUsed, id)
	return err
}

// RevokeClientSessionByTokenHash marks a session as revoked.
func (s *SQLiteDB) RevokeClientSessionByTokenHash(tokenHash string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE client_sessions SET revoked = 1 WHERE token_hash = ?`, tokenHash)
	return err
}

// RevokeClientSessionsForDevice revokes prior sessions for the same user +
// client device, also one from before the device was deleted (formerID).
func (s *SQLiteDB) RevokeClientSessionsForDevice(userID int64, clientID, clientUUID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE client_sessions SET revoked = 1
		WHERE user_id = ? AND (client_id = ? OR client_id = 'old:' || ? OR client_id LIKE 'old:' || ? || ':%') AND client_uuid = ? AND revoked = 0`,
		userID, clientID, clientID, clientID, clientUUID)
	return err
}

// ClientSessionRetentionDays is how long a session of a desktop app stays
// after it expired, or after the last use of a revoked one.
const ClientSessionRetentionDays = 7

func (s *SQLiteDB) CleanupExpiredClientSessions() (int64, error) {
	cutoff := time.Now().UTC().AddDate(0, 0, -ClientSessionRetentionDays).Format("2006-01-02 15:04:05")
	return s.deleteSome(`client_sessions`, `expires_at < ?
		OR (revoked = 1 AND COALESCE(last_used, created_at) < ?)`, cutoff, cutoff)
}
