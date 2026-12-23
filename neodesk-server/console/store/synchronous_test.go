package store

import (
	"database/sql"
	"path/filepath"
	"testing"
)

// A commit that waits for the disk holds the file's write lock meanwhile,
// so every other write of both processes stalls with it (#1127).
func TestSQLiteCommitsDontWaitForTheDisk(t *testing.T) {
	d, err := OpenSQLite(filepath.Join(t.TempDir(), "sync.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for name, handle := range map[string]*sql.DB{"write": d.write, "read": d.read} {
		var mode int
		if err := handle.QueryRow("PRAGMA synchronous").Scan(&mode); err != nil || mode != 1 {
			t.Errorf("%s connection: synchronous = %d, %v; want 1 (NORMAL)", name, mode, err)
		}
	}
}
