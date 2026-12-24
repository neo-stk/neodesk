package storetest

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// template is a migrated database tests get copies of: the bytes of the
// file on SQLite, a database of the server on PostgreSQL. A migration takes
// over a second on PostgreSQL, a copy a tenth of one.
type template struct {
	mu sync.Mutex
	// migrated is the closed handle the migration ran on, nil before
	migrated *store.DB
	file     []byte
	// database and schema name the tables on PostgreSQL
	database, schema string
}

// templates are this process's, by dialect and origin.
var templates sync.Map

type templateKey struct {
	postgres bool
	origin   Origin
}

// templateMaxAge is how old another process's template must be to be
// removed: a process has no end where it could drop its own.
const templateMaxAge = 6 * time.Hour

const templatePrefix = "nd_template_"

// isEmpty reports whether the database has no tables.
func isEmpty(t *testing.T, sdb *store.DB) bool {
	t.Helper()
	query := `SELECT COUNT(*) FROM sqlite_master`
	if sdb.IsPostgres() {
		query = `SELECT COUNT(*) FROM pg_class WHERE relnamespace = current_schema()::regnamespace`
	}
	var n int
	if err := sdb.QueryRow(context.Background(), query).Scan(&n); err != nil {
		t.Fatalf("count the tables: %v", err)
	}
	return n == 0
}

// fromTemplate puts a copy of the origin's template behind sdb, which must
// be empty: in the same file on SQLite, in a database of its own on
// PostgreSQL.
func fromTemplate(t *testing.T, sdb *store.DB, origin Origin) {
	t.Helper()
	found, _ := templates.LoadOrStore(templateKey{sdb.IsPostgres(), origin}, &template{})
	tmpl := found.(*template)
	tmpl.make(t, sdb.IsPostgres(), origin)
	if sdb.IsPostgres() {
		tmpl.copyPostgres(t, sdb)
	} else {
		tmpl.copySQLite(t, sdb)
	}
}

// make migrates the template unless an earlier test did.
func (tmpl *template) make(t *testing.T, postgres bool, origin Origin) {
	t.Helper()
	tmpl.mu.Lock()
	defer tmpl.mu.Unlock()
	switch {
	case tmpl.migrated != nil:
	case postgres:
		tmpl.makePostgres(t, origin)
	default:
		tmpl.makeSQLite(t, origin)
	}
}

func (tmpl *template) makeSQLite(t *testing.T, origin Origin) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "template.sqlite3")
	db, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	MigrateFrom(t, db, origin)
	// The last connection to close writes the log into the file
	if err := db.Close(); err != nil {
		t.Fatalf("close the template: %v", err)
	}
	if info, err := os.Stat(path + "-wal"); err == nil && info.Size() > 0 {
		t.Fatalf("the template left %d bytes in its log", info.Size())
	}
	if tmpl.file, err = os.ReadFile(path); err != nil {
		t.Fatal(err)
	}
	tmpl.migrated = db
}

func (tmpl *template) copySQLite(t *testing.T, sdb *store.DB) {
	t.Helper()
	path := goServerDSN(t, sdb)
	if err := sdb.Close(); err != nil {
		t.Fatalf("close the empty database: %v", err)
	}
	if err := os.WriteFile(path, tmpl.file, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	db.CopyMigrated(tmpl.migrated)
	_ = sdb.TakeOver(db)
}

func (tmpl *template) makePostgres(t *testing.T, origin Origin) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	admin := adminPool(t, ctx)
	dropOldTemplates(ctx, admin)
	tmpl.database = templatePrefix + time.Now().UTC().Format("20060102150405") + "_" + randomHex(t)
	tmpl.schema = "t_" + randomHex(t)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+tmpl.database); err != nil {
		t.Fatalf("create the template: %v", err)
	}
	pool := schemaPool(t, ctx, tmpl.database, tmpl.schema)
	defer pool.Close()
	if _, err := pool.Exec(ctx, "CREATE SCHEMA "+tmpl.schema); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	db := store.OpenPostgres(pool)
	defer db.Close()
	MigrateFrom(t, db, origin)
	tmpl.migrated = db
}

func (tmpl *template) copyPostgres(t *testing.T, sdb *store.DB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	admin := adminPool(t, ctx)
	name := "t_" + randomHex(t)
	// A connection of the template's pool can take a moment to end
	var err error
	for range 50 {
		if _, err = admin.Exec(ctx, "CREATE DATABASE "+name+" TEMPLATE "+tmpl.database+" STRATEGY file_copy"); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("copy the template: %v", err)
	}
	pool := schemaPool(t, ctx, name, tmpl.schema)
	db := store.OpenPostgres(pool)
	db.CopyMigrated(tmpl.migrated)
	_ = sdb.TakeOver(db)
	t.Cleanup(func() {
		_ = sdb.Close()
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer dropCancel()
		_, _ = admin.Exec(dropCtx, "DROP DATABASE "+name+" WITH (FORCE)")
	})
}

// dropOldTemplates removes the templates other processes left behind.
func dropOldTemplates(ctx context.Context, admin *pgxpool.Pool) {
	oldest := templatePrefix + time.Now().UTC().Add(-templateMaxAge).Format("20060102150405")
	rows, err := admin.Query(ctx, `SELECT datname FROM pg_database WHERE starts_with(datname, $1) AND datname < $2`, templatePrefix, oldest)
	if err != nil {
		return
	}
	var names []string
	for rows.Next() {
		var name string
		if rows.Scan(&name) == nil {
			names = append(names, name)
		}
	}
	rows.Close()
	for _, name := range names {
		_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name)
	}
}
