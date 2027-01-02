package db

import (
	"os"
	"path/filepath"
	"testing"
)

// The database a rollback puts aside keeps what a server that didn't stop
// cleanly left in the -wal alone.
func TestRollbackSQLiteAuthKeepsTheLastChanges(t *testing.T) {
	dir := t.TempDir()
	live := filepath.Join(dir, "live.sqlite3")
	running, err := openSQLiteReadWrite(live)
	if err != nil {
		t.Fatal(err)
	}
	defer running.Close()
	snapshot := filepath.Join(dir, "snapshot.sqlite3")
	for _, stmt := range []string{
		`PRAGMA journal_mode = WAL`, `PRAGMA wal_autocheckpoint = 0`,
		`CREATE TABLE notes (text TEXT)`, `INSERT INTO notes VALUES ('before')`,
		`VACUUM INTO '` + filepath.ToSlash(snapshot) + `'`,
		`PRAGMA wal_checkpoint(TRUNCATE)`, `INSERT INTO notes VALUES ('after')`,
	} {
		if _, err := running.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	// The files as a killed server leaves them
	target := filepath.Join(dir, "db.sqlite3")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		data, err := os.ReadFile(live + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target+suffix, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := RollbackSQLiteAuth(target, snapshot); err != nil {
		t.Fatal(err)
	}
	aside, err := filepath.Glob(target + ".failed-auth-consolidation-*Z")
	if err != nil || len(aside) != 1 {
		t.Fatalf("put aside: %v, %v", aside, err)
	}
	for path, want := range map[string]int{target: 1, aside[0]: 2} {
		opened, err := openSQLiteReadWrite(path)
		if err != nil {
			t.Fatal(err)
		}
		var n int
		err = opened.QueryRow(`SELECT COUNT(*) FROM notes`).Scan(&n)
		opened.Close()
		if err != nil || n != want {
			t.Errorf("%s has %d notes (%v), want %d", filepath.Base(path), n, err, want)
		}
	}
}
