package store

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgconn"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/neodeskapp/neodesk/neodesk-server/logging"
)

// The start brings old rows of some tables up to date, and reads the whole
// table for it. When one of these tables is damaged, the console starts
// without that work (SkipDamaged) and remembers the table; a request that
// uses it and fails says so (WatchDamaged). A statement that fails on a
// damaged table later gets it remembered too (failed).

// IsDamaged reports whether the database could not read its own data:
// SQLite's "database disk image is malformed", PostgreSQL's data_corrupted
// and index_corrupted.
func IsDamaged(err error) bool {
	var found damagedError
	if errors.As(err, &found) {
		return true
	}
	var lite *sqlite.Error
	if errors.As(err, &lite) {
		return lite.Code()&0xff == sqlite3.SQLITE_CORRUPT
	}
	var pg *pgconn.PgError
	return errors.As(err, &pg) && (pg.Code == "XX001" || pg.Code == "XX002")
}

// damagedTables are the tables known to be damaged.
type damagedTables struct {
	names atomic.Pointer[[]string]
	// checked are the tables a failed statement had looked at (failed)
	checked sync.Map
}

func (t *damagedTables) all() []string {
	if names := t.names.Load(); names != nil {
		return *names
	}
	return nil
}

// SkipDamaged is for the work of a start on the rows of a table the rest of
// the console does without. When err says that the table is damaged it is
// noted, in the log once, and the start goes on: nil. Any other err is
// returned.
func (d *DB) SkipDamaged(table string, err error) error {
	if !IsDamaged(err) {
		return err
	}
	for {
		old := d.damaged.names.Load()
		var names []string
		if old != nil {
			names = *old
		}
		for _, name := range names {
			if name == table {
				return nil
			}
		}
		next := append(names[:len(names):len(names)], table)
		if d.damaged.names.CompareAndSwap(old, &next) {
			break
		}
	}
	repair := "A repair needs the tools of PostgreSQL"
	if d.dialect == SQLite {
		repair = "Repair it in the console under Settings, Backups & updates, Backups, or on the server with: neodesk-server repair-database"
	}
	logging.Logf(logComponent, "ERROR: the database table %s is damaged (%v). NeoDesk runs, but what needs this table doesn't work. %s", table, err, repair)
	return nil
}

// tableInQuery finds the names of tables in a statement.
var tableInQuery = regexp.MustCompile(`(?i)\b(?:FROM|JOIN|INTO|UPDATE)\s+"?([a-z_][a-z0-9_]*)"?`)

// failed looks at the error of a statement: when it says that data is
// damaged, the table is noted as SkipDamaged does. With several tables in
// the statement SQLite checks them, beside the request, as the error doesn't
// name one.
func (d *DB) failed(ctx context.Context, query string, err error) {
	// a DB without a handle is the one of a migration, whose steps say
	// themselves which table they skip
	if err == nil || d.write == nil || !IsDamaged(err) {
		return
	}
	var tables []string
	for _, m := range tableInQuery.FindAllStringSubmatch(query, -1) {
		if name := strings.ToLower(m[1]); name != "set" && !slices.Contains(tables, name) && !strings.HasPrefix(name, "sqlite_") {
			tables = append(tables, name)
		}
	}
	if len(tables) == 1 {
		_ = d.SkipDamaged(tables[0], err)
		d.damaged.watch(ctx, query)
		return
	}
	if d.dialect != SQLite {
		return
	}
	tables = slices.DeleteFunc(tables, func(name string) bool {
		_, before := d.damaged.checked.LoadOrStore(name, true)
		return before
	})
	if len(tables) > 0 {
		go d.checkTables(tables)
	}
}

// checkTables notes those of tables that SQLite finds damaged.
func (d *DB) checkTables(tables []string) {
	for _, table := range tables {
		var answer string
		err := d.read.QueryRow(`PRAGMA integrity_check("` + table + `")`).Scan(&answer)
		if err == nil && answer != "ok" {
			err = damagedError(answer)
		}
		if err != nil {
			_ = d.SkipDamaged(table, err)
		}
	}
}

// damagedError is what SQLite's check found.
type damagedError string

func (e damagedError) Error() string { return strings.Join(strings.Fields(string(e)), " ") }

// Damaged reports whether a damaged table is known.
func (d *DB) Damaged() bool { return len(d.damaged.all()) > 0 }

// DamagedTables are the tables that are known to be damaged: the start or a
// backup found them.
func (d *DB) DamagedTables() []string { return slices.Clone(d.damaged.all()) }

type watchKey struct{}

// WatchDamaged gives a request a context that remembers the first damaged
// table its statements name. The function returns it, "" for none.
func WatchDamaged(ctx context.Context) (context.Context, func() string) {
	used := &atomic.Pointer[string]{}
	return context.WithValue(ctx, watchKey{}, used), func() string {
		if name := used.Load(); name != nil {
			return *name
		}
		return ""
	}
}

// watch notes in ctx that query names a damaged table.
func (t *damagedTables) watch(ctx context.Context, query string) {
	names := t.all()
	if len(names) == 0 {
		return
	}
	used, ok := ctx.Value(watchKey{}).(*atomic.Pointer[string])
	if !ok {
		return
	}
	for _, name := range names {
		if namesTable(query, name) {
			used.CompareAndSwap(nil, &name)
			return
		}
	}
}

// namesTable reports whether table is a word of query.
func namesTable(query, table string) bool {
	word := func(i int) bool {
		return i >= 0 && i < len(query) && (query[i] == '_' || '0' <= query[i] && query[i] <= '9' || 'a' <= query[i]|0x20 && query[i]|0x20 <= 'z')
	}
	for from := 0; ; {
		i := strings.Index(query[from:], table)
		if i < 0 {
			return false
		}
		if i += from; !word(i-1) && !word(i+len(table)) {
			return true
		}
		from = i + 1
	}
}
