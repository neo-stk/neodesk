package db

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// An ID that another device had is given out again only by an administrator.
// When a device's ID changes or the device is deleted for good, the ID it had
// is written to former_peer_ids: just the ID and when it was given up, nothing
// of the device. The same computer too needs an administrator's approval once
// to get the ID back. The row goes when the ID is in use again.

// FormerPeerID is a row of former_peer_ids.
type FormerPeerID struct {
	ID        string     `json:"id"`
	GivenUpAt httpx.Time `json:"given_up_at"`
}

// recordFormerID writes, in the caller's transaction, that id was given up now.
// A later record of the same id replaces the time, so a chain A → B → C keeps A
// and B, each with the time its device left it.
func recordFormerID(tx *sql.Tx, id string, now time.Time) error {
	_, err := tx.Exec(`INSERT INTO former_peer_ids (id, given_up_at) VALUES (?, ?)
		ON CONFLICT(id) DO UPDATE SET given_up_at = excluded.given_up_at`,
		id, now.UTC().Format("2006-01-02 15:04:05"))
	return err
}

// clearFormerID removes the row of id, for when the ID is in use again.
func clearFormerID(tx *sql.Tx, id string) error {
	_, err := tx.Exec(`DELETE FROM former_peer_ids WHERE id = ?`, id)
	return err
}

// rowScanner is a single-row result of either backend (*sql.Row, pgx.Row).
type rowScanner interface{ Scan(dest ...any) error }

// formerReserved reports whether a "SELECT 1 FROM former_peer_ids WHERE id = ?"
// row found a reservation, nil error for none on either backend.
func formerReserved(row rowScanner) (bool, error) {
	var one int
	switch err := row.Scan(&one); {
	case err == nil:
		return true, nil
	case errors.Is(err, sql.ErrNoRows), errors.Is(err, pgx.ErrNoRows):
		return false, nil
	default:
		return false, err
	}
}

func pgRecordFormerID(ctx context.Context, tx pgx.Tx, id string, now time.Time) error {
	_, err := tx.Exec(ctx, `INSERT INTO former_peer_ids (id, given_up_at) VALUES ($1, $2)
		ON CONFLICT (id) DO UPDATE SET given_up_at = excluded.given_up_at`,
		id, now.UTC())
	return err
}

func pgClearFormerID(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, `DELETE FROM former_peer_ids WHERE id = $1`, id)
	return err
}

// GetFormerPeerID reads the former_peer_ids row of id, nil when the ID was
// not a device's before or is in use again.
func (s *SQLiteDB) GetFormerPeerID(id string) (*FormerPeerID, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	f := &FormerPeerID{}
	var at string
	err := s.db.QueryRow(`SELECT id, given_up_at FROM former_peer_ids WHERE id = ?`, id).
		Scan(&f.ID, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	f.GivenUpAt = httpx.StoredTime(at)
	return f, nil
}

func (pg *PostgresDB) GetFormerPeerID(id string) (*FormerPeerID, error) {
	f := &FormerPeerID{}
	var at time.Time
	err := pg.pool.QueryRow(pg.ctx, `SELECT id, given_up_at FROM former_peer_ids WHERE id = $1`, id).
		Scan(&f.ID, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	f.GivenUpAt = httpx.TimeOf(at)
	return f, nil
}

// ClearFormerPeerID removes the row of id when the ID is in use again: an
// administrator approved a device under it, or gave it on.
func (s *SQLiteDB) ClearFormerPeerID(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`DELETE FROM former_peer_ids WHERE id = ?`, id)
	return err
}

func (pg *PostgresDB) ClearFormerPeerID(id string) error {
	_, err := pg.pool.Exec(pg.ctx, `DELETE FROM former_peer_ids WHERE id = $1`, id)
	return err
}

// ReleaseFormerPeerID frees id for everybody: an administrator did it for a
// reinstalled fleet. There is no time limit. It is ClearFormerPeerID; the
// caller audits the administrator's action.
func (s *SQLiteDB) ReleaseFormerPeerID(id string) error { return s.ClearFormerPeerID(id) }

func (pg *PostgresDB) ReleaseFormerPeerID(id string) error { return pg.ClearFormerPeerID(id) }

// formerState reports whether an ID is in former_peer_ids, for GetPeerIDState.
func (s *SQLiteDB) formerState(id string) (bool, error) {
	var one int
	err := s.db.QueryRow(`SELECT 1 FROM former_peer_ids WHERE id = ?`, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (pg *PostgresDB) formerState(id string) (bool, error) {
	var one int
	err := pg.pool.QueryRow(pg.ctx, `SELECT 1 FROM former_peer_ids WHERE id = $1`, id).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}
