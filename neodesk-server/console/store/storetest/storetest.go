// Package storetest gives tests a console database: SQLite always, and
// PostgreSQL too when NEODESK_TEST_POSTGRES_DSN names a server.
package storetest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/pgpool"
	_ "github.com/neodeskapp/neodesk/neodesk-server/internal/pgpool/pgpooltest" // one connection on request
)

// PostgresEnv is the environment variable with the DSN of a PostgreSQL
// server tests may use. Each test gets its own schema there.
const PostgresEnv = "NEODESK_TEST_POSTGRES_DSN"

// SQLite returns an empty SQLite database in the test's temp directory.
func SQLite(t *testing.T) *store.DB {
	t.Helper()
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "console.sqlite3"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// Postgres returns a database in a fresh schema of the server named by
// NEODESK_TEST_POSTGRES_DSN, or skips the test when it is not set.
func Postgres(t *testing.T) *store.DB {
	t.Helper()
	dsn := os.Getenv(PostgresEnv)
	if dsn == "" {
		t.Skipf("%s is not set", PostgresEnv)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	schema := "t_" + randomHex(t)
	admin := adminPool(t, ctx)
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	pool := schemaPool(t, ctx, "", schema)
	db := store.OpenPostgres(pool)
	t.Cleanup(func() {
		_ = db.Close()
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer dropCancel()
		_, _ = admin.Exec(dropCtx, "DROP SCHEMA "+schema+" CASCADE")
	})
	return db
}

func randomHex(t *testing.T) string {
	t.Helper()
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

// adminPool connects to the test server as its DSN says, until the test
// ends.
func adminPool(t *testing.T, ctx context.Context) *pgxpool.Pool {
	t.Helper()
	pool := newPool(t, ctx, poolConfig(t))
	t.Cleanup(pool.Close)
	return pool
}

// schemaPool connects to a schema of a database of the test server; "" is
// the database of its DSN. The caller closes it.
func schemaPool(t *testing.T, ctx context.Context, database, schema string) *pgxpool.Pool {
	t.Helper()
	cfg := poolConfig(t)
	if database != "" {
		cfg.ConnConfig.Database = database
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	return newPool(t, ctx, cfg)
}

// poolConfig is a pool on the test server, set up like the server's.
func poolConfig(t *testing.T) *pgxpool.Config {
	t.Helper()
	cfg, err := pgpool.ParseConfig(os.Getenv(PostgresEnv))
	if err != nil {
		t.Fatal(err)
	}
	pgpool.LimitWait(cfg, pgpool.WaitLimit, pgpool.Late)
	return cfg
}

// OneConnection leaves a PostgreSQL test database a single connection and
// fails the test when something waits for it longer than five seconds.
// Code that asks for a second connection while it holds one stands still
// there at its first call, not only once many callers do it at the same
// time. SQLite stays as it is. Nothing else may use sdb meanwhile.
func OneConnection(t *testing.T, sdb *store.DB) {
	t.Helper()
	if !sdb.IsPostgres() {
		return
	}
	cfg, err := pgpool.ParseConfig(DSN(t, sdb))
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 1
	pgpool.LimitWait(cfg, 5*time.Second, func(line, _ string) { t.Error(line) })
	pool := newPool(t, context.Background(), cfg)
	db := store.OpenPostgres(pool)
	db.CopyMigrated(sdb)
	_ = sdb.TakeOver(db)
	t.Cleanup(func() {
		_ = sdb.Close()
		pool.Close()
	})
}

func newPool(t *testing.T, ctx context.Context, cfg *pgxpool.Config) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect to postgres: %v", err)
	}
	return pool
}

// Each runs fn once per database: as subtest "sqlite", and as subtest
// "postgres" when a server is configured.
func Each(t *testing.T, fn func(t *testing.T, db *store.DB)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) { fn(t, SQLite(t)) })
	t.Run("postgres", func(t *testing.T) { fn(t, Postgres(t)) })
}
