package backup

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"modernc.org/sqlite"

	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// ImportResult is what ImportAllTables did: the tables it replaced, the
// names it left alone (no plain identifier, no such table, no list of
// rows) and one warning per table that failed.
type ImportResult struct {
	Restored []string
	Skipped  []string
	Warnings []string
	Access   AccessResult
}

// AccessResult is what a restore did with the access to the server
// (access.go).
type AccessResult struct {
	// SignedOut says every sign-in ended.
	SignedOut bool
	// Sessions are the ids of the console sessions that ended.
	Sessions []string
	// Compared says the backup was made on this server, so what ended here
	// since stays ended.
	Compared bool
	// Back are the accounts that had been deleted on this server: they are
	// back, disabled. BackOn are back and can sign in, as no administrator
	// is left who could enable them. OrgBack are those of organizations,
	// back without a password (accountsBack).
	Back, BackOn, OrgBack []string
}

// ImportAllTables puts a dump back (importAllTables of the old adapter).
// Each table of the dump that exists in the database is emptied and filled
// with the dumped rows; a table that fails is left as it was and the
// others go on. Only the columns the table has are written. Values are
// bound as the old console's driver bound them, so the database accepts
// and refuses what it did, but for a list in a json or jsonb column, which
// goes in as its JSON text.
//
// SQLite: foreign keys are off for the whole run, each table is replaced
// in a transaction of its own and rows are written with INSERT OR REPLACE.
// PostgreSQL: see replacePostgresTables.
//
// Every sign-in ends, and what was revoked, disabled or used here stays so
// (access.go): a table's part of that is in the transaction of its rows.
//
// An error is returned when the run stops before the end; on SQLite the
// tables up to that point are replaced, on PostgreSQL none is.
func ImportAllTables(ctx context.Context, db *store.DB, dump any) (ImportResult, error) {
	return importAllTables(ctx, db, dump, time.Now, nil, 0)
}

