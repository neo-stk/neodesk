// Package store is the console's access to its tables on SQLite and
// PostgreSQL. Queries are written once, with ? placeholders, and run on
// both databases.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/sqliteuri"
	_ "modernc.org/sqlite" // the SQLite driver
)

// Dialect is the database a DB talks to.
type Dialect int

// The supported databases.
const (
	SQLite Dialect = iota
	Postgres
)

func (d Dialect) String() string {
	if d == Postgres {
		return "postgres"
	}
	return "sqlite"
}

// DB runs the console's queries. It is safe for concurrent use.
//
// On SQLite it holds two handles on the same file: one connection for
// writes, so writers queue up in order, and a few read-only connections
// that run beside it. Statements that change data go through Exec, Insert
// or InTx; Query and QueryRow are for reading.
type DB struct {
	write   *sql.DB
	read    *sql.DB
	dialect Dialect
	// pool is what write and read run on, on PostgreSQL
	pool *pgxpool.Pool
	// sqliteDSN opens another connection on the SQLite file (CopySQLiteTo)
	sqliteDSN string
	// shape is what the tables looked like at the last Migrate or Inspect
	shape atomic.Pointer[Shape]
	// newInstall says the last Migrate created the settings table
	newInstall atomic.Bool
	// damaged are the tables known to be damaged (SkipDamaged)
	damaged damagedTables
}

// sqliteReaders is the number of read-only connections on SQLite.
const sqliteReaders = 4

// OpenSQLite opens the SQLite file at path, next to the connection the
// signal and API servers use. WAL mode lets the readers run beside the
// writer; a statement that finds the file locked by the other process
// waits up to five seconds. Commits reach the disk at the next checkpoint
// (synchronous NORMAL), not while they hold the write lock: a power cut can
// lose the last seconds of writes, but never damages the file.
func OpenSQLite(path string) (*DB, error) {
	base := sqliteuri.File(path, "_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout("+sqliteuri.BusyTimeout+")&_pragma=foreign_keys(ON)")
	write, err := openSQLiteHandle(base+"&_txlock=immediate", 1)
	if err != nil {
		return nil, fmt.Errorf("open sqlite %q: %w", path, err)
	}
	read, err := openSQLiteHandle(base+"&_pragma=query_only(1)", sqliteReaders)
	if err != nil {
		_ = write.Close()
		return nil, fmt.Errorf("open sqlite %q for reading: %w", path, err)
	}
	return &DB{write: write, read: read, dialect: SQLite, sqliteDSN: base}, nil
}

// TakeOver makes d the database from is, with what from's last Migrate
// found, and closes the connections d had. from must not be used or closed
// afterwards. It is for storetest, which puts a copy of a migrated database
// behind a handle a test already has; nothing may use d meanwhile.
func (d *DB) TakeOver(from *DB) error {
	err := d.Close()
	d.write, d.read, d.dialect, d.pool, d.sqliteDSN = from.write, from.read, from.dialect, from.pool, from.sqliteDSN
	d.CopyMigrated(from)
	return err
}

// CopyMigrated gives d what from's last Migrate found, for a d whose tables
// are a copy of from's.
func (d *DB) CopyMigrated(from *DB) {
	d.shape.Store(from.shape.Load())
	d.newInstall.Store(from.newInstall.Load())
}

func openSQLiteHandle(dsn string, conns int) (*sql.DB, error) {
	handle, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	handle.SetMaxOpenConns(conns)
	handle.SetMaxIdleConns(conns)
	if err := handle.Ping(); err != nil {
		_ = handle.Close()
		return nil, err
	}
	return handle, nil
}

// OpenPostgres wraps the server's PostgreSQL pool. Closing the DB does not
// close the pool.
func OpenPostgres(pool *pgxpool.Pool) *DB {
	handle := stdlib.OpenDBFromPool(pool)
	return &DB{write: handle, read: handle, dialect: Postgres, pool: pool}
}

// Close releases the connections this DB opened.
func (d *DB) Close() error {
	err := d.write.Close()
	if d.read != d.write {
		err = errors.Join(err, d.read.Close())
	}
	return err
}

