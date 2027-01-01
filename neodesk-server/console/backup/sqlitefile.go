package backup

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	gosrvdb "github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/sqliteuri"
)

// The SQLite file of an install (DB_PATH) is open while the console runs,
// with its last writes in the -wal file next to it. A backup copies it
// with VACUUM INTO, which gives one consistent file with what the WAL
// holds. A restore never writes over it: it checks the archive's file and
// leaves it next to it as DB_PATH + RestoredSuffix, and the next start
// puts that file in place before anything opens the database and keeps
// the old one (SwapInRestoredDatabase).

// RestoredSuffix is added to DB_PATH for the server database a restore
// left for the next start.
const RestoredSuffix = ".restored"

// BeforeRestoreSuffix is added to DB_PATH for the database the swap
// replaced, kept with its -wal and -shm files.
const BeforeRestoreSuffix = ".before-restore"

// copyFolder names the folders of the copies beside the database.
const copyFolder = ".neodesk-backup-"

// copySQLite returns a copy of the open SQLite database, made with VACUUM
// INTO in a folder of its own: below the system's temporary folder, or
// beside the database (dbPath) when that one has no room, as where it lies
// in memory.
func copySQLite(ctx context.Context, db *store.DB, dbPath string) ([]byte, error) {
	beside := filepath.Dir(dbPath)
	removeOldCopies(beside)
	data, err := copySQLiteBelow(ctx, db, "", "neodesk-backup-")
	if err == nil || ctx.Err() != nil {
		return data, err
	}
	data, besideErr := copySQLiteBelow(ctx, db, beside, copyFolder)
	if besideErr != nil {
		first, second := driverMessage(err), driverMessage(besideErr)
		if first == second {
			return nil, fmt.Errorf("copy into %s and beside the database: %s", os.TempDir(), first)
		}
		return nil, fmt.Errorf("copy into %s: %s; beside the database: %s", os.TempDir(), first, second)
	}
	return data, nil
}

// copySQLiteBelow is copySQLite in one folder; "" is the temporary one.
func copySQLiteBelow(ctx context.Context, db *store.DB, parent, prefix string) ([]byte, error) {
	dir, err := os.MkdirTemp(parent, prefix)
	if err != nil {
		return nil, fmt.Errorf("make a folder for the database copy: %w", err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "db.sqlite3")
	if err := CopySQLiteTo(ctx, db, path); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the database copy: %w", err)
	}
	return data, nil
}

// removeOldCopies removes the folders that a server which was ended during
// a backup left beside the database. One in use was written to a moment ago.
func removeOldCopies(parent string) {
	dirs, _ := filepath.Glob(filepath.Join(parent, copyFolder+"*"))
	for _, dir := range dirs {
		newest := time.Time{}
		files, _ := filepath.Glob(filepath.Join(dir, "*"))
		for _, path := range append(files, dir) {
			if info, err := os.Lstat(path); err == nil && info.ModTime().After(newest) {
				newest = info.ModTime()
			}
		}
		if time.Since(newest) > time.Hour {
			_ = os.RemoveAll(dir)
		}
	}
}

// CopySQLiteTo writes a consistent SQLite snapshot to a new file, beside
// the console's writes (store.DB.CopySQLiteTo).
//
// The copy has no rows in gosrvdb.PrivateTable, nor their bytes in a free
// part of the file.
func CopySQLiteTo(ctx context.Context, db *store.DB, path string) error {
	if err := db.CopySQLiteTo(ctx, path); err != nil {
		return fmt.Errorf("copy the database: %w", err)
	}
	if err := gosrvdb.EmptyPrivateTable(ctx, path); err != nil {
		return fmt.Errorf("copy the database: %w", err)
	}
	return nil
}

// sqliteHeader starts every SQLite database file.
const sqliteHeader = "SQLite format 3\x00"

// stageServerDatabase leaves data as path (DB_PATH + RestoredSuffix) for
// the next start, once it passed the check: the file starts with SQLite's
// header, and PRAGMA integrity_check on it answers "ok". The data is
// written and checked in a folder of its own next to path and then
// renamed to path, so path is the whole checked file or what it was
// before.
func stageServerDatabase(ctx context.Context, path string, data []byte) error {
	if !bytes.HasPrefix(data, []byte(sqliteHeader)) {
		return errors.New("the archive's file is no SQLite database")
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o777); err != nil {
		return NodeFSError(err, "mkdir", dir)
	}
	checkDir, err := os.MkdirTemp(dir, ".restore-check-")
	if err != nil {
		return fmt.Errorf("make a folder for the check: %w", err)
	}
	defer os.RemoveAll(checkDir)
	staged := filepath.Join(checkDir, "db.sqlite3")
	if err := os.WriteFile(staged, data, 0o600); err != nil {
		return NodeFSError(err, "open", staged)
	}
	if err := checkSQLite(ctx, staged); err != nil {
		return err
	}
	if err := os.Rename(staged, path); err != nil {
		return fmt.Errorf("put the checked file next to the database: %w", err)
	}
	return nil
}