// importAllTables puts back the tables of the dump that keep takes, every
// table for a nil keep; the others are left as they are and not listed.
// account is the one of the person who restores (keepAccount), 0 for none.
func importAllTables(ctx context.Context, db *store.DB, dump any, now func() time.Time, keep func(table string) bool, account int64) (ImportResult, error) {
	res := ImportResult{Restored: []string{}, Skipped: []string{}, Warnings: []string{}}
	var tables any = branding.NewObject()
	if truthy(dump) {
		if t := prop(dump, "tables"); truthy(t) {
			tables = t
		}
	}
	live, err := liveTables(ctx, db)
	if err != nil {
		return res, err
	}

	var jobs []*tableJob
	for _, e := range entriesOf(tables) {
		if keep != nil && !keep(e.key) || neverRestored[e.key] {
			continue
		}
		rows, isList := e.value.([]any)
		if !isSafeIdent(e.key) || !live[e.key] || !isList {
			res.Skipped = append(res.Skipped, e.key)
			continue
		}
		cols, err := tableColumns(ctx, db, e.key)
		if err != nil {
			return res, fmt.Errorf("columns of %s: %w", e.key, err)
		}
		if e.key == "settings" {
			rows = withoutShareLogin(rows)
		}
		job := &tableJob{name: e.key, cols: cols, rows: rows}
		if db.IsPostgres() {
			if job.rules, err = columnRules(ctx, db, e.key); err != nil {
				return res, fmt.Errorf("columns of %s: %w", e.key, err)
			}
		}
		jobs = append(jobs, job)
	}
	if jobs, res.Skipped, err = auditRefsWithTheLog(ctx, db, live, jobs, res.Skipped); err != nil {
		return res, err
	}
	if err := keepHeldRecordings(ctx, db, live, jobs); err != nil {
		return res, err
	}
	billingInMinorUnits(jobs)

	if len(jobs) == 0 {
		return res, nil
	}

	here := originOfDump(ctx, db, live, tables)
	console := false
	res.Access.Compared = true
	for _, j := range jobs {
		console = console || !serverTables[j.name]
		res.Access.Compared = res.Access.Compared && here.of(j.name)
		j.here = here.of(j.name)
		if rule := accessRules[j.name]; rule != nil && !slices.ContainsFunc(rule.columns(), func(c string) bool { return j.cols[c] == "" }) {
			j.access = rule
		}
		if j.name == "users" && live["server_config"] {
			j.notes = notesOfDump(tables)
		} else if j.name == "server_config" {
			j.keep, j.skip = signOnNotes, isSignOnNote
		}
	}
	if console && here.console && account > 0 {
		if err := keepAccount(ctx, db, jobs, account); err != nil {
			return res, fmt.Errorf("read the account of the restore: %w", err)
		}
	}
	has := hasSignIns(ctx, db, live)
	endSignIns := func(tx *store.Tx) error {
		ended, err := endSignIns(ctx, runnerOf(tx), has, now(), console && !here.console)
		res.Access.Sessions = append(res.Access.Sessions, ended...)
		return err
	}

	if db.IsPostgres() {
		if err := replacePostgresTables(ctx, db, jobs, endSignIns); err != nil {
			return res, err
		}
	} else {
		// before the first table and after the last: no session of an old
		// account goes on when the run stops between two tables
		if err := db.InTx(ctx, endSignIns); err != nil {
			return res, err
		}
		if _, err := db.Exec(ctx, `PRAGMA foreign_keys = OFF`); err != nil {
			return res, fmt.Errorf("switch foreign keys off: %w", err)
		}
		defer func() { _, _ = db.Exec(context.WithoutCancel(ctx), `PRAGMA foreign_keys = ON`) }()
		done := map[*tableJob]bool{}
		for _, j := range jobs {
			if done[j] {
				continue
			}
			// a table and its unit go in one transaction
			unit := []*tableJob{j}
			if j.unit != nil {
				unit = append(unit, j.unit)
			}
			err := db.InTx(ctx, func(tx *store.Tx) error {
				for _, u := range unit {
					if err := u.noteAccess(ctx, tx); err != nil {
						return err
					}
					if _, err := tx.Exec(ctx, `DELETE FROM `+quoteIdent(u.name)+u.replaced()); err != nil {
						return err
					}
					if err := writeRows(ctx, tx, u); err != nil {
						return err
					}
					if err := u.applyAccess(ctx, tx); err != nil {
						return err
					}
				}
				return nil
			})
			for _, u := range unit {
				u.err, done[u] = err, true
			}
		}
		if err := db.InTx(ctx, endSignIns); err != nil {
			return res, err
		}
	}
	res.Access.SignedOut = true
	for _, j := range jobs {
		if j.err != nil {
			res.Warnings = append(res.Warnings, "Table "+j.name+": "+driverMessage(j.err))
			continue
		}
		for _, col := range sortedKeys(j.leftOut) {
			res.Warnings = append(res.Warnings, fmt.Sprintf("Table %s: %d rows without a value for %s left out", j.name, j.leftOut[col], col))
		}
		if j.unread != nil {
			res.Warnings = append(res.Warnings, "Table "+j.name+": what was revoked, disabled or used here since the backup could not be read and may work again: "+driverMessage(j.unread))
		}
		if j.name == "users" {
			res.Access.Back, res.Access.BackOn = j.back, j.backOn
		} else if len(j.back) > 0 {
			res.Access.OrgBack = j.back
		}
		if !j.emptied {
			res.Restored = append(res.Restored, j.name)
		}
	}
	return res, nil
}

// liveTables are the tables the database has.
func liveTables(ctx context.Context, db *store.DB) (map[string]bool, error) {
	names, err := readStrings(ctx, db, db.Pick(`SELECT name FROM sqlite_master WHERE type='table'`,
		`SELECT table_name FROM information_schema.tables
			WHERE table_schema = current_schema() AND table_type = 'BASE TABLE'`))
	if err != nil {
		return nil, fmt.Errorf("list tables: %w", err)
	}
	live := map[string]bool{}
	for _, n := range names {
		live[n] = true
	}
	return live, nil
}