// Dialect reports which database this is.
func (d *DB) Dialect() Dialect { return d.dialect }

// IsPostgres reports whether the database is PostgreSQL.
func (d *DB) IsPostgres() bool { return d.dialect == Postgres }

// Pick returns the text for the current database, for the few places where
// the two need different SQL.
func (d *DB) Pick(sqlite, postgres string) string {
	if d.dialect == Postgres {
		return postgres
	}
	return sqlite
}

// Querier is what DB and Tx share, so query functions work inside and
// outside a transaction.
type Querier interface {
	Exec(ctx context.Context, query string, args ...any) (sql.Result, error)
	Query(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRow(ctx context.Context, query string, args ...any) *sql.Row
	Insert(ctx context.Context, query string, args ...any) (int64, error)
	Dialect() Dialect
	Pick(sqlite, postgres string) string
}

// Exec runs a statement that returns no rows.
func (d *DB) Exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	d.damaged.watch(ctx, query)
	if d.dialect != SQLite {
		res, err := d.write.ExecContext(ctx, d.rebind(query), args...)
		d.failed(ctx, query, err)
		return res, err
	}
	conn, err := d.write.Conn(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	defer d.watchHold("a statement")()
	res, err := conn.ExecContext(ctx, query, args...)
	d.failed(ctx, query, err)
	return res, err
}

// Query reads rows.
func (d *DB) Query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	d.damaged.watch(ctx, query)
	rows, err := d.read.QueryContext(ctx, d.rebind(query), args...)
	d.failed(ctx, query, err)
	return rows, err
}

// QueryRow reads at most one row.
func (d *DB) QueryRow(ctx context.Context, query string, args ...any) *sql.Row {
	d.damaged.watch(ctx, query)
	row := d.read.QueryRowContext(ctx, d.rebind(query), args...)
	d.failed(ctx, query, row.Err())
	return row
}

// Exists runs query, a SELECT, on a read connection and reports whether it
// returned a row. Periodic jobs ask it before they write: on SQLite a
// statement on the one write connection waits up to five seconds while
// another connection holds the file, and every other write of the console
// waits behind it, so a job with nothing to change shouldn't take it.
func (d *DB) Exists(ctx context.Context, query string, args ...any) (bool, error) {
	return Exists(ctx, d, query, args...)
}

// Exists is DB.Exists for a Querier: on a DB it reads on a read
// connection, in a transaction in the transaction.
func Exists(ctx context.Context, q Querier, query string, args ...any) (bool, error) {
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	found := rows.Next()
	return found, rows.Err()
}

// WorthWriting says whether a periodic clean-up should run its write. On
// SQLite it asks a read connection whether query finds a row (Exists), so
// that an idle run leaves the file's one writer alone. On PostgreSQL there
// is no file lock to spare, and the tables of several clean-ups have no
// index that would make the read cheap: it says yes, and the write runs as
// it always did.
func (d *DB) WorthWriting(ctx context.Context, query string, args ...any) (bool, error) {
	return WorthWriting(ctx, d, query, args...)
}

// InList is the condition that column holds one of the texts, and its
// parameter: the texts as one JSON list, which holds any number of them.
func (d *DB) InList(column string, texts []string) (condition string, arg any) {
	if texts == nil {
		texts = []string{}
	}
	list, _ := json.Marshal(texts) // texts always marshal
	return column + d.Pick(" IN (SELECT value FROM json_each(?))", " IN (SELECT jsonb_array_elements_text(?::jsonb))"), string(list)
}

// WorthWriting is DB.WorthWriting for a Querier.
func WorthWriting(ctx context.Context, q Querier, query string, args ...any) (bool, error) {
	if q.Dialect() != SQLite {
		return true, nil
	}
	return Exists(ctx, q, query, args...)
}

// Insert runs an INSERT into a table with an integer id column and returns
// the new id.
func (d *DB) Insert(ctx context.Context, query string, args ...any) (int64, error) {
	d.damaged.watch(ctx, query)
	if d.dialect != SQLite {
		id, err := insert(ctx, d.write, d.dialect, query, args)
		d.failed(ctx, query, err)
		return id, err
	}
	conn, err := d.write.Conn(ctx)
	if err != nil {
		return 0, err
	}
	defer conn.Close()
	defer d.watchHold("an insert")()
	id, err := insert(ctx, conn, d.dialect, query, args)
	d.failed(ctx, query, err)
	return id, err
}

