package db

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"slices"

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
	there map[string]bool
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
		there, err := sqliteColumns(tx)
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
	// The IDs that no device has, each with the time of the last delete or
	// change away from it. An ID somebody was let in under since, or asks to
	// be, is left alone.
	steps := []string{
		`CREATE TEMP TABLE gone_ids (id TEXT PRIMARY KEY, until ` + tx.pick("TEXT", "TIMESTAMPTZ") + `)`,
		`INSERT INTO gone_ids (id, until) SELECT id, MAX(at) FROM (
			SELECT old_id AS id, ` + tx.at("changed_at") + ` AS at FROM id_change_history
			UNION ALL SELECT target, ` + tx.at("created_at") + ` FROM server_events WHERE action IN ('peer_deleted', 'peer_revoked')
		) gone WHERE id <> '' AND at IS NOT NULL GROUP BY id`,
		// One condition each, so that the database joins them
		`DELETE FROM gone_ids WHERE id IN (SELECT id FROM peers)`,
		`DELETE FROM gone_ids WHERE 'pending_device_' || id IN (SELECT key FROM server_config)`,
	}
	for _, peer := range []string{"gone_ids.id", "'deploy:' || gone_ids.id"} {
		steps = append(steps, `DELETE FROM gone_ids WHERE EXISTS (SELECT 1 FROM device_tokens t WHERE t.peer_id = `+peer+`
			AND t.status NOT IN ('revoked', 'expired') AND NOT COALESCE(`+tx.at("t.created_at")+` < until, FALSE))`)
	}
	if tx.there["peer.id"] {
		steps = append(steps, `DELETE FROM gone_ids WHERE EXISTS (SELECT 1 FROM peer p WHERE p.id = gone_ids.id
			AND NOT COALESCE(`+tx.at("p.created_at")+` < until, FALSE))`)
	}
	if tx.pg {
		steps = slices.Insert(steps, 2, `ANALYZE gone_ids`)
	}
	for _, step := range steps {
		if _, err := tx.exec(step); err != nil {
			return err
		}
	}
	ids, rows := map[string]bool{}, int64(0)
	for _, c := range movedColumns {
		if c.made == "" || !tx.there[c.table+"."+c.column] || !tx.there[c.table+"."+c.made] {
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

func sqliteIDTx(tx *sql.Tx, there map[string]bool) idTx {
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

func pgIDTx(ctx context.Context, tx pgx.Tx, there map[string]bool) idTx {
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
