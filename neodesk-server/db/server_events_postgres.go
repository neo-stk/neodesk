package db

import (
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// AddServerEvents stores events in one transaction. The writers of several
// instances take turns, so events are committed in the order of their ids
// and a reader that remembers the last id it read misses none.
func (pg *PostgresDB) AddServerEvents(events []*ServerEvent) error {
	if len(events) == 0 {
		return nil
	}
	ctx, cancel := pg.opCtx()
	defer cancel()
	batch := &pgx.Batch{}
	for _, e := range events {
		batch.Queue(`INSERT INTO server_events (created_at, action, actor, target, details, device, account, by_account) VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
			e.Time.UTC(), e.Action, e.Actor, e.Target, eventDetails(e.Details), e.Device, e.Account, e.ByAccount)
	}
	tx, err := pg.pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("db: add server events: %w", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('server_events', 0))`); err != nil {
		return fmt.Errorf("db: add server events: %w", err)
	}
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("db: add server events: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("db: add server events: %w", err)
	}
	return nil
}

// ListServerEvents returns the events view reads newest first, those of one
// action when action is not "", skipping offset and at most limit.
func (pg *PostgresDB) ListServerEvents(view *AuditView, action string, limit, offset int) ([]*ServerEvent, error) {
	ctx, cancel := pg.opCtx()
	defer cancel()
	where, args := eventsWhere(view, true, action)
	query := postgresPlaceholders(`SELECT created_at, action, actor, target, details FROM server_events` + where + ` ORDER BY id DESC LIMIT ? OFFSET ?`)
	args = append(args, limit, offset)
	rows, err := pg.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("db: list server events: %w", err)
	}
	defer rows.Close()
	out := []*ServerEvent{}
	for rows.Next() {
		e := &ServerEvent{}
		var details string
		if err := rows.Scan(&e.Time, &e.Action, &e.Actor, &e.Target, &details); err != nil {
			return nil, fmt.Errorf("db: list server events: %w", err)
		}
		e.Time = e.Time.UTC()
		e.Details = parseEventDetails(details)
		out = append(out, e)
	}
	return out, rows.Err()
}

// CountServerEvents counts the stored events view reads, those of one action
// when action is not "".
func (pg *PostgresDB) CountServerEvents(view *AuditView, action string) (int64, error) {
	ctx, cancel := pg.opCtx()
	defer cancel()
	where, args := eventsWhere(view, true, action)
	var n int64
	if err := pg.pool.QueryRow(ctx, postgresPlaceholders(`SELECT COUNT(*) FROM server_events`+where), args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("db: count server events: %w", err)
	}
	return n, nil
}

// PruneServerEvents deletes the events recorded before cutoff and
// returns how many went.
func (pg *PostgresDB) PruneServerEvents(cutoff time.Time) (int64, error) {
	ctx, cancel := pg.opCtx()
	defer cancel()
	tag, err := pg.pool.Exec(ctx, `DELETE FROM server_events WHERE created_at < $1`, cutoff.UTC())
	if err != nil {
		return 0, fmt.Errorf("db: prune server events: %w", err)
	}
	return tag.RowsAffected(), nil
}

// UpdateServerEvent changes the details of the newest event of action about
// device recorded since then; false when there is none.
func (pg *PostgresDB) UpdateServerEvent(action, device string, since time.Time, change func(map[string]string) map[string]string) (bool, error) {
	ctx, cancel := pg.opCtx()
	defer cancel()
	found := false
	err := pgx.BeginFunc(ctx, pg.pool, func(tx pgx.Tx) error {
		var id int64
		var details string
		err := tx.QueryRow(ctx, `SELECT id, details FROM server_events WHERE device = $1 AND action = $2 AND created_at >= $3 ORDER BY id DESC LIMIT 1 FOR UPDATE`,
			device, action, since.UTC()).Scan(&id, &details)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		_, err = tx.Exec(ctx, `UPDATE server_events SET details = $1 WHERE id = $2`, eventDetails(change(parseEventDetails(details))), id)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("db: update a server event: %w", err)
	}
	return found, nil
}