func (d *DB) rebind(query string) string {
	if d.dialect == Postgres {
		return Rebind(query)
	}
	return query
}

// Tx is a transaction.
type Tx struct {
	tx      *sql.Tx
	dialect Dialect
	db      *DB
}

// InSnapshot runs fn in a read-only transaction that sees one state of the
// database from its first read on, whatever other connections write
// meanwhile: REPEATABLE READ on PostgreSQL, a read transaction on one of
// the read-only connections on SQLite (WAL keeps its snapshot). fn must
// not write. A backup reads every table in it.
func (d *DB) InSnapshot(ctx context.Context, fn func(tx *Tx) error) error {
	opts := &sql.TxOptions{}
	if d.dialect == Postgres {
		opts = &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}
	}
	sqlTx, err := d.read.BeginTx(ctx, opts)
	if err != nil {
		return fmt.Errorf("begin a snapshot: %w", err)
	}
	defer func() { _ = sqlTx.Rollback() }()
	return fn(&Tx{tx: sqlTx, dialect: d.dialect, db: d})
}

// NoTimeLimits lifts the time limits a role or a database on PostgreSQL may
// set (statement_timeout and the two for transactions) for the rest of the
// transaction, which reads whole tables. A table another connection keeps
// locked fails after two minutes. On SQLite it does nothing.
func (t *Tx) NoTimeLimits(ctx context.Context) error {
	if t.dialect != Postgres {
		return nil
	}
	// PostgreSQL before 17 has no transaction_timeout: only what exists is set
	rows, err := t.Query(ctx, `SELECT set_config(name, CASE name WHEN 'lock_timeout' THEN '2min' ELSE '0' END, true) FROM pg_settings
		WHERE name IN ('statement_timeout', 'transaction_timeout', 'idle_in_transaction_session_timeout', 'lock_timeout')`)
	if err != nil {
		return fmt.Errorf("lift the time limits: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("lift the time limits: %w", err)
	}
	return nil
}

// CopySQLiteTo writes a consistent copy of the SQLite database to a new
// file with VACUUM INTO, on a connection of its own that reads beside the
// others. On the one write connection the copy held up every write of the
// console for as long as it took, and sign-ins and saved sessions ran
// into their time limit (#635); the read-only connections refuse it. On
// PostgreSQL it fails.
func (d *DB) CopySQLiteTo(ctx context.Context, path string) error {
	if d.dialect != SQLite || d.sqliteDSN == "" {
		return errors.New("copy the database: not SQLite")
	}
	handle, err := openSQLiteHandle(d.sqliteDSN, 1)
	if err != nil {
		return err
	}
	defer handle.Close()
	_, err = handle.ExecContext(ctx, `VACUUM INTO ?`, path)
	return err
}

// InTx runs fn in a transaction: committed when fn returns nil, rolled back
// when it returns an error or panics.
func (d *DB) InTx(ctx context.Context, fn func(tx *Tx) error) (err error) {
	sqlTx, err := d.write.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin transaction: %w", err)
	}
	held := d.watchHold("a transaction")
	defer func() {
		defer held()
		if p := recover(); p != nil {
			_ = sqlTx.Rollback()
			panic(p)
		}
		if err != nil {
			if rbErr := sqlTx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
				err = fmt.Errorf("%w (rollback: %v)", err, rbErr)
			}
			return
		}
		if cErr := sqlTx.Commit(); cErr != nil {
			err = fmt.Errorf("commit transaction: %w", cErr)
		}
	}()
	return fn(&Tx{tx: sqlTx, dialect: d.dialect, db: d})
}

// Exec runs a statement that returns no rows.
func (t *Tx) Exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	t.db.damaged.watch(ctx, query)
	res, err := t.tx.ExecContext(ctx, t.rebind(query), args...)
	t.db.failed(ctx, query, err)
	return res, err
}

