package backup

import (
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
)

// Hand-made deflate streams for the rules of zlib that random input
// rarely reaches.

func gzipOf(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if _, err := zw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// Parts that are not asked for are skipped, whatever the archive holds.
func TestUnchosenPartsStay(t *testing.T) {
	src := newInstall(t, "sqlite")
	src.seed(t)
	archive, _, err := src.service(t, "x").CreateFullBackup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	dst := newInstall(t, "sqlite")
	res, err := dst.service(t, "x").RestoreFullBackup(context.Background(), archive, RestoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Restored) != 0 || strings.Join(res.Skipped, ",") != "database,uploads,secrets/keys,.env,goserver-db" || res.RequiresRestart {
		t.Errorf("result %+v", res)
	}
	for _, path := range []string{dst.envFile, filepath.Join(dst.keysPath, "id_ed25519"), filepath.Join(dst.dataDir, "uploads")} {
		if _, err := os.Stat(path); err == nil {
			t.Errorf("%s was written", path)
		}
	}
	if rows := snapshot(t, dst.db)["folders"]; len(rows) != 0 {
		t.Errorf("folders %q", rows)
	}
}

// A table whose name is no plain identifier is neither dumped nor
// restored.
func TestTablesWithOddNames(t *testing.T) {
	in := newInstall(t, "sqlite")
	mustExec(t, in.db, `CREATE TABLE "odd-name" (a TEXT)`)
	mustExec(t, in.db, `INSERT INTO "odd-name" VALUES ('in the table')`)
	dump, err := DumpAllTables(context.Background(), in.db)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(dump.JSON), "odd-name") || !strings.Contains(string(dump.JSON), `"folders":[`) {
		t.Errorf("dump %.200s", dump.JSON)
	}
	parsed, err := branding.ParseJSON([]byte(`{"tables":{"odd-name":[{"a":"from the dump"}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := importAllTables(context.Background(), in.db, parsed, time.Now, nil, 0)
	if err != nil || strings.Join(res.Skipped, ",") != "odd-name" || len(res.Restored) != 0 {
		t.Errorf("import %+v %v", res, err)
	}
	if rows := snapshot(t, in.db)["odd-name"]; strings.Join(rows, ",") != "'in the table'" {
		t.Errorf("odd-name %q", rows)
	}
}

// A temporary folder without room costs the backup nothing: the copy of
// the SQLite file is made beside the database, and nothing of it stays.
func TestTheSQLiteCopyGoesBesideTheDatabase(t *testing.T) {
	in := newInstall(t, "sqlite")
	beside := filepath.Dir(in.dbPath)
	left, busy := filepath.Join(beside, copyFolder+"left"), filepath.Join(beside, copyFolder+"busy")
	for _, dir := range []string{left, busy} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	before := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(left, before, before); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(name, filepath.Join(beside, "missing"))
	}
	ctx := context.Background()
	archive, _, err := in.service(t, "x").CreateFullBackup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	files, err := ExtractTarGz(archive, Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := files.Get("goserver/db_v2.sqlite3"); !bytes.HasPrefix(data, []byte(sqliteHeader)) {
		t.Errorf("the archive has no SQLite file, but %v", files.Names())
	}
	if dirs, _ := filepath.Glob(filepath.Join(beside, copyFolder+"*")); len(dirs) != 1 || dirs[0] != busy {
		t.Errorf("folders beside the database: %v", dirs)
	}
	if _, err := copySQLite(ctx, in.db, filepath.Join(beside, "gone", "db.sqlite3")); err == nil || !strings.Contains(err.Error(), "beside the database: ") {
		t.Errorf("without room in both: %v", err)
	}
}

func TestDumpTables(t *testing.T) {
	const dump = `{"_engine":"sqlite","tables":{"a":[{"tables":"x\"}]:{","n":[1,{"b":2}]},{}],"users":[]}}`
	if names, err := DumpTables(strings.NewReader(dump)); err != nil || strings.Join(names, " ") != "a users" {
		t.Errorf("tables %v, %v", names, err)
	}
	for _, text := range []string{"", dump[:40], dump[:len(dump)-1]} {
		if _, err := DumpTables(strings.NewReader(text)); err == nil {
			t.Errorf("%q does not count as broken off", text)
		}
	}
	if names, err := DumpTables(strings.NewReader(`{"_engine":"sqlite","tables":{}}`)); err != nil || len(names) != 0 {
		t.Errorf("no tables: %v, %v", names, err)
	}
}