// withoutShareLogin is the dumped rows of settings without the network
// share login of an older console (shareLoginSetting).
func withoutShareLogin(rows []any) []any {
	out := make([]any, 0, len(rows))
	for _, row := range rows {
		if key, _ := prop(row, "key").(string); key == shareLoginSetting {
			continue
		}
		out = append(out, row)
	}
	return out
}

// tableJob is a table of the dump to replace: its columns, the dumped
// rows and the error that left it as it was.
type tableJob struct {
	name string
	cols map[string]string
	// rules are what the columns take on PostgreSQL (columnRules)
	rules map[string]columnRule
	// leftOut counts the rows left out because a NOT NULL column without
	// a default had no value for them, by column
	leftOut map[string]int
	rows    []any
	err     error
	// access is what the table takes over from the rows there before, nil
	// for a table without access; here says the backup was made on this
	// server, unread why the rows could not be read, back and backOn which
	// accounts had been deleted (accountsBack)
	access *accessRule
	here   bool
	unread error
	back   []string
	backOn []string
	// notes are the backup's notes on the accounts' email addresses, nil for
	// another table than users, and keptNote the key of the one that stays
	// (bringNotes)
	notes    map[string]string
	keptNote string
	// keep is a condition on the rows that stay as they are: the restore
	// neither removes them nor writes dumped rows over them (skip says
	// which dumped rows those are). "" replaces every row.
	keep string
	skip func(row any) bool
	// unit is the table that is restored with this one or not at all
	unit *tableJob
	// emptied is a table the dump doesn't have that is emptied with its
	// unit; it isn't listed as restored
	emptied bool
}

// auditRefsWithTheLog makes audit_log and audit_refs one unit of a
// restore. The references name entries by their chain number, so they fit
// only the log they were written with: a dump with the log and without
// references (made before audit_refs existed) empties them, and
// references without their log are left out.
func auditRefsWithTheLog(ctx context.Context, db *store.DB, live map[string]bool, jobs []*tableJob, skipped []string) ([]*tableJob, []string, error) {
	var log, refs *tableJob
	for _, j := range jobs {
		switch j.name {
		case "audit_log":
			log = j
		case "audit_refs":
			refs = j
		}
	}
	switch {
	case log == nil && refs != nil:
		out := jobs[:0]
		for _, j := range jobs {
			if j != refs {
				out = append(out, j)
			}
		}
		return out, append(skipped, refs.name), nil
	case log != nil && refs == nil && live["audit_refs"]:
		cols, err := tableColumns(ctx, db, "audit_refs")
		if err != nil {
			return jobs, skipped, fmt.Errorf("columns of audit_refs: %w", err)
		}
		refs = &tableJob{name: "audit_refs", cols: cols, rows: []any{}, emptied: true}
		jobs = append(jobs, refs)
	}
	if log != nil && refs != nil {
		log.unit, refs.unit = refs, log
	}
	return jobs, skipped, nil
}

// replaced is the WHERE clause of the rows the restore replaces, "" for
// all of them.
func (j *tableJob) replaced() string {
	if j.keep == "" {
		return ""
	}
	return ` WHERE NOT (` + j.keep + `)`
}

// heldRecording is the condition of a recording under a legal hold
// (package console/recordings).
const heldRecording = `COALESCE(hold_ms, 0) > 0`