// Query runs a statement that returns rows.
func (t *Tx) Query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	t.db.damaged.watch(ctx, query)
	rows, err := t.tx.QueryContext(ctx, t.rebind(query), args...)
	t.db.failed(ctx, query, err)
	return rows, err
}

// QueryRow runs a statement that returns at most one row.
func (t *Tx) QueryRow(ctx context.Context, query string, args ...any) *sql.Row {
	t.db.damaged.watch(ctx, query)
	row := t.tx.QueryRowContext(ctx, t.rebind(query), args...)
	t.db.failed(ctx, query, row.Err())
	return row
}

// Insert runs an INSERT into a table with an integer id column and returns
// the new id.
func (t *Tx) Insert(ctx context.Context, query string, args ...any) (int64, error) {
	t.db.damaged.watch(ctx, query)
	id, err := insert(ctx, t.tx, t.dialect, query, args)
	t.db.failed(ctx, query, err)
	return id, err
}

// Dialect reports which database this is.
func (t *Tx) Dialect() Dialect { return t.dialect }

// Pick returns the text for the current database.
func (t *Tx) Pick(sqlite, postgres string) string {
	if t.dialect == Postgres {
		return postgres
	}
	return sqlite
}

func (t *Tx) rebind(query string) string {
	if t.dialect == Postgres {
		return Rebind(query)
	}
	return query
}

type execQuerier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// insert returns the id of the inserted row: PostgreSQL through RETURNING
// id, SQLite through the connection's last insert id.
func insert(ctx context.Context, q execQuerier, dialect Dialect, query string, args []any) (int64, error) {
	if dialect == Postgres {
		var id int64
		if !strings.Contains(strings.ToUpper(query), "RETURNING") {
			query += " RETURNING id"
		}
		if err := q.QueryRowContext(ctx, Rebind(query), args...).Scan(&id); err != nil {
			return 0, err
		}
		return id, nil
	}
	res, err := q.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// Rebind turns ? placeholders into PostgreSQL's $1, $2, ... Question marks
// inside quoted strings, quoted identifiers and comments stay as they are.
func Rebind(query string) string {
	if !strings.Contains(query, "?") {
		return query
	}
	var b strings.Builder
	b.Grow(len(query) + 8)
	n := 0
	for i := 0; i < len(query); i++ {
		c := query[i]
		switch {
		case c == '\'' || c == '"':
			end := closingQuote(query, i)
			b.WriteString(query[i:end])
			i = end - 1
		case c == '-' && i+1 < len(query) && query[i+1] == '-':
			end := strings.IndexByte(query[i:], '\n')
			if end < 0 {
				end = len(query) - i
			}
			b.WriteString(query[i : i+end])
			i += end - 1
		case c == '?':
			n++
			fmt.Fprintf(&b, "$%d", n)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// closingQuote returns the index just past the quoted run that starts at i.
// A doubled quote inside the run is an escaped quote.
func closingQuote(query string, i int) int {
	quote := query[i]
	for j := i + 1; j < len(query); j++ {
		if query[j] != quote {
			continue
		}
		if j+1 < len(query) && query[j+1] == quote {
			j++
			continue
		}
		return j + 1
	}
	return len(query)
}

// EscapeLike escapes %, _ and \ in user input for a LIKE pattern. Use it
// with ESCAPE '\'.
func EscapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// BoolInt is b as 1 or 0, for an INTEGER column on both databases.
func BoolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// NullIfEmpty is s, or NULL for "".
func NullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// DeleteSome deletes the rows of "table WHERE ..." when a read connection
// finds one (WorthWriting): most clean-ups find none, and a delete takes
// the console's one write connection on SQLite while it scans.
func (d *DB) DeleteSome(ctx context.Context, tableWhere string, args ...any) error {
	found, err := d.WorthWriting(ctx, `SELECT 1 FROM `+tableWhere+` LIMIT 1`, args...)
	if err != nil || !found {
		return err
	}
	_, err = d.Exec(ctx, `DELETE FROM `+tableWhere, args...)
	return err
}

// MissingTable reports whether err says that a table isn't there.
func MissingTable(q Querier, err error) bool {
	return err != nil && strings.Contains(err.Error(), q.Pick("no such table", "does not exist"))
}
