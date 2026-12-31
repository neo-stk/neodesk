package store

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgconn"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"github.com/neodeskapp/neodesk/neodesk-server/logging"
)

// The start brings old rows of some tables up to date, and reads the whole
// table for it. When one of these tables is damaged, the console starts
// without that work (SkipDamaged) and remembers the table; a request that
// uses it and fails says so (WatchDamaged).

// IsDamaged reports whether the database could not read its own data:
// SQLite's "database disk image is malformed", PostgreSQL's data_corrupted
// and index_corrupted.
func IsDamaged(err error) bool {
	var lite *sqlite.Error
	if errors.As(err, &lite) {
		return lite.Code()&0xff == sqlite3.SQLITE_CORRUPT
	}
	var pg *pgconn.PgError
	return errors.As(err, &pg) && (pg.Code == "XX001" || pg.Code == "XX002")
}

// damagedTables are the tables the start found damaged. Requests read them
// while nothing changes them any more.
type damagedTables struct{ names atomic.Pointer[[]string] }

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
	logging.Logf(logComponent, "ERROR: the database table %s is damaged (%v). NeoDesk starts, but what needs this table doesn't work", table, err)
	return nil
}

// Damaged reports whether the start found a damaged table.
func (d *DB) Damaged() bool { return len(d.damaged.all()) > 0 }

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