// keepHeldRecordings makes a restore leave the recordings under a legal
// hold as they are, with their pieces: a held recording outlives a
// restore of a backup made before it, or before its hold, and its hold
// stays. The others are replaced as usual.
func keepHeldRecordings(ctx context.Context, db *store.DB, live map[string]bool, jobs []*tableJob) error {
	if !live["recording_recordings"] {
		return nil
	}
	cols, err := tableColumns(ctx, db, "recording_recordings")
	if err != nil {
		return fmt.Errorf("columns of recording_recordings: %w", err)
	}
	if _, has := cols["hold_ms"]; !has {
		return nil
	}
	ids, err := readStrings(ctx, db, `SELECT id FROM recording_recordings WHERE `+heldRecording)
	if err != nil {
		return fmt.Errorf("held recordings: %w", err)
	}
	if len(ids) == 0 {
		return nil
	}
	held := map[string]bool{}
	for _, id := range ids {
		held[id] = true
	}
	dumped := func(key string) func(row any) bool {
		return func(row any) bool {
			v, ok := prop(row, key).(string)
			return ok && held[v]
		}
	}
	for _, j := range jobs {
		switch j.name {
		case "recording_recordings":
			j.keep, j.skip = heldRecording, dumped("id")
		case "recording_pieces":
			j.keep = `recording_id IN (SELECT id FROM recording_recordings WHERE ` + heldRecording + `)`
			j.skip = dumped("recording_id")
		}
	}
	return nil
}

// noteAccess keeps what the table knows of access that ended, before it is
// emptied.
func (j *tableJob) noteAccess(ctx context.Context, tx *store.Tx) error {
	if j.access == nil {
		return nil
	}
	j.unread = inSavepoint(ctx, tx, func() error { return j.access.note(ctx, runnerOf(tx), "") })
	return ctx.Err()
}

// applyAccess gives the restored rows what noteAccess kept.
func (j *tableJob) applyAccess(ctx context.Context, tx *store.Tx) error {
	if err := j.bringNotes(ctx, runnerOf(tx)); err != nil {
		return err
	}
	if j.access == nil || j.unread != nil {
		return nil
	}
	q := runnerOf(tx)
	if err := j.access.apply(ctx, q, j.here); err != nil {
		return err
	}
	if j.here && hasAccounts(j.name) {
		var err error
		if j.back, j.backOn, err = accountsBack(ctx, q, j.name); err != nil {
			return err
		}
	}
	if q.postgres {
		return nil // dropped by the commit
	}
	return q.run(ctx, `DROP TABLE `+j.access.before())
}

type entry struct {
	key   string
	value any
}

// entriesOf is Object.entries(v) for a value that is not null.
func entriesOf(v any) []entry {
	switch x := v.(type) {
	case *branding.Object:
		keys := x.Keys()
		out := make([]entry, 0, len(keys))
		for _, k := range keys {
			value, _ := x.Get(k)
			out = append(out, entry{k, value})
		}
		return out
	case []any:
		out := make([]entry, len(x))
		for i, item := range x {
			out[i] = entry{strconv.Itoa(i), item}
		}
		return out
	case string:
		keys, _ := objectKeys(x)
		out := make([]entry, len(keys))
		for i, k := range keys {
			out[i] = entry{k, nil}
		}
		return out
	}
	return nil
}

// tableColumns lists the columns of a table with their type: data_type of
// information_schema on PostgreSQL, the declared type on SQLite.
func tableColumns(ctx context.Context, db *store.DB, table string) (map[string]string, error) {
	cols := map[string]string{}
	if !db.IsPostgres() {
		rows, err := db.Query(ctx, `SELECT name, type FROM pragma_table_info(?)`, table)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var name, typ string
			if err := rows.Scan(&name, &typ); err != nil {
				return nil, err
			}
			cols[name] = strings.ToUpper(typ)
		}
		return cols, rows.Err()
	}
	rows, err := db.Query(ctx, `SELECT column_name, data_type FROM information_schema.columns
		WHERE table_schema = current_schema() AND table_name = ?`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var name, typ string
		if err := rows.Scan(&name, &typ); err != nil {
			return nil, err
		}
		cols[name] = typ
	}
	return cols, rows.Err()
}

