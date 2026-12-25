// Package pgpool sets up the pool of PostgreSQL connections a server
// works on: the signal and API servers and the console share one
// (db.OpenPostgres).
package pgpool

import (
	"context"
	"errors"
	"fmt"
	"log"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The connections of a pool whose address names no pool_max_conns: one per
// CPU between the two. PostgreSQL takes 100 connections unless told
// otherwise and keeps three of them for its administrator: that is enough
// for a cluster of three servers, the fourth one that runs while they are
// updated one by one, and a few connections of backups and the command
// line.
const (
	leastConns = 10
	mostConns  = 20
)

// DefaultConns is the size of a pool whose address names none.
var DefaultConns = func() int32 {
	return int32(min(max(runtime.NumCPU(), leastConns), mostConns))
}

// WaitLimit is how long a query waits for a free connection of the pool.
// Then it fails with context.DeadlineExceeded. A server that is only busy
// has one long before. Without the limit, code that asks for a second
// connection while it holds one would stop the whole server for good as
// soon as it runs as often at once as the pool has connections.
var WaitLimit = 30 * time.Second

// ParseConfig reads a PostgreSQL address like pgxpool.ParseConfig, with
// DefaultConns for an address without pool_max_conns.
func ParseConfig(dsn string) (*pgxpool.Config, error) {
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	// The pool's parser puts a default of its own in and doesn't say so
	conn, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	if _, named := conn.RuntimeParams["pool_max_conns"]; !named {
		config.MaxConns = DefaultConns()
	}
	return config, nil
}

// LimitWait makes the pool of config give up a wait for a connection after
// limit and call late with a line for the log and the function that waited.
// Set config's own query tracer before.
func LimitWait(config *pgxpool.Config, limit time.Duration, late func(line, caller string)) {
	t := waitTracer{QueryTracer: config.ConnConfig.Tracer, limit: limit, late: late}
	if t.QueryTracer == nil {
		t.QueryTracer = noQueryTracer{}
	}
	config.ConnConfig.Tracer = t
}

// Late logs a wait that reached WaitLimit, once a minute for each caller.
var Late = func(line, caller string) {
	if firstInAMinute(caller, time.Now()) {
		log.Print(line)
	}
}

// waitTracer is the pool's hook around Acquire: the pool goes on with the
// context TraceAcquireStart returns, for this one wait only.
type waitTracer struct {
	pgx.QueryTracer
	limit time.Duration
	late  func(line, caller string)
}

type waitKey struct{}

type wait struct {
	caller context.Context
	cancel context.CancelFunc
}

func (t waitTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	limited, cancel := context.WithTimeout(ctx, t.limit)
	return context.WithValue(limited, waitKey{}, wait{caller: ctx, cancel: cancel})
}

func (t waitTracer) TraceAcquireEnd(ctx context.Context, pool *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	w, ok := ctx.Value(waitKey{}).(wait)
	if !ok {
		return
	}
	defer w.cancel()
	// A caller that went away or set a shorter limit is no news
	if data.Err == nil || w.caller.Err() != nil || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return
	}
	st, caller := pool.Stat(), waitingCaller()
	t.late(fmt.Sprintf("[db] WARN: %s got no PostgreSQL connection within %s: %d of %d are in use. If the server is only busy, raise pool_max_conns in its database address",
		caller, t.limit, st.AcquiredConns(), st.MaxConns()), caller)
}

type noQueryTracer struct{}

func (noQueryTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}
func (noQueryTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

const module = "github.com/neodeskapp/neodesk/neodesk-server/"

// waitingCaller names the first function on the stack that is neither the
// database driver's nor the console's store.
func waitingCaller() string {
	var pcs [64]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
	for {
		f, more := frames.Next()
		if name, ok := strings.CutPrefix(f.Function, module); ok &&
			!strings.HasPrefix(name, "internal/pgpool.") && !strings.HasPrefix(name, "console/store.") {
			return fmt.Sprintf("%s (%s:%d)", name, f.File[strings.LastIndexByte(f.File, '/')+1:], f.Line)
		}
		if !more {
			return "a query"
		}
	}
}

var (
	lateMu sync.Mutex
	lateAt = map[string]time.Time{}
)

// firstInAMinute reports whether caller was not logged within the last
// minute: every request waits when the connections are gone.
func firstInAMinute(caller string, now time.Time) bool {
	lateMu.Lock()
	defer lateMu.Unlock()
	if last, ok := lateAt[caller]; ok && now.Sub(last) < time.Minute {
		return false
	}
	lateAt[caller] = now
	return true
}
