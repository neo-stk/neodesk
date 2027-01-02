package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/neo-stk/neodesk/neodesk-server/metrics"
)

// queryMetrics records the server database's statements (METRICS_DB);
// nil records nothing. Databases opened after SetMetrics use it.
var queryMetrics atomic.Pointer[metrics.DBMetrics]

// SetMetrics sets the recorder of statement times for the databases that
// Open, OpenSQLite and OpenPostgres open from now on (nil: none).
func SetMetrics(m *metrics.DBMetrics) {
	queryMetrics.Store(m)
}

// PoolStatser is a database that reports its connection pool.
type PoolStatser interface {
	PoolStats() metrics.PoolStats
}

// PoolStats is the SQLite connection pool's state.
func (s *SQLiteDB) PoolStats() metrics.PoolStats {
	st := s.db.Stats()
	return metrics.PoolStats{Driver: "sqlite", InUse: st.InUse, Idle: st.Idle, MaxOpen: st.MaxOpenConnections}
}

// PoolStats is the PostgreSQL connection pool's state.
func (pg *PostgresDB) PoolStats() metrics.PoolStats {
	st := pg.pool.Stat()
	return metrics.PoolStats{Driver: "postgres", InUse: int(st.AcquiredConns()), Idle: int(st.IdleConns()), MaxOpen: int(st.MaxConns())}
}

// statementOp is "query" for a statement that reads rows, "exec" for the
// rest.
func statementOp(query string) string {
	q := strings.TrimLeft(query, " \t\r\n(")
	if len(q) >= 6 {
		switch strings.ToUpper(q[:4]) {
		case "SELE", "WITH", "PRAG", "EXPL", "VALU":
			return "query"
		}
	}
	return "exec"
}

// openSQLiteDB opens dsn with the SQLite driver, timing every statement
// when metrics are on.
func openSQLiteDB(dsn string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", dsn)
	m := queryMetrics.Load()
	if err != nil || m == nil {
		return db, err
	}
	// The registered driver, which has the SQL functions of this process
	// (sqliteuri.FoldCase); db has opened no connection yet
	registered := db.Driver()
	_ = db.Close()
	return sql.OpenDB(observedConnector{dsn: dsn, d: registered, m: m}), nil
}

// observedConnector opens SQLite connections that time their statements.
type observedConnector struct {
	dsn string
	d   driver.Driver
	m   *metrics.DBMetrics
}

func (c observedConnector) Connect(context.Context) (driver.Conn, error) {
	conn, err := c.d.Open(c.dsn)
	if err != nil {
		return nil, err
	}
	sc, ok := conn.(sqliteConn)
	if !ok {
		_ = conn.Close()
		return nil, fmt.Errorf("db: the SQLite connection %T lacks methods that timing statements needs", conn)
	}
	return &observedConn{sqliteConn: sc, m: c.m}, nil
}

func (c observedConnector) Driver() driver.Driver { return c.d }

// sqliteConn is every interface of database/sql that a connection of the
// SQLite driver has.
type sqliteConn interface {
	driver.Conn
	driver.ConnPrepareContext
	driver.ConnBeginTx
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.SessionResetter
	driver.Validator
}

// sqliteStmt is the same for its prepared statements.
type sqliteStmt interface {
	driver.Stmt
	driver.StmtExecContext
	driver.StmtQueryContext
}

// observedConn passes everything to the SQLite connection and times the
// statements, so database/sql takes the same paths as without it.
type observedConn struct {
	sqliteConn
	m *metrics.DBMetrics
}

func (c *observedConn) observe(op string, start time.Time, err error) {
	if errors.Is(err, driver.ErrSkip) {
		return
	}
	c.m.Query("sqlite", op, time.Since(start), err != nil)
}

func (c *observedConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	st, err := c.sqliteConn.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	timed, ok := st.(sqliteStmt)
	if !ok {
		_ = st.Close()
		return nil, fmt.Errorf("db: the SQLite statement %T lacks methods that timing statements needs", st)
	}
	return &observedStmt{sqliteStmt: timed, c: c, op: statementOp(query)}, nil
}

func (c *observedConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	start := time.Now()
	res, err := c.sqliteConn.ExecContext(ctx, query, args)
	c.observe(statementOp(query), start, err)
	return res, err
}

func (c *observedConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	start := time.Now()
	rows, err := c.sqliteConn.QueryContext(ctx, query, args)
	c.observe("query", start, err)
	return rows, err
}

// observedStmt times a prepared statement's runs.
type observedStmt struct {
	sqliteStmt
	c  *observedConn
	op string
}

func (s *observedStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	start := time.Now()
	res, err := s.sqliteStmt.ExecContext(ctx, args)
	s.c.observe(s.op, start, err)
	return res, err
}

func (s *observedStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	start := time.Now()
	rows, err := s.sqliteStmt.QueryContext(ctx, args)
	s.c.observe("query", start, err)
	return rows, err
}

// pgTracer times PostgreSQL statements.
type pgTracer struct{ m *metrics.DBMetrics }

type pgStartKey struct{}

type pgStart struct {
	at time.Time
	op string
}

func (t pgTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, pgStartKey{}, pgStart{at: time.Now(), op: statementOp(data.SQL)})
}

func (t pgTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	st, ok := ctx.Value(pgStartKey{}).(pgStart)
	if !ok {
		return
	}
	t.m.Query("postgres", st.op, time.Since(st.at), data.Err != nil)
}