func sqliteColumns(ctx context.Context, q store.Querier, table string) ([]string, error) {
	rows, err := q.Query(ctx, `SELECT name FROM pragma_table_info(?)`, table)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// writeRows writes the dumped rows of a table that was emptied. A list
// for a json or jsonb column is sent as its JSON text, as an object is
// (pgArg would make it an array literal, which JSON refuses).
func writeRows(ctx context.Context, tx *store.Tx, j *tableJob) error {
	j.leftOut = nil
	verb := "INSERT OR REPLACE INTO "
	if tx.Dialect() == store.Postgres {
		verb = "INSERT INTO "
	}
	for _, row := range j.rows {
		if j.skip != nil && j.skip(row) {
			continue
		}
		keys, err := objectKeys(row)
		if err != nil {
			return err
		}
		var names []string
		var values []any
		missing := ""
		for _, k := range keys {
			typ, has := j.cols[k]
			if !has || !isSafeIdent(k) {
				continue
			}
			v := prop(row, k)
			if text, ok := isBufferObject(v); ok {
				v = buffer(nodeBase64(text))
			}
			if tx.Dialect() != store.Postgres {
				v = sqliteValue(typ, v)
			}
			if rule, ok := j.rules[k]; ok {
				dumped := v
				var omit bool
				if v, omit = pgValue(rule, v); omit {
					continue
				}
				// an empty text, no null of the dump, in a NOT NULL column
				// without a default leaves the row out
				if text, isText := dumped.(string); isText && v == nil && strings.TrimSpace(text) == "" &&
					rule.notNull && !rule.hasDefault && missing == "" {
					missing = k
				}
			}
			names = append(names, quoteIdent(k))
			if list, isList := v.([]any); isList && (typ == "json" || typ == "jsonb") {
				v = branding.Stringify(list)
			}
			values = append(values, v)
		}
		if missing != "" {
			// PostgreSQL would refuse the row and with it the whole table
			if j.leftOut == nil {
				j.leftOut = map[string]int{}
			}
			j.leftOut[missing]++
			continue
		}
		if len(names) == 0 {
			continue
		}
		args, err := bindArgs(tx, len(names), values)
		if err != nil {
			return err
		}
		marks := strings.TrimSuffix(strings.Repeat("?, ", len(names)), ", ")
		query := verb + quoteIdent(j.name) + ` (` + strings.Join(names, ", ") + `) VALUES (` + marks + `)`
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			return err
		}
	}
	return nil
}

