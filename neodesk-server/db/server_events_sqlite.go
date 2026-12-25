package db

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// AddServerEvents stores events in one transaction.
func (s *SQLiteDB) AddServerEvents(events []*ServerEvent) error {
	if len(events) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("db: add server events: %w", err)
	}
	defer tx.Rollback()
	for _, e := range events {
		if _, err := tx.Exec(`INSERT INTO server_events (created_at, action, actor, target, details, device, account, by_account) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			e.Time.UTC().Format(sqliteEventTime), e.Action, e.Actor, e.Target, eventDetails(e.Details), e.Device, e.Account, e.ByAccount); err != nil {
			return fmt.Errorf("db: add server events: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("db: add server events: %w", err)
	}
	return nil
}

// ListServerEvents returns the events view reads newest first, those of one
// action when action is not "", skipping offset and at most limit.
func (s *SQLiteDB) ListServerEvents(view *AuditView, action string, limit, offset int) ([]*ServerEvent, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	where, args := eventsWhere(view, false, action)
	query := `SELECT created_at, action, actor, target, details FROM server_events` + where + ` ORDER BY id DESC LIMIT ? OFFSET ?`
	args = append(args, limit, offset)
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("db: list server events: %w", err)
	}
	defer rows.Close()
	out := []*ServerEvent{}
	for rows.Next() {
		e := &ServerEvent{}
		var at, details string
		if err := rows.Scan(&at, &e.Action, &e.Actor, &e.Target, &details); err != nil {
			return nil, fmt.Errorf("db: list server events: %w", err)
		}
		e.Time, _ = time.ParseInLocation(sqliteEventTime, at, time.UTC)
		e.Details = parseEventDetails(details)
		out = append(out, e)
	}
	return out, rows.Err()
}

// CountServerEvents counts the stored events view reads, those of one action
// when action is not "".
func (s *SQLiteDB) CountServerEvents(view *AuditView, action string) (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	where, args := eventsWhere(view, false, action)
	var n int64
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM server_events`+where, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("db: count server events: %w", err)
	}
	return n, nil
}

// PruneServerEvents deletes the events recorded before cutoff and
// returns how many went.
func (s *SQLiteDB) PruneServerEvents(cutoff time.Time) (int64, error) {
	n, err := s.deleteSome(`server_events WHERE created_at < ?`, cutoff.UTC().Format(sqliteEventTime))
	if err != nil {
		return 0, fmt.Errorf("db: prune server events: %w", err)
	}
	return n, nil
}

// UpdateServerEvent changes the details of the newest event of action about
// device recorded since then; false when there is none.
func (s *SQLiteDB) UpdateServerEvent(action, device string, since time.Time, change func(map[string]string) map[string]string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var id int64
	var details string
	err := s.db.QueryRow(`SELECT id, details FROM server_events WHERE device = ? AND action = ? AND created_at >= ? ORDER BY id DESC LIMIT 1`,
		device, action, since.UTC().Format(sqliteEventTime)).Scan(&id, &details)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err == nil {
		_, err = s.db.Exec(`UPDATE server_events SET details = ? WHERE id = ?`, eventDetails(change(parseEventDetails(details))), id)
	}
	if err != nil {
		return false, fmt.Errorf("db: update a server event: %w", err)
	}
	return true, nil
}
