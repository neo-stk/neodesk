package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/backup"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/updater"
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

// A database with a damaged table can't be copied by SQLite. Accepted, its
// files are copied as they are: Go back restores everything else.
func TestApplianceSnapshotOfADamagedDatabase(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path, dest := filepath.Join(dir, "db.sqlite3"), filepath.Join(dir, "snapshot.sqlite3")
	server, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE TABLE devices (id TEXT)`, `INSERT INTO devices VALUES ('kept')`,
		`CREATE TABLE chat (t TEXT)`, `INSERT INTO chat VALUES ('lost')`,
	} {
		if _, err := server.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	var root, size int64
	if err := server.QueryRow(ctx, `SELECT rootpage, (SELECT page_size FROM pragma_page_size) FROM sqlite_master WHERE name = 'chat'`).Scan(&root, &size); err != nil {
		t.Fatal(err)
	}
	server.Close()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteAt(bytes.Repeat([]byte{0xff}, int(size)), (root-1)*size); err != nil {
		t.Fatal(err)
	}
	f.Close()

	// The server runs on and has a change in its write-ahead log
	server, err = store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if _, err := server.Exec(ctx, `INSERT INTO devices VALUES ('new')`); err != nil {
		t.Fatal(err)
	}
	if err := snapshotApplianceDB(ctx, path, dest); err == nil {
		t.Fatal("SQLite copied a damaged database; the copy of the files isn't needed any more")
	}
	if err := copyApplianceDBFiles(ctx, path, dest); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.OpenSQLite(dest)
	if err != nil {
		t.Fatal(err)
	}
	defer snapshot.Close()
	var devices string
	if err := snapshot.QueryRow(ctx, `SELECT group_concat(id) FROM devices`).Scan(&devices); err != nil || devices != "kept,new" {
		t.Errorf("snapshot holds devices %q (%v), want both", devices, err)
	}
}

func TestAcceptMissing(t *testing.T) {
	whole := &backup.IncompleteError{Missing: []backup.Missing{{Table: "chat", Reason: "damaged"}, {Part: "certs/", Reason: "denied"},
		{Part: "goserver/db_v2.sqlite3", Reason: "damaged"}}}
	missing := whole.Lost()
	if whole.Missing = whole.Missing[2:]; len(missing) != 2 || len(whole.Lost()) != 1 {
		t.Errorf("lost with a damaged table %v, without one %v; want the file named only without", missing, whole.Lost())
	}
	if err := acceptMissing(missing, []string{"certs/", "chat"}); err != nil {
		t.Errorf("both accepted: %v", err)
	}
	var lacks *updater.BackupLacksError
	if err := acceptMissing(missing, []string{"chat"}); !errors.As(err, &lacks) || len(lacks.Missing) != 2 {
		t.Errorf("one accepted: %v, want an error that names both", err)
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