// replacePostgresTables replaces the tables of jobs in one transaction.
// It asks for session_replication_role = replica, which switches foreign
// keys and their cascades off for a superuser and is refused (and
// ignored) for anyone else. So that the restore holds for anyone else
// too, the tables are emptied children first and filled parents first, in
// the order of their foreign keys: no cascade removes restored rows and no
// child row comes before its parent. Each step of a table has its own
// savepoint: a table that cannot be emptied keeps its rows, and one whose
// rows fail gets its rows from before back (kept in a temporary table).
// With its rows, every sequence of a serial column of the table is moved
// to the column's largest value, so the next row gets a free id; a table
// whose sequence cannot be moved counts as failed. last runs before the
// commit; when it fails, nothing is replaced.
func replacePostgresTables(ctx context.Context, db *store.DB, jobs []*tableJob, last func(tx *store.Tx) error) error {
	order, err := parentsFirst(ctx, db, jobs)
	if err != nil {
		return err
	}
	return db.InTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(ctx, `SAVEPOINT replica`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SET LOCAL session_replication_role = 'replica'`); err != nil {
			if _, err := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT replica`); err != nil {
				return err
			}
		}
		kept := func(i int) string { return "backup_kept_" + strconv.Itoa(i) }
		at := map[*tableJob]int{}
		for i, j := range order {
			at[j] = i
		}
		// A unit (audit_log with audit_refs) is replaced whole or not at
		// all: its two deletes in one savepoint, at the place of its child
		// in the order (audit_log goes before the accounts it names, whose
		// delete would empty its user_id), and its two writes in one
		// savepoint, at the place of its last member (after the accounts
		// are back). When the writes fail, both tables get their rows back
		// in one savepoint; when that fails too the restore stops and
		// nothing of it is kept, so a unit never ends up half replaced.
		unitOf := func(j *tableJob) []*tableJob {
			if j.unit == nil {
				return []*tableJob{j}
			}
			if at[j] < at[j.unit] {
				return []*tableJob{j, j.unit}
			}
			return []*tableJob{j.unit, j}
		}
		save := func(unit []*tableJob) error {
			for _, u := range unit {
				if err := u.noteAccess(ctx, tx); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `CREATE TEMP TABLE `+kept(at[u])+` ON COMMIT DROP AS SELECT * FROM `+quoteIdent(u.name)+u.replaced()); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `DELETE FROM `+quoteIdent(u.name)+u.replaced()); err != nil {
					return err
				}
			}
			return nil
		}
		fail := func(unit []*tableJob, err error) {
			unit[0].err = err
			for _, u := range unit[1:] {
				u.err = fmt.Errorf("left as it was, as %s could not be restored: %w", unit[0].name, err)
			}
		}
		saved := map[*tableJob]bool{}
		for i := len(order) - 1; i >= 0; i-- {
			j := order[i]
			if saved[j] {
				continue
			}
			unit := unitOf(j)
			for _, u := range unit {
				saved[u] = true
			}
			if err := inSavepoint(ctx, tx, func() error { return save(unit) }); err != nil {
				fail(unit, err)
			}
		}
		for _, j := range order {
			unit := unitOf(j)
			if unit[len(unit)-1] != j || j.err != nil || unit[0].err != nil {
				continue // a unit is written at its last member
			}
			err := inSavepoint(ctx, tx, func() error {
				for _, u := range unit {
					if err := writeRows(ctx, tx, u); err != nil {
						return fmt.Errorf("%s: %w", u.name, err)
					}
					if err := moveSequences(ctx, tx, u.name); err != nil {
						return fmt.Errorf("%s: %w", u.name, err)
					}
					if err := u.applyAccess(ctx, tx); err != nil {
						return fmt.Errorf("%s: %w", u.name, err)
					}
				}
				return nil
			})
			if err == nil {
				continue
			}
			fail(unit, err)
			if rerr := inSavepoint(ctx, tx, func() error {
				for _, u := range unit {
					if _, err := tx.Exec(ctx, `INSERT INTO `+quoteIdent(u.name)+` SELECT * FROM `+kept(at[u])); err != nil {
						return err
					}
				}
				return nil
			}); rerr != nil {
				return fmt.Errorf("put back %s after a failed restore: %w", unit[0].name, errors.Join(err, rerr))
			}
		}
		return last(tx)
	})
}

// inSavepoint runs fn in a savepoint, which is rolled back when fn fails,
// so that the transaction goes on.
func inSavepoint(ctx context.Context, tx *store.Tx, fn func() error) error {
	if _, err := tx.Exec(ctx, `SAVEPOINT backup_table`); err != nil {
		return err
	}
	if err := fn(); err != nil {
		if _, rerr := tx.Exec(ctx, `ROLLBACK TO SAVEPOINT backup_table`); rerr != nil {
			return errors.Join(err, rerr)
		}
		_, _ = tx.Exec(ctx, `RELEASE SAVEPOINT backup_table`)
		return err
	}
	_, err := tx.Exec(ctx, `RELEASE SAVEPOINT backup_table`)
	return err
}

