// Package pgpool sets up the pool of PostgreSQL connections a server
// works on: the signal and API servers and the console share one
// (db.OpenPostgres).
package pgpool

import (
	"runtime"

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