// checkSQLite runs PRAGMA integrity_check on the SQLite file at path and
// returns an error unless it answers "ok".
func checkSQLite(ctx context.Context, path string) error {
	db, err := sql.Open("sqlite", sqliteuri.File(path, ""))
	if err != nil {
		return fmt.Errorf("open the archive's database: %w", err)
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `PRAGMA integrity_check`)
	if err != nil {
		return fmt.Errorf("check the archive's database: %w", err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return fmt.Errorf("check the archive's database: %w", err)
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("check the archive's database: %w", err)
	}
	if len(lines) != 1 || lines[0] != "ok" {
		if len(lines) > 3 {
			lines = lines[:3]
		}
		return fmt.Errorf("the archive's database fails the integrity check: %s", strings.Join(lines, "; "))
	}
	return nil
}

// SwapInRestoredDatabase puts the server database a restore left next to
// dbPath in place of dbPath. The old file and its -wal and -shm files are
// kept as dbPath + BeforeRestoreSuffix, in place of what an earlier swap
// kept there. It must run at the start, before anything opens dbPath.
// swapped is false when no restore left a file. When the swap fails,
// dbPath and its -wal and -shm files are as they were.
//
// Before the swap every sign-in in the restored file ends, and what dbPath
// knows as revoked, disabled or used becomes so in it too
// (endAccessInFile).
func SwapInRestoredDatabase(dbPath string) (swapped bool, err error) {
	restored := dbPath + RestoredSuffix
	info, err := os.Stat(restored)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("look for a restored database: %w", err)
	}
	if !info.Mode().IsRegular() {
		return false, fmt.Errorf("%s is no file", filepath.Base(restored))
	}
	if err := endAccessInFile(context.Background(), restored, dbPath, time.Now()); err != nil {
		return false, err
	}
	if err := swapIn(dbPath, restored, dbPath+BeforeRestoreSuffix); err != nil {
		return false, err
	}
	return true, nil
}

// swapIn puts the file at made in place of dbPath and keeps the old file and
// its -wal and -shm files as keep. When it fails, dbPath and its files are
// as they were.
func swapIn(dbPath, made, keep string) error {
	// the -wal and -shm files of the file an earlier swap kept belong to
	// that file and would be read into the one kept now
	for _, side := range []string{keep + "-wal", keep + "-shm"} {
		if err := os.Remove(side); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", filepath.Base(side), err)
		}
	}
	type move struct{ from, to string }
	var done []move
	putBack := func() {
		for i := len(done) - 1; i >= 0; i-- {
			_ = os.Rename(done[i].to, done[i].from)
		}
	}
	for _, m := range []move{{dbPath + "-wal", keep + "-wal"}, {dbPath + "-shm", keep + "-shm"}, {dbPath, keep}} {
		err := os.Rename(m.from, m.to)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			putBack()
			return fmt.Errorf("keep %s as %s: %w", filepath.Base(m.from), filepath.Base(m.to), err)
		}
		done = append(done, m)
	}
	if err := os.Rename(made, dbPath); err != nil {
		putBack()
		return fmt.Errorf("put %s in place: %w", filepath.Base(made), err)
	}
	return nil
}