// parentsFirst orders the tables of jobs so that a table comes after the
// tables its foreign keys point to (pg_constraint), and otherwise in the
// order of the dump. When the tables left all wait for each other (keys
// in a circle), the first of them comes next.
func parentsFirst(ctx context.Context, db *store.DB, jobs []*tableJob) ([]*tableJob, error) {
	rows, err := db.Query(ctx, `SELECT c.relname, p.relname FROM pg_constraint k
		JOIN pg_class c ON c.oid = k.conrelid
		JOIN pg_class p ON p.oid = k.confrelid
		WHERE k.contype = 'f' AND c.relnamespace = current_schema()::regnamespace`)
	if err != nil {
		return nil, fmt.Errorf("read the foreign keys: %w", err)
	}
	defer rows.Close()
	parents := map[string][]string{}
	for rows.Next() {
		var child, parent string
		if err := rows.Scan(&child, &parent); err != nil {
			return nil, err
		}
		if child != parent {
			parents[child] = append(parents[child], parent)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the foreign keys: %w", err)
	}
	waiting := map[string]bool{}
	for _, j := range jobs {
		waiting[j.name] = true
	}
	ready := func(j *tableJob) bool {
		for _, p := range parents[j.name] {
			if waiting[p] {
				return false
			}
		}
		return true
	}
	order := make([]*tableJob, 0, len(jobs))
	for len(order) < len(jobs) {
		var next *tableJob
		for _, j := range jobs {
			if !waiting[j.name] {
				continue
			}
			if next == nil {
				next = j
			}
			if ready(j) {
				next = j
				break
			}
		}
		order = append(order, next)
		waiting[next.name] = false
	}
	return order, nil
}

// moveSequences sets the sequence of each serial column of a table to the
// column's largest value. A table without rows leaves it as it is.
func moveSequences(ctx context.Context, tx *store.Tx, table string) error {
	rows, err := tx.Query(ctx, `SELECT a.attname, pg_get_serial_sequence(quote_ident(c.relname), a.attname)
		FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid
		WHERE c.relname = ? AND c.relnamespace = current_schema()::regnamespace
			AND a.attnum > 0 AND NOT a.attisdropped
			AND pg_get_serial_sequence(quote_ident(c.relname), a.attname) IS NOT NULL`, table)
	if err != nil {
		return fmt.Errorf("find the sequences of %s: %w", table, err)
	}
	type serial struct{ column, sequence string }
	var serials []serial
	for rows.Next() {
		var s serial
		if err := rows.Scan(&s.column, &s.sequence); err != nil {
			rows.Close()
			return err
		}
		serials = append(serials, s)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, s := range serials {
		col := quoteIdent(s.column)
		// setval of NULL, the MAX of an empty table, changes nothing
		if _, err := tx.Exec(ctx, `SELECT setval(?::regclass, MAX(`+col+`)) FROM `+quoteIdent(table), s.sequence); err != nil {
			return fmt.Errorf("move the sequence of %s.%s: %w", table, s.column, err)
		}
	}
	return nil
}

// bindArgs binds values for a statement with n placeholders the way the
// driver of the database did.
func bindArgs(db store.Querier, n int, values []any) ([]any, error) {
	if db.Dialect() == store.Postgres {
		args := make([]any, len(values))
		for i, v := range values {
			args[i] = pgArg(v)
		}
		return args, nil
	}
	return sqliteArgs(n, values...)
}

// driverMessage is err.message of a driver error as the old console saw
// it: the server's message on PostgreSQL, sqlite3_errmsg on SQLite, the
// text of a JavaScript error otherwise.
func driverMessage(err error) string {
	var se *sqlite.Error
	if errors.As(err, &se) {
		msg := strings.TrimSuffix(se.Error(), " (SQLITE_BUSY)")
		msg = strings.TrimSuffix(msg, " ("+strconv.Itoa(se.Code())+")")
		if i := strings.Index(msg, ": "); i >= 0 {
			msg = msg[i+2:]
		}
		return msg
	}
	return errorText(err)
}

// sortedKeys are the keys of m in order.
func sortedKeys(m map[string]int) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
