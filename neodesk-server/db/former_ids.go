package db

import (
	"context"
	"database/sql"
	"fmt"
	"log"

	"github.com/jackc/pgx/v5"
)

// Earlier versions left rows under an ID when its device was deleted for
// good or changed to another one. clearFormerIDs clears them once, at the
// first start, in the columns with a made time in movedColumns. When in
// doubt it leaves a row alone. It skips org_devices because its rows have no
// time of their own: an old one can't be told from one made for a new device.

// formerIDsCleared is the server_config key that notes that it ran.
const formerIDsCleared = "former_ids_cleared"

// idTx is a transaction of either database, for statements with "?".
type idTx struct {
	exec func(query string, args ...any) (int64, error)
	// each calls row for every row of the answer
	each func(query string, row func(scan func(dest ...any) error) error) error
	// at is a time column as the database compares times
	at    func(column string) string
	there columns
	pg    bool
}

// clearFormerIDs runs in one transaction. A failure is logged and leaves the
// database as it was, and the next start tries again.
func (s *SQLiteDB) clearFormerIDs() {
	err := func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		there, err := s.columns(tx)
		if err != nil {
			return err
		}
		if err := clearFormerIDs(sqliteIDTx(tx, there)); err != nil {
			return err
		}
		return tx.Commit()
	}()
	if err != nil {
		log.Printf("[db] WARN: clear up former device IDs, the next start tries again: %v", err)
	}
}

// clearFormerIDs is the same on PostgreSQL. With several instances the first
// one does it.
func (pg *PostgresDB) clearFormerIDs() {
	err := pgx.BeginFunc(pg.ctx, pg.pool, func(tx pgx.Tx) error {
		var first bool
		if err := tx.QueryRow(pg.ctx, `SELECT pg_try_advisory_xact_lock(hashtext(current_schema() || $1))`, formerIDsCleared).Scan(&first); err != nil || !first {
			return err
		}
		there, err := pgColumns(pg.ctx, tx)
		if err != nil {
			return err
		}
		return clearFormerIDs(pgIDTx(pg.ctx, tx, there))
	})
	if err != nil {
		log.Printf("[db] WARN: clear up former device IDs, the next start tries again: %v", err)
	}
}

func clearFormerIDs(tx idTx) error {
	ran := false
	if err := tx.each(`SELECT 1 FROM server_config WHERE key = '`+formerIDsCleared+`'`, func(func(dest ...any) error) error {
		ran = true
		return nil
	}); err != nil || ran {
		return err
	}
	if err := goneIDsSource(tx); err != nil {
		return err
	}
	// An ID somebody was let in under since, or asks to be, is left alone.
	steps := []string{
		// One condition each, so that the database joins them
		`DELETE FROM gone_ids WHERE id IN (SELECT id FROM peers)`,
		`DELETE FROM gone_ids WHERE 'pending_device_' || id IN (SELECT key FROM server_config)`,
	}
	for _, peer := range []string{"gone_ids.id", "'deploy:' || gone_ids.id"} {
		steps = append(steps, `DELETE FROM gone_ids WHERE EXISTS (SELECT 1 FROM device_tokens t WHERE t.peer_id = `+peer+`
			AND t.status NOT IN ('revoked', 'expired') AND NOT COALESCE(`+tx.at("t.created_at")+` < until, FALSE))`)
	}
	if tx.there(consoleDeviceID) {
		steps = append(steps, `DELETE FROM gone_ids WHERE EXISTS (SELECT 1 FROM peer p WHERE p.id = gone_ids.id
			AND NOT COALESCE(`+tx.at("p.created_at")+` < until, FALSE))`)
	}
	for _, step := range steps {
		if _, err := tx.exec(step); err != nil {
			return err
		}
	}
	ids, rows := map[string]bool{}, int64(0)
	for _, c := range movedColumns {
		if c.made == "" || !tx.there(c.table+"."+c.column) || !tx.there(c.table+"."+c.made) {
			continue
		}
		where := ` WHERE EXISTS (SELECT 1 FROM gone_ids g WHERE g.id = ` + c.table + `.` + c.column +
			` AND ` + tx.at(c.table+`.`+c.made) + ` < g.until)`
		var change string
		switch leftoverActions[c.left][idLeft] {
		case remove:
			change = `DELETE FROM ` + c.table
		case putAside:
			change = `UPDATE ` + c.table + ` SET ` + c.column + ` = 'old:' || ` + c.column
		case revoke:
			change = `UPDATE ` + c.table + ` SET status = 'revoked', revoked_at = CURRENT_TIMESTAMP`
			where += ` AND status NOT IN ('revoked', 'expired')`
		default:
			continue
		}
		if err := tx.each(`SELECT DISTINCT `+c.column+` FROM `+c.table+where, func(scan func(dest ...any) error) error {
			var id string
			err := scan(&id)
			ids[id] = true
			return err
		}); err != nil {
			return err
		}
		n, err := tx.exec(change + where)
		if err != nil {
			return fmt.Errorf("%s: %w", c.table, err)
		}
		rows += n
	}
	if _, err := tx.exec(`DROP TABLE gone_ids`); err != nil {
		return err
	}
	if _, err := tx.exec(`INSERT INTO server_config (key, value) VALUES ('` + formerIDsCleared + `', '1')`); err != nil {
		return err
	}
	if rows > 0 {
		log.Printf("[db] Cleared up %d rows that earlier versions left under %d former device IDs", rows, len(ids))
	}
	return nil
}

