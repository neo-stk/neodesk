package backup

import (
	"context"
	"database/sql"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// tokenTimes lists "name=credentials_changed_at" of every account.
func tokenTimes(t *testing.T, db *store.DB) string {
	t.Helper()
	rows, err := store.ReadStrings(context.Background(), db, `SELECT username || '=' || COALESCE(CAST(credentials_changed_at AS TEXT), 'NULL') FROM users ORDER BY username`)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(rows, " ")
}

// RV181: a server file from before credentials_changed_at gets the column
// at the swap, as the server's migration adds it, and with no database
// before it every account counts as replaced.
func TestSwapAddsTheTokenTimeToAnOlderFile(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "db_v2.sqlite3")
	old, err := sql.Open("sqlite", "file:"+dbPath+RestoredSuffix)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE users (id INTEGER PRIMARY KEY, username TEXT UNIQUE NOT NULL, password_hash TEXT NOT NULL, totp_secret TEXT DEFAULT '', totp_enabled INTEGER DEFAULT 0)`,
		`INSERT INTO users (username, password_hash) VALUES ('alice', 'alice-1'), ('bob', 'bob-1')`,
	} {
		if _, err := old.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	start := time.Now().Unix()
	if swapped, err := SwapInRestoredDatabase(dbPath); err != nil || !swapped {
		t.Fatalf("swap: %v %v", swapped, err)
	}
	end := time.Now().Unix()
	db, err := store.OpenSQLite(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := store.ReadStrings(context.Background(), db, `SELECT sql FROM sqlite_master WHERE name = 'users'`)
	if err != nil || len(rows) != 1 || !strings.HasSuffix(rows[0], ", credentials_changed_at INTEGER DEFAULT NULL)") {
		t.Errorf("users after the swap: %q %v", rows, err)
	}
	got := tokenTimes(t, db)
	for now := start; now <= end; now++ {
		if got == "alice="+strconv.FormatInt(now, 10)+" bob="+strconv.FormatInt(now, 10) {
			return
		}
	}
	t.Errorf("token times %s, want the time of the swap", got)
}
