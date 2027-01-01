package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/sqliteuri"
)

// The repair of a SQLite database with tables that can't be read.
//
// The Backups page or neodesk-server repair-database asks for it with a
// request file next to the database (RequestRepair). The next start carries
// it out before anything opens the database, so nothing is written
// meanwhile (RepairDatabase): in a copy of the file the damaged tables leave
// the schema and are made again, empty, and SQLite writes a new file from
// that. Only a new file that passes the integrity check takes the place of
// the old one, which stays next to it until somebody deletes it.
//
// What happened is in a file next to the database too (RepairState), not in
// the database: a backup never holds it, and it is there when the repair
// failed.

const (
	repairRequestSuffix = ".repair-request"
	repairStateSuffix   = ".repair-state"
	repairWorkSuffix    = ".repair-work"
	repairNewSuffix     = ".repair-new"
	// DamagedSuffix and the time are added to DB_PATH for the file a repair
	// replaced. The Docker manager's backup of the volumes leaves these files
	// out by this name (install/neodesk-docker.sh).
	DamagedSuffix = ".damaged-"
	// repairSpare is the room a repair leaves free on the disk.
	repairSpare = 64 << 20
)

// RepairRequest is what somebody agreed to.
type RepairRequest struct {
	// Tables are the damaged tables that may be emptied. When another one
	// is damaged by then, nothing is changed.
	Tables []string `json:"tables"`
	// UserID and IP are for the audit entry; By names who asked when it was
	// not an account of the console.
	UserID int64  `json:"user_id,omitempty"`
	IP     string `json:"ip,omitempty"`
	By     string `json:"by,omitempty"`
}

// RepairState is the outcome of the last repair, and what is left of it.
type RepairState struct {
	RepairRequest
	At time.Time `json:"at"`
	// Error is why the last repair changed nothing, "" when it worked.
	Error string `json:"error,omitempty"`
	// Emptied are the tables the repair emptied, Rebuilt those of which
	// only an index was damaged: they lost nothing.
	Emptied []string `json:"emptied,omitempty"`
	Rebuilt []string `json:"rebuilt,omitempty"`
	// Unfilled are the emptied tables no restore has filled yet.
	Unfilled []string `json:"unfilled,omitempty"`
	// Since is when each of Unfilled was emptied: two repairs can have
	// left some.
	Since map[string]time.Time `json:"since,omitempty"`
	// Kept is the damaged file, "" once it is deleted.
	Kept string `json:"kept,omitempty"`
	// Audited says that the audit log has the entry of this repair.
	Audited bool `json:"audited,omitempty"`
}

// ErrRepairRefused is the error of a repair that would empty a table it must
// not empty.
type ErrRepairRefused struct{ Tables []string }

func (e *ErrRepairRefused) Error() string {
	return "a repair doesn't empty " + strings.Join(e.Tables, ", ") + ", because the server needs what is in there: restore a backup on a new server"
}

// ErrRepairNoSpace is the error of a repair without room on the disk.
type ErrRepairNoSpace struct {
	Dir        string
	Need, Free int64
}

// Missing is how much more has to be free.
func (e *ErrRepairNoSpace) Missing() int64 { return e.Need - e.Free }

func (e *ErrRepairNoSpace) Error() string {
	size := humanize.System(time.UTC)
	return fmt.Sprintf("the repair needs %s in %s and %s are free: %s are missing", size.Bytes(e.Need), e.Dir, size.Bytes(e.Free), size.Bytes(e.Missing()))
}

// RepairRoom says whether the disk has room for a repair: for the copy it
// works on and for the new file.
func RepairRoom(dbPath string, free func(dir string) (int64, error)) error {
	size, err := filesSize(dbPath)
	if err != nil {
		return err
	}
	dir := filepath.Dir(dbPath)
	have, err := free(dir)
	if err != nil {
		return fmt.Errorf("the free space of %s: %w", dir, err)
	}
	if need := 2*size + repairSpare; have < need {
		return &ErrRepairNoSpace{Dir: dir, Need: need, Free: have}
	}
	return nil
}

// filesSize is the size of a database with its -wal file.
func filesSize(path string) (int64, error) {
	var size int64
	for _, suffix := range []string{"", "-wal"} {
		info, err := os.Stat(path + suffix)
		if suffix != "" && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, err
		}
		size += info.Size()
	}
	return size, nil
}

// DatabaseSize is the size of a database with its -wal file, 0 when it can't
// be read.
func DatabaseSize(path string) int64 {
	size, _ := filesSize(path)
	return size
}

// RequestRepair asks the next start of the server for a repair.
func RequestRepair(dbPath string, req RepairRequest) error {
	if refused := RepairRefuses(req.Tables); len(refused) > 0 {
		return &ErrRepairRefused{Tables: refused}
	}
	return writeBeside(dbPath, repairRequestSuffix, req)
}

