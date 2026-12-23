package db

import (
	"path/filepath"
	"testing"
)

// The API server's connection shares the file with the console's, so its
// commits must not wait for the disk under the write lock either (#1127).
func TestSQLiteCommitsDontWaitForTheDisk(t *testing.T) {
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "sync.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var mode int
	if err := s.db.QueryRow("PRAGMA synchronous").Scan(&mode); err != nil || mode != 1 {
		t.Fatalf("synchronous = %d, %v; want 1 (NORMAL)", mode, err)
	}
}
