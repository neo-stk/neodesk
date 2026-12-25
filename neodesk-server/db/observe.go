package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/neodeskapp/neodesk/neodesk-server/metrics"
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
	return &observedConn{Conn: conn, m: c.m}, nil
}

func (c observedConnector) Driver() driver.Driver { return c.d }

// observedConn passes everything to the SQLite connection and times the
// statements. It has every optional interface the SQLite driver has, so
// database/sql takes the same paths as without it.
type observedConn struct {
	driver.Conn
	m *metrics.DBMetrics
}

func (c *observedConn) observe(op string, start time.Time, err error) {
	if errors.Is(err, driver.ErrSkip) {
		return
	}
	c.m.Query("sqlite", op, time.Since(start), err != nil)
}

func (c *observedConn) Prepare(query string) (driver.Stmt, error) {
	st, err := c.Conn.Prepare(query)
	if err != nil {
		return nil, err
	}
	return &observedStmt{Stmt: st, c: c, op: statementOp(query)}, nil
}

func (c *observedConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	pc, ok := c.Conn.(driver.ConnPrepareContext)
	if !ok {
		return c.Prepare(query)
	}
	st, err := pc.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	return &observedStmt{Stmt: st, c: c, op: statementOp(query)}, nil
}

func (c *observedConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if bt, ok := c.Conn.(driver.ConnBeginTx); ok {
		return bt.BeginTx(ctx, opts)
	}
	return c.Conn.Begin() //nolint:staticcheck // the driver has no BeginTx
}

func (c *observedConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	ec, ok := c.Conn.(driver.ExecerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	start := time.Now()
	res, err := ec.ExecContext(ctx, query, args)
	c.observe(statementOp(query), start, err)
	return res, err
}

func (c *observedConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	qc, ok := c.Conn.(driver.QueryerContext)
	if !ok {
		return nil, driver.ErrSkip
	}
	start := time.Now()
	rows, err := qc.QueryContext(ctx, query, args)
	c.observe("query", start, err)
	return rows, err
}

func (c *observedConn) Ping(ctx context.Context) error {
	if p, ok := c.Conn.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return nil
}

func (c *observedConn) ResetSession(ctx context.Context) error {
	if r, ok := c.Conn.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}

func (c *observedConn) IsValid() bool {
	if v, ok := c.Conn.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}

// observedStmt times a prepared statement's runs.
type observedStmt struct {
	driver.Stmt
	c  *observedConn
	op string
}

func (s *observedStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	start := time.Now()
	var res driver.Result
	var err error
	if ec, ok := s.Stmt.(driver.StmtExecContext); ok {
		res, err = ec.ExecContext(ctx, args)
	} else {
		res, err = s.Stmt.Exec(namedToValues(args)) //nolint:staticcheck // the driver has no ExecContext
	}
	s.c.observe(s.op, start, err)
	return res, err
}

func (s *observedStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	start := time.Now()
	var rows driver.Rows
	var err error
	if qc, ok := s.Stmt.(driver.StmtQueryContext); ok {
		rows, err = qc.QueryContext(ctx, args)
	} else {
		rows, err = s.Stmt.Query(namedToValues(args)) //nolint:staticcheck // the driver has no QueryContext
	}
	s.c.observe("query", start, err)
	return rows, err
}

func namedToValues(args []driver.NamedValue) []driver.Value {
	out := make([]driver.Value, len(args))
	for i, a := range args {
		out[i] = a.Value
	}
	return out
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