// writeBeside writes v as JSON into the file dbPath + suffix, for the owner
// of the database alone: a command run as root leaves it to the server.
func writeBeside(dbPath, suffix string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(dbPath), "."+filepath.Base(dbPath)+".*")
	if err != nil {
		return err
	}
	_, err = f.Write(raw)
	err = errors.Join(err, f.Sync(), f.Close(), ownedLike(dbPath, f.Name()))
	if err == nil {
		err = os.Rename(f.Name(), dbPath+suffix)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

func readBeside(dbPath, suffix string, v any) (bool, error) {
	raw, err := os.ReadFile(dbPath + suffix)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(raw, v)
}

// ReadRepairState is the outcome of the last repair, nil when there is none.
func ReadRepairState(dbPath string) (*RepairState, error) {
	var state RepairState
	found, err := readBeside(dbPath, repairStateSuffix, &state)
	if err != nil || !found {
		return nil, err
	}
	return &state, nil
}

// SaveRepairState writes the state, or removes it when nothing is left of
// the repair.
func SaveRepairState(dbPath string, state RepairState) error {
	if state.Audited && state.Error == "" && state.Kept == "" && len(state.Unfilled) == 0 {
		if err := os.Remove(dbPath + repairStateSuffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	return writeBeside(dbPath, repairStateSuffix, state)
}

// DeleteDamagedFile deletes the damaged file a repair kept.
func DeleteDamagedFile(dbPath string) error {
	state, err := ReadRepairState(dbPath)
	if err != nil || state == nil || state.Kept == "" {
		return err
	}
	// the name comes from a file: only what a repair of this database kept
	if filepath.Dir(state.Kept) != filepath.Dir(dbPath) || !strings.HasPrefix(filepath.Base(state.Kept), filepath.Base(dbPath)+DamagedSuffix) {
		return fmt.Errorf("%s is no file of a repair", state.Kept)
	}
	if err := removeDatabase(state.Kept); err != nil {
		return err
	}
	state.Kept = ""
	return SaveRepairState(dbPath, *state)
}

// removeDatabase removes a SQLite file with its -wal and -shm files.
func removeDatabase(path string) error {
	var errs []error
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// RepairDatabase carries out the repair that was asked for. It has to run at
// the start, before anything opens dbPath. state is nil when nobody asked.
// When the repair fails dbPath is as it was, and state says why.
func RepairDatabase(ctx context.Context, dbPath string, now time.Time, free func(dir string) (int64, error)) (state *RepairState, err error) {
	var req RepairRequest
	found, err := readBeside(dbPath, repairRequestSuffix, &req)
	if !found && err == nil {
		return nil, nil
	}
	// once: a start that ends in the middle isn't repeated forever
	if rmErr := os.Remove(dbPath + repairRequestSuffix); rmErr != nil {
		return nil, fmt.Errorf("take the request: %w", rmErr)
	}
	if err != nil {
		return nil, fmt.Errorf("read the request: %w", err)
	}
	before, _ := ReadRepairState(dbPath)
	state = &RepairState{RepairRequest: req, At: now.UTC()}
	if err := repair(ctx, dbPath, state, free); err != nil {
		state.Error = strings.Join(strings.Fields(err.Error()), " ")
		// what an earlier repair left is still there
		if before != nil {
			state.Unfilled, state.Kept, state.Since = before.Unfilled, before.Kept, map[string]time.Time{}
			for _, table := range before.Unfilled {
				state.Since[table] = before.emptiedAt(table)
			}
		}
		return state, errors.Join(err, SaveRepairState(dbPath, *state))
	}
	state.Since = map[string]time.Time{}
	for _, table := range state.Unfilled {
		state.Since[table] = state.At
	}
	if before != nil {
		for _, table := range before.Unfilled {
			// emptied again before it was filled: the rows are those from
			// before the first time
			state.Since[table] = before.emptiedAt(table)
			if !slices.Contains(state.Unfilled, table) {
				state.Unfilled = append(state.Unfilled, table)
			}
		}
	}
	return state, SaveRepairState(dbPath, *state)
}

func repair(ctx context.Context, dbPath string, state *RepairState, free func(dir string) (int64, error)) error {
	if err := RepairRoom(dbPath, free); err != nil {
		return err
	}
	work, made := dbPath+repairWorkSuffix, dbPath+repairNewSuffix
	clean := func() error { return errors.Join(removeDatabase(work), removeDatabase(made)) }
	if err := clean(); err != nil {
		return fmt.Errorf("remove the files of an earlier repair: %w", err)
	}
	defer func() { _ = clean() }()
	for _, suffix := range []string{"", "-wal"} {
		if err := copyPrivate(dbPath+suffix, work+suffix); err != nil && (suffix == "" || !errors.Is(err, fs.ErrNotExist)) {
			return fmt.Errorf("copy the database: %w", err)
		}
	}

	damage, err := FindDamage(ctx, work)
	if err != nil {
		return err
	}
	if refused := RepairRefuses(damage.Unreadable); len(refused) > 0 {
		return &ErrRepairRefused{Tables: refused}
	}
	for _, table := range damage.Unreadable {
		if !slices.Contains(state.Tables, table) {
			return fmt.Errorf("%s is damaged too, and nobody agreed to empty it", table)
		}
	}
	if len(damage.Unreadable)+len(damage.Index) == 0 {
		return errors.New("no table is damaged any more")
	}
	if err := rebuildTables(ctx, work, damage, state.At); err != nil {
		return err
	}
	if err := writeNewFile(ctx, work, made); err != nil {
		return err
	}
	if err := ownedLike(dbPath, made); err != nil {
		return fmt.Errorf("the rights of the new file: %w", err)
	}

	keep := dbPath + DamagedSuffix + state.At.Format("20060102-150405")
	if err := swapIn(dbPath, made, keep); err != nil {
		return err
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		_ = os.Chmod(keep+suffix, 0o600)
	}
	state.Emptied, state.Rebuilt, state.Kept = damage.Unreadable, damage.Index, keep
	for _, table := range damage.Unreadable {
		if repairTables[table] == repairFill {
			state.Unfilled = append(state.Unfilled, table)
		}
	}
	return nil
}

// Damage are the damaged tables of a database.
type Damage struct {
	// Unreadable are tables whose rows can't all be read; Index are those
	// whose rows can, but an index of theirs is damaged.
	Unreadable, Index []string
}

// FindDamage reads every table of the SQLite file at path and checks its
// indexes. An error means the damage is where no repair helps: the schema or
// SQLite's own tables.
func FindDamage(ctx context.Context, path string) (Damage, error) {
	var out Damage
	db, err := openAlone(path)
	if err != nil {
		return out, err
	}
	defer db.Close()
	tables, err := schemaNames(ctx, db)
	if err != nil {
		return out, fmt.Errorf("the list of the tables is damaged, which a repair can't help: %w", err)
	}
	if _, err := readTable(ctx, db, "sqlite_sequence"); err != nil && store.IsDamaged(err) {
		return out, fmt.Errorf("the counters of the tables are damaged, which a repair can't help: %w", err)
	}
	for _, table := range tables {
		if _, err := readTable(ctx, db, table); store.IsDamaged(err) {
			out.Unreadable = append(out.Unreadable, table)
			continue
		} else if err != nil {
			return out, fmt.Errorf("read %s: %w", table, err)
		}
		var answer string
		if err := db.QueryRowContext(ctx, `PRAGMA integrity_check(`+quoteIdent(table)+`)`).Scan(&answer); err != nil && !store.IsDamaged(err) {
			return out, fmt.Errorf("check %s: %w", table, err)
		} else if err != nil || answer != "ok" {
			out.Index = append(out.Index, table)
		}
	}
	slices.SortFunc(out.Unreadable, coreFirst)
	return out, nil
}

// openAlone opens a SQLite file with one connection, which keeps what a
// PRAGMA sets.
func openAlone(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", sqliteuri.File(path, ""))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func schemaNames(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// readTable reads every row of a table from the table itself, not from an
// index, and counts them.
func readTable(ctx context.Context, db *sql.DB, table string) (int64, error) {
	rows, err := db.QueryContext(ctx, `SELECT * FROM `+quoteIdent(table)+` NOT INDEXED`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return 0, err
	}
	values := make([]sql.RawBytes, len(cols))
	into := make([]any, len(cols))
	for i := range values {
		into[i] = &values[i]
	}
	var n int64
	for rows.Next() {
		if err := rows.Scan(into...); err != nil {
			return n, err
		}
		n++
	}
	return n, rows.Err()
}

// rebuildTables makes the damaged tables of the file work again: those that
// can't be read are empty then, the others get their rows back. Dropping
// them would read them, so their entries leave the schema by hand. The
// counters of their ids (sqlite_sequence) stay.
func rebuildTables(ctx context.Context, work string, damage Damage, at time.Time) error {
	tables := slices.Concat(damage.Unreadable, damage.Index)
	db, err := openAlone(work)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	type object struct{ kind, sql string }
	var objects []object
	for _, table := range tables {
		rows, err := db.QueryContext(ctx, `SELECT type, sql FROM sqlite_master WHERE tbl_name = ? AND sql IS NOT NULL`, table)
		if err != nil {
			return err
		}
		for rows.Next() {
			var o object
			if err := rows.Scan(&o.kind, &o.sql); err != nil {
				rows.Close()
				return err
			}
			objects = append(objects, o)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if slices.Contains(damage.Unreadable, table) {
			if err := keepsItsNumbers(ctx, db, table); err != nil {
				return err
			}
		}
	}
	run := func(statements ...string) error {
		for _, s := range statements {
			if _, err := db.ExecContext(ctx, s); err != nil {
				return err
			}
		}
		return nil
	}
	if err := run(`PRAGMA writable_schema = ON`); err != nil {
		return err
	}
	for _, table := range tables {
		if _, err := db.ExecContext(ctx, `DELETE FROM sqlite_master WHERE tbl_name = ?`, table); err != nil {
			return fmt.Errorf("take %s out of the schema: %w", table, err)
		}
	}
	// a new connection reads the schema again
	if err := errors.Join(run(`PRAGMA writable_schema = OFF`), db.Close()); err != nil {
		return err
	}
	if db, err = openAlone(work); err != nil {
		return err
	}
	if err := run(`PRAGMA foreign_keys = OFF`); err != nil {
		return err
	}
	make := func(kind string) error {
		for _, o := range objects {
			if o.kind == kind {
				if err := run(o.sql); err != nil {
					return fmt.Errorf("make a damaged table again: %w", err)
				}
			}
		}
		return nil
	}
	if err := make("table"); err != nil {
		return err
	}
	if len(damage.Index) > 0 {
		if _, err := db.ExecContext(ctx, `ATTACH DATABASE ? AS damaged`, strings.TrimSuffix(work, repairWorkSuffix)); err != nil {
			return fmt.Errorf("open the damaged file: %w", err)
		}
		for _, table := range damage.Index {
			t := quoteIdent(table)
			if err := run(`INSERT INTO main.` + t + ` SELECT * FROM damaged.` + t + ` NOT INDEXED`); err != nil {
				return fmt.Errorf("fill %s again: %w", table, err)
			}
		}
		if err := run(`DETACH DATABASE damaged`); err != nil {
			return err
		}
	}
	if err := errors.Join(make("index"), make("trigger")); err != nil {
		return err
	}
	if slices.Contains(damage.Unreadable, "audit_log") {
		return auditlog.NoteGap(ctx, db, at.UnixMilli())
	}
	return nil
}

// keepsItsNumbers fails for a table that would give the ids of its lost rows
// again: one whose whole-number key has no counter (keyedByOthers).
func keepsItsNumbers(ctx context.Context, db *sql.DB, table string) error {
	if slices.Contains(keyedByOthers, table) {
		return nil
	}
	var numbered, counted int
	err := db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM pragma_table_info(?1) WHERE pk = 1 AND UPPER(type) = 'INTEGER')
			* (SELECT COUNT(*) = 1 FROM pragma_table_info(?1) WHERE pk > 0),
		(SELECT UPPER(sql) LIKE '%AUTOINCREMENT%' FROM sqlite_master WHERE type = 'table' AND name = ?1)`, table).Scan(&numbered, &counted)
	if err != nil {
		return err
	}
	if numbered == 1 && counted == 0 {
		return fmt.Errorf("a new row of %s would get the number of a lost one: restore a backup on a new server", table)
	}
	return nil
}

// writeNewFile lets SQLite write the file at work anew and checks the result
// against it.
func writeNewFile(ctx context.Context, work, made string) error {
	from, err := openAlone(work)
	if err != nil {
		return err
	}
	defer from.Close()
	if _, err := from.ExecContext(ctx, `VACUUM INTO ?`, made); err != nil {
		return fmt.Errorf("write the new file: %w", err)
	}
	if err := checkSQLite(ctx, made); err != nil {
		return fmt.Errorf("the new file: %w", err)
	}
	to, err := openAlone(made)
	if err != nil {
		return err
	}
	defer to.Close()
	for _, query := range []string{
		`SELECT COALESCE(group_concat(type || ' ' || name, ', '), '') FROM (SELECT type, name FROM sqlite_master ORDER BY type, name)`,
		`SELECT COALESCE(group_concat(name || ' ' || seq, ', '), '') FROM (SELECT name, seq FROM sqlite_sequence ORDER BY name)`,
	} {
		var want, got string
		if err := errors.Join(from.QueryRowContext(ctx, query).Scan(&want), to.QueryRowContext(ctx, query).Scan(&got)); err != nil {
			return fmt.Errorf("compare the new file: %w", err)
		}
		if got != want {
			return errors.New("the new file lacks something of the old one")
		}
	}
	return nil
}

// copyPrivate copies a file for the owner alone.
func copyPrivate(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Sync(), out.Close())
}