func (tx idTx) pick(sqlite, postgres string) string {
	if tx.pg {
		return postgres
	}
	return sqlite
}

func sqliteIDTx(tx *sql.Tx, there columns) idTx {
	return idTx{
		exec: func(query string, args ...any) (int64, error) {
			res, err := tx.Exec(query, args...)
			if err != nil {
				return 0, err
			}
			return res.RowsAffected()
		},
		each: func(query string, row func(scan func(dest ...any) error) error) error {
			rows, err := tx.Query(query)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				if err := row(rows.Scan); err != nil {
					return err
				}
			}
			return rows.Err()
		},
		// NULL for a text that is no time
		at:    func(column string) string { return `datetime(` + column + `)` },
		there: there,
	}
}

func pgIDTx(ctx context.Context, tx pgx.Tx, there columns) idTx {
	return idTx{
		exec: func(query string, args ...any) (int64, error) {
			tag, err := tx.Exec(ctx, rebind(query), args...)
			return tag.RowsAffected(), err
		},
		each: func(query string, row func(scan func(dest ...any) error) error) error {
			rows, err := tx.Query(ctx, query)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				if err := row(rows.Scan); err != nil {
					return err
				}
			}
			return rows.Err()
		},
		at:    func(column string) string { return column },
		there: there,
		pg:    true,
	}
}

// formerPeerIDsFilled is the server_config key that notes the one-time backfill
// ran. It is separate from formerIDsCleared: a server already on a version that
// set formerIDsCleared still needs the backfill, and it must run only once, or
// an ID an administrator released would come back at the next start.
const formerPeerIDsFilled = "former_peer_ids_filled"

// fillFormerPeerIDs writes, once, a former_peer_ids row for every ID no live or
// binned device holds now and that the rename history or the audit log records
// as given up, so the ID is given out again only by an administrator. A row
// holds just the ID and the time it was given up. IDs a device was deleted from
// before this could run are not recorded anywhere, so they cannot be
// backfilled. The reconcile at the top runs every start, so an ID a live device
// holds again (for example after a restore) never stays reserved.
func (s *SQLiteDB) fillFormerPeerIDs() {
	err := func() error {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		there, err := s.columns(tx)
		if err != nil {
			return err
		}
		if err := fillFormerPeerIDs(sqliteIDTx(tx, there)); err != nil {
			return err
		}
		return tx.Commit()
	}()
	if err != nil {
		log.Printf("[db] WARN: backfill former device IDs, the next start tries again: %v", err)
	}
}