// endAccessInFile does for the SQLite file restored what a restore of the
// dump does in the database (access.go), against the file current. That
// one is read from a copy and stays as it is; when it can't be read it
// knows nothing. A users table without credentials_changed_at gets it as
// the server's migration adds it. A file that is no SQLite database or has
// no users table is left alone.
func endAccessInFile(ctx context.Context, restored, current string, now time.Time) error {
	f, err := os.Open(restored)
	if err != nil {
		return fmt.Errorf("open the restored database: %w", err)
	}
	header := make([]byte, len(sqliteHeader))
	_, err = io.ReadFull(f, header)
	f.Close()
	if err != nil || string(header) != sqliteHeader {
		return nil
	}
	db, err := sql.Open("sqlite", sqliteuri.File(restored, ""))
	if err != nil {
		return fmt.Errorf("open the restored database: %w", err)
	}
	// one connection: the attached file and the temporary tables are its own
	db.SetMaxOpenConns(1)
	copied, remove := copyForReading(current)
	defer remove()
	if copied != "" {
		if _, err := db.ExecContext(ctx, `ATTACH DATABASE ? AS prior`, copied); err != nil {
			copied = ""
		}
	}
	err = func() error {
		columns, err := fileColumns(ctx, db, "main")
		if err != nil || columns["users"] == nil {
			return err
		}
		var prior map[string]map[string]bool
		if copied != "" {
			if prior, err = fileColumns(ctx, db, "prior"); err != nil {
				prior = nil
			}
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		q := sqlRunner{query: tx.QueryContext, exec: tx.ExecContext}
		if !columns["users"][credentialsChangedColumn] {
			if err := q.run(ctx, `ALTER TABLE users ADD COLUMN `+credentialsChangedColumn+` INTEGER DEFAULT NULL`); err != nil {
				return err
			}
		}
		read := func(from string, columns map[string]map[string]bool) func(i int) []string {
			return func(i int) []string {
				if !hasColumns(columns[origins[i].table], origins[i].columns) {
					return nil
				}
				values, _ := q.texts(ctx, originQuery(i, from))
				return values
			}
		}
		here := originOf(read("prior.", prior), read("main.", columns))
		for _, r := range accessRules {
			if !hasColumns(columns[r.table], r.columns()) || !hasColumns(prior[r.table], r.columns()) {
				continue
			}
			if err := r.note(ctx, q, "prior."); err != nil {
				continue // it can't be read
			}
			err := r.apply(ctx, q, here.of(r.table))
			if err == nil && here.of(r.table) && hasAccounts(r.table) {
				_, _, err = accountsBack(ctx, q, r.table)
			}
			if err != nil {
				return fmt.Errorf("%s: %w", r.table, err)
			}
		}
		// nothing runs on this file yet, so no row has to stay
		if columns["panel_sessions"] != nil {
			if err := q.run(ctx, `DELETE FROM panel_sessions`); err != nil {
				return err
			}
		}
		if _, err := endSignIns(ctx, q, func(table string) bool {
			return table != "panel_sessions" && columns[table] != nil && (table != "access_tokens" || columns[table]["token_kind"])
		}, now, false); err != nil {
			return err
		}
		return tx.Commit()
	}()
	if err == nil {
		_, err = db.ExecContext(ctx, `PRAGMA main.wal_checkpoint(TRUNCATE)`)
	}
	if cerr := db.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("the sign-ins of the restored database: %w", err)
	}
	// what a -wal file still held would not go with the file
	if info, err := os.Stat(restored + "-wal"); err == nil && info.Size() > 0 {
		return fmt.Errorf("the sign-ins of the restored database: %s keeps writes", filepath.Base(restored)+"-wal")
	}
	for _, side := range []string{restored + "-wal", restored + "-shm"} {
		if err := os.Remove(side); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", filepath.Base(side), err)
		}
	}
	return nil
}

// copyForReading copies the SQLite file at path with its -wal file into a
// folder of its own, so that the file and its -wal and -shm files stay as
// they are. The copy is "" when there is no file or it can't be copied.
func copyForReading(path string) (copied string, remove func()) {
	none := func() {}
	if _, err := os.Stat(path); err != nil {
		return "", none
	}
	dir, err := os.MkdirTemp(filepath.Dir(path), ".restore-accounts-")
	if err != nil {
		return "", none
	}
	remove = func() { _ = os.RemoveAll(dir) }
	copied = filepath.Join(dir, "db.sqlite3")
	for _, side := range []string{"", "-wal"} {
		if err := copyFile(path+side, copied+side); err != nil && (side == "" || !errors.Is(err, fs.ErrNotExist)) {
			return "", remove
		}
	}
	return copied, remove
}

// copyFile copies the file from to the new file to.
func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// fileColumns are the columns of every table of an attached SQLite
// database.
func fileColumns(ctx context.Context, db *sql.DB, schema string) (map[string]map[string]bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT t.name, c.name FROM `+schema+`.sqlite_master t, pragma_table_info(t.name, ?) c WHERE t.type = 'table'`, schema)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]bool{}
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			return nil, err
		}
		if out[table] == nil {
			out[table] = map[string]bool{}
		}
		out[table][column] = true
	}
	return out, rows.Err()
}

func hasColumns(have map[string]bool, want []string) bool {
	return !slices.ContainsFunc(want, func(c string) bool { return !have[c] })
}
