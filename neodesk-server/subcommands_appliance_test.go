package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	gosrvdb "github.com/neodeskapp/neodesk/neodesk-server/db"
)

// The snapshot Go back restores is one file with everything the running
// server committed, the writes of its -wal file and the private table too,
// and nothing of a write that is still going on.
func TestApplianceDatabaseSnapshotWhileTheServerWrites(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	server, err := store.OpenSQLite(filepath.Join(dir, "db.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	for _, q := range []string{
		`CREATE TABLE devices (id TEXT)`, `INSERT INTO devices VALUES ('committed')`,
		`CREATE TABLE ` + gosrvdb.PrivateTable + ` (key TEXT)`, `INSERT INTO ` + gosrvdb.PrivateTable + ` VALUES ('kept')`,
	} {
		if _, err := server.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	dest := filepath.Join(dir, "snapshot.sqlite3")
	err = server.InTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO devices VALUES ('half written')`); err != nil {
			return err
		}
		return snapshotApplianceDB(ctx, filepath.Join(dir, "db.sqlite3"), dest)
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.OpenSQLite(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Close()
	var devices, private string
	if err := snapshot.QueryRow(ctx, `SELECT (SELECT group_concat(id) FROM devices), (SELECT group_concat(key) FROM `+gosrvdb.PrivateTable+`)`).Scan(&devices, &private); err != nil {
		t.Fatal(err)
	}
	if devices != "committed" || private != "kept" {
		t.Errorf("snapshot holds devices %q and private rows %q", devices, private)
	}
}

// A copy takes the place of what has its name: a link there is replaced and
// the file it names stays as it is, and nothing else is left in the folder.
func TestCopyFileExactReplacesWhatIsThere(t *testing.T) {
	dir := t.TempDir()
	src, other, dst := filepath.Join(dir, "src"), filepath.Join(dir, "other"), filepath.Join(dir, "to", "dst")
	if err := os.Mkdir(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{src: "new", other: "kept"} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(other, dst); err != nil {
		t.Skipf("no links here: %v", err)
	}
	if err := copyFileExact(src, dst, 0o644); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(dst); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("dst is no file of its own: %v %v", info, err)
	}
	for path, want := range map[string]string{dst: "new", other: "kept"} {
		if got, err := os.ReadFile(path); err != nil || string(got) != want {
			t.Errorf("%s holds %q (%v), want %q", path, got, err, want)
		}
	}
	if entries, _ := os.ReadDir(filepath.Dir(dst)); len(entries) != 1 {
		t.Errorf("the folder holds %d entries, want 1", len(entries))
	}
}