func (pg *PostgresDB) fillFormerPeerIDs() {
	err := pgx.BeginFunc(pg.ctx, pg.pool, func(tx pgx.Tx) error {
		var first bool
		if err := tx.QueryRow(pg.ctx, `SELECT pg_try_advisory_xact_lock(hashtext(current_schema() || $1))`, formerPeerIDsFilled).Scan(&first); err != nil || !first {
			return err
		}
		there, err := pgColumns(pg.ctx, tx)
		if err != nil {
			return err
		}
		return fillFormerPeerIDs(pgIDTx(pg.ctx, tx, there))
	})
	if err != nil {
		log.Printf("[db] WARN: backfill former device IDs, the next start tries again: %v", err)
	}
}

// goneIDsSource creates the gone_ids temp table and fills it with every ID no
// device has now, each with the time it was last given up, from the rename
// history and the audit log: a change (id_change_history, and peer_id_changed
// for a change whose history row a later delete took with it), a permanent
// delete (peer_deleted) or a revoke (peer_revoked) all record the ID.
// clearFormerIDs and fillFormerPeerIDs share this; each then excludes its own
// and, for the fill, keeps IDs that have a waiting request.
func goneIDsSource(tx idTx) error {
	steps := []string{
		// A temp table lives on its connection, so drop any that an earlier,
		// failed run left there before making it again.
		`DROP TABLE IF EXISTS gone_ids`,
		`CREATE TEMP TABLE gone_ids (id TEXT PRIMARY KEY, until ` + tx.pick("TEXT", "TIMESTAMPTZ") + `)`,
		`INSERT INTO gone_ids (id, until) SELECT id, MAX(at) FROM (
			SELECT old_id AS id, ` + tx.at("changed_at") + ` AS at FROM id_change_history
			UNION ALL SELECT target, ` + tx.at("created_at") + ` FROM server_events WHERE action IN ('peer_deleted', 'peer_revoked', 'peer_id_changed')
		) gone WHERE id <> '' AND at IS NOT NULL GROUP BY id`,
	}
	if tx.pg {
		steps = append(steps, `ANALYZE gone_ids`)
	}
	for _, step := range steps {
		if _, err := tx.exec(step); err != nil {
			return err
		}
	}
	return nil
}

func fillFormerPeerIDs(tx idTx) error {
	if !tx.there("former_peer_ids.id") {
		return nil
	}
	// Every start: an ID a device holds now must not be reserved as a former
	// one. A restore can bring a device row back for an ID that was reserved, or
	// a full restore can carry both; drop the reservation so the live device
	// keeps its ID.
	if _, err := tx.exec(`DELETE FROM former_peer_ids WHERE id IN (SELECT id FROM peers)`); err != nil {
		return err
	}
	done := false
	if err := tx.each(`SELECT 1 FROM server_config WHERE key = '`+formerPeerIDsFilled+`'`, func(func(dest ...any) error) error {
		done = true
		return nil
	}); err != nil {
		return err
	}
	if done {
		return nil
	}
	if err := goneIDsSource(tx); err != nil {
		return err
	}
	// Exclude IDs in use or already kept, but keep one that only has a waiting
	// request: a device waiting under a former ID still gets its row.
	for _, step := range []string{
		`DELETE FROM gone_ids WHERE id IN (SELECT id FROM peers)`,
		`DELETE FROM gone_ids WHERE id IN (SELECT id FROM former_peer_ids)`,
	} {
		if _, err := tx.exec(step); err != nil {
			return err
		}
	}
	// Every gone ID becomes a former-ID row with the time it was given up. The
	// time stays in SQL, so PostgreSQL's TIMESTAMPTZ is never scanned into a Go
	// string. Nothing of the device is kept, so every computer waits for an
	// administrator's approval to get such an ID.
	if _, err := tx.exec(`INSERT INTO former_peer_ids (id, given_up_at) SELECT id, until FROM gone_ids`); err != nil {
		return err
	}
	if _, err := tx.exec(`DROP TABLE gone_ids`); err != nil {
		return err
	}
	if _, err := tx.exec(`INSERT INTO server_config (key, value) VALUES ('` + formerPeerIDsFilled + `', '1')`); err != nil {
		return err
	}
	return nil
}
