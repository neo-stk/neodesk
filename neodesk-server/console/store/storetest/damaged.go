package storetest

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Damaged is a database whose table broken can't be read, with the error a
// read of it gives.
func Damaged(t testing.TB) (*store.DB, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "db.sqlite3")
	db, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), `CREATE TABLE broken (a TEXT)`); err != nil {
		t.Fatal(err)
	}
	var page, size int64
	if err := db.QueryRow(t.Context(), `SELECT rootpage, (SELECT page_size FROM pragma_page_size) FROM sqlite_master WHERE name = 'broken'`).Scan(&page, &size); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt(bytes.Repeat([]byte{0xff}, int(size)), (page-1)*size)
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	open := func() *store.DB {
		db, err := store.OpenSQLite(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		return db
	}
	_, damage := open().Exec(t.Context(), `UPDATE broken SET a = ''`)
	// another one: it doesn't know of the damage yet
	return open(), damage
}
