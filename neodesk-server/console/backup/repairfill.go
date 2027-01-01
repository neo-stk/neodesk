package backup

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// ErrNothingEmptied refuses to fill tables when no repair emptied any.
var ErrNothingEmptied = errors.New("no repair left empty tables")

// ErrOtherServer refuses a backup of another server: its rows would hang on
// the wrong accounts and devices.
var ErrOtherServer = errors.New("the backup was made on another server")

// ErrMadeAfterRepair refuses a backup that holds the tables empty.
var ErrMadeAfterRepair = errors.New("the backup was made after the repair")

// FilledTable is a table FillEmptied brought rows back to.
type FilledTable struct {
	Table string `json:"table"`
	// Added are the rows that came back; Kept are those of the backup that
	// were left out, as the table has another row in their place.
	Added int `json:"added_count"`
	Kept  int `json:"kept_count"`
}

// FillResult is what FillEmptied did.
type FillResult struct {
	Tables   []FilledTable
	Warnings []string
}

// DatabaseFile is the SQLite file of the server, "" on PostgreSQL.
func (s *Service) DatabaseFile() string {
	if s.o.Store == nil || s.o.Store.IsPostgres() {
		return ""
	}
	return s.paths().goDB
}

// FillEmptied brings the rows of a backup back into the tables a repair
// emptied (RepairState.Unfilled). Everything else stays as it is, and so
// does every row written since the repair: only rows the table doesn't have
// are added. Nobody is signed out, as nothing about the access changes.
func (s *Service) FillEmptied(ctx context.Context, buf []byte) (FillResult, error) {
	var res FillResult
	path := s.DatabaseFile()
	if path == "" {
		return res, ErrNothingEmptied
	}
	state, err := ReadRepairState(path)
	if err != nil {
		return res, err
	}
	if state == nil || len(state.Unfilled) == 0 {
		return res, ErrNothingEmptied
	}
	v := s.ValidateFullBackup(buf)
	if len(v.Errors) > 0 {
		return res, &ErrInvalidArchive{Errors: v.Errors}
	}
	raw, _ := v.Files.Get("console/data.json")
	dump, err := branding.ParseJSON(raw)
	if err != nil {
		return res, &ErrInvalidArchive{Errors: []string{"console/data.json: " + driverMessage(err)}}
	}
	tables := branding.Field(dump, "tables")
	db := s.o.Store
	live, err := liveTables(ctx, db)
	if err != nil {
		return res, err
	}
	if here := originOfDump(ctx, db, live, tables); !here.console && !here.server {
		return res, ErrOtherServer
	}
	// A comment comes before its ticket, or without it
	if _, err := db.Exec(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
		return res, fmt.Errorf("switch foreign keys off: %w", err)
	}
	defer func() { _, _ = db.Exec(context.WithoutCancel(ctx), `PRAGMA foreign_keys = ON`) }()
	created := createdOf(v.Manifest)
	if !slices.ContainsFunc(state.Unfilled, func(table string) bool { return state.heldRows(table, created) }) {
		return res, ErrMadeAfterRepair
	}
	for _, table := range slices.Clone(state.Unfilled) {
		if !state.heldRows(table, created) {
			res.Warnings = append(res.Warnings, "Table "+table+": empty in this backup, which was made after the repair")
			continue
		}
		rows, listed := branding.Field(tables, table).([]any)
		if !listed {
			res.Warnings = append(res.Warnings, "Table "+table+": not in this backup")
			continue
		}
		// what a table is sorted as decides, not what the file says
		if repairTables[table] != repairFill || !live[table] {
			continue
		}
		cols, err := tableColumns(ctx, db, table)
		if err != nil {
			return res, err
		}
		filled := FilledTable{Table: table}
		job := &tableJob{name: table, cols: cols, rows: rows}
		if table == "audit_log" {
			if job.skip, err = prunedEntries(ctx, db); err != nil {
				return res, err
			}
		}
		if err := db.InTx(ctx, func(tx *store.Tx) error { return addRows(ctx, tx, job, &filled) }); err != nil {
			res.Warnings = append(res.Warnings, "Table "+table+": "+driverMessage(err))
			continue
		}
		res.Tables = append(res.Tables, filled)
		state.filled(table)
	}
	return res, SaveRepairState(path, *state)
}

// prunedEntries skips the audit entries of a backup that the retention has
// deleted here since: they stay gone.
func prunedEntries(ctx context.Context, db *store.DB) (func(row any) bool, error) {
	var anchor float64
	if err := db.QueryRow(ctx, `SELECT COALESCE(MAX(anchor_seq), 0) FROM audit_chain WHERE id = 1`).Scan(&anchor); err != nil {
		return nil, fmt.Errorf("where the retention left the audit log: %w", err)
	}
	return func(row any) bool {
		seq, ok := branding.Field(row, "chain_seq").(float64)
		return ok && seq <= anchor
	}, nil
}

// addRows adds the dumped rows a table doesn't have. A row whose key or
// another unique value is taken stays out, and counts when it isn't the
// same row.
func addRows(ctx context.Context, tx *store.Tx, j *tableJob, filled *FilledTable) error {
	for _, row := range j.rows {
		if j.skip != nil && j.skip(row) {
			continue
		}
		keys, err := objectKeys(row)
		if err != nil {
			return err
		}
		var names, same []string
		var values []any
		for _, k := range keys {
			typ, has := j.cols[k]
			if !has || !isSafeIdent(k) {
				continue
			}
			v := branding.Field(row, k)
			if text, ok := isBufferObject(v); ok {
				raw, err := base64.StdEncoding.DecodeString(text)
				if err != nil {
					return fmt.Errorf("column %s: %w", k, err)
				}
				v = buffer(raw)
			}
			names = append(names, quoteIdent(k))
			same = append(same, quoteIdent(k)+" IS ?")
			values = append(values, sqliteValue(typ, v))
		}
		if len(names) == 0 {
			continue
		}
		args, err := bindArgs(tx, len(names), values)
		if err != nil {
			return err
		}
		marks := strings.TrimSuffix(strings.Repeat("?, ", len(names)), ", ")
		res, err := tx.Exec(ctx, `INSERT OR IGNORE INTO `+quoteIdent(j.name)+` (`+strings.Join(names, ", ")+`) VALUES (`+marks+`)`, args...)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n > 0 {
			filled.Added++
			continue
		}
		found, err := store.Exists(ctx, tx, `SELECT 1 FROM `+quoteIdent(j.name)+` WHERE `+strings.Join(same, " AND "), args...)
		if err != nil {
			return err
		}
		if !found {
			filled.Kept++
		}
	}
	return nil
}
