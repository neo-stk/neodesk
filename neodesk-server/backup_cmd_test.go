package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console"
	"github.com/neodeskapp/neodesk/neodesk-server/console/backup"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// neodesk-server backup writes the archive the console's full backup
// makes, from the server's database on SQLite and PostgreSQL, with the
// console's files and the server's keys, into the folder --out names, and
// prints its path (L73).
func TestBackupCommand(t *testing.T) {
	storetest.Each(t, func(t *testing.T, sdb *store.DB) {
		sdb = storetest.Prepare(t, sdb, storetest.GoServerFirst)
		ctx := context.Background()
		if _, err := sdb.Exec(ctx, `INSERT INTO settings (key, value) VALUES ('backup_probe', 'kept')`); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		keys, data, console := filepath.Join(dir, "keys"), filepath.Join(dir, "data"), filepath.Join(dir, "console")
		for _, d := range []string{keys, data, console} {
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		for path, text := range map[string]string{
			filepath.Join(keys, "id_ed25519.pub"): "PUBKEY",
			filepath.Join(console, ".env"):        "PORT=5000\n",
		} {
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		for key, value := range map[string]string{
			"KEYS_PATH": keys, "DATA_DIR": data, "CONSOLE_DIR": console,
			"DATABASE_URL": "", "DB_URL": "", "DB_TYPE": "", "DB_PATH": "", "DOCKER": "false",
		} {
			t.Setenv(key, value)
		}
		if dsn := storetest.DSN(t, sdb); sdb.IsPostgres() {
			t.Setenv("DATABASE_URL", dsn)
		} else {
			t.Setenv("DB_PATH", dsn)
		}

		out := filepath.Join(dir, "out")
		var stdout, stderr strings.Builder
		if code := subcommands["backup"].run([]string{"--out", out}, strings.NewReader(""), &stdout, &stderr); code != 0 {
			t.Fatalf("backup: %d %q %q", code, stdout.String(), stderr.String())
		}
		path := strings.TrimSpace(stdout.String())
		if filepath.Dir(path) != out || !strings.HasPrefix(filepath.Base(path), "neodesk-backup-") || !strings.HasSuffix(path, ".tar.gz") {
			t.Fatalf("archive path %q", path)
		}
		if info, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
			t.Fatalf("archive file: %v %v", info, err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		files, err := backup.ExtractTarGz(raw, backup.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		manifest, _ := files.Get("manifest.json")
		dump, _ := files.Get("console/data.json")
		env, _ := files.Get("console/.env")
		pub, _ := files.Get("goserver/id_ed25519.pub")
		// In a container (/.dockerenv, as in the dev image) the console takes its
		// settings from the environment and the archive holds no .env (L557)
		wantEnv := "PORT=5000\n"
		if _, err := os.Stat("/.dockerenv"); err == nil {
			wantEnv = ""
		}
		if !bytes.Contains(manifest, []byte(`"_format": "neodesk-full-backup"`)) || !bytes.Contains(dump, []byte("backup_probe")) ||
			string(env) != wantEnv || string(pub) != "PUBKEY" {
			t.Errorf("archive holds %v; manifest %s", files.Names(), manifest)
		}
		file, ok := files.Get("goserver/db_v2.sqlite3")
		if sdb.IsPostgres() == ok || (ok && !bytes.HasPrefix(file, []byte("SQLite format 3\x00"))) {
			t.Errorf("the server's SQLite file in the archive: %v (%d bytes)", ok, len(file))
		}

		if code := subcommands["backup"].run([]string{"--out", out, "extra"}, strings.NewReader(""), &stdout, &stderr); code != 2 {
			t.Errorf("backup with an extra argument: %d, want 2", code)
		}
	})
}

// A table that can't be read: the command keeps the archive, prints its path
// and ends with 1, and the last line on standard error names the table. Of
// such archives only the newest stays.
func TestBackupCommandNamesWhatItCouldNotRead(t *testing.T) {
	sdb := storetest.Prepare(t, storetest.SQLite(t), storetest.GoServerFirst)
	for _, q := range []string{`CREATE TABLE unreadable (a TEXT)`, `INSERT INTO unreadable VALUES ('not json')`, `ALTER TABLE unreadable ADD COLUMN b TEXT AS (json(a))`} {
		if _, err := sdb.Exec(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	dir := t.TempDir()
	for key, value := range map[string]string{
		"KEYS_PATH": dir, "DATA_DIR": dir, "CONSOLE_DIR": dir,
		"DATABASE_URL": "", "DB_URL": "", "DB_TYPE": "", "DB_PATH": storetest.DSN(t, sdb), "DOCKER": "false",
	} {
		t.Setenv(key, value)
	}
	// a folder that is named may be shared with other servers: nothing goes
	for _, c := range []struct {
		folder string
		args   []string
		files  int
	}{{"scheduled-backups", nil, 1}, {"out", []string{"--out", filepath.Join(dir, "out")}, 3}} {
		out := filepath.Join(dir, c.folder)
		older := filepath.Join(out, "neodesk-backup-2020-01-01-00-00-00-incomplete.tar.gz")
		if err := os.MkdirAll(backup.RecordingsBeside(older), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(older, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(older, time.Unix(1, 0), time.Unix(1, 0)); err != nil {
			t.Fatal(err)
		}
		var stdout, stderr strings.Builder
		code := subcommands["backup"].run(c.args, strings.NewReader(""), &stdout, &stderr)
		path := strings.TrimSpace(stdout.String())
		lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
		if last := lines[len(lines)-1]; code != 1 || !strings.HasPrefix(last, "neodesk-server backup: the backup is incomplete, it lacks unreadable (") {
			t.Errorf("exit %d, %q", code, stderr.String())
		}
		files, _ := filepath.Glob(filepath.Join(out, "*"))
		if len(files) != c.files || !slices.Contains(files, path) || !strings.HasSuffix(path, "-incomplete.tar.gz") {
			t.Errorf("%s: printed %q, in the folder %q", c.folder, path, files)
		}
	}
}

// TestBackupLeavesRecordingsOutUnlessAsked: the full backup holds neither
// the session recordings nor the recordings key; --recordings copies both
// into a folder beside the archive.
func TestBackupLeavesRecordingsOutUnlessAsked(t *testing.T) {
	storetest.Each(t, func(t *testing.T, sdb *store.DB) {
		sdb = storetest.Prepare(t, sdb, storetest.GoServerFirst)
		dir := t.TempDir()
		data := filepath.Join(dir, "data")
		for key, value := range map[string]string{
			"KEYS_PATH": filepath.Join(dir, "keys"), "DATA_DIR": data, "CONSOLE_DIR": filepath.Join(dir, "console"),
			"DATABASE_URL": "", "DB_URL": "", "DB_TYPE": "", "DB_PATH": "", "DOCKER": "false",
		} {
			t.Setenv(key, value)
		}
		dsn := storetest.DSN(t, sdb)
		if sdb.IsPostgres() {
			t.Setenv("DATABASE_URL", dsn)
		} else {
			t.Setenv("DB_PATH", dsn)
		}
		base := console.RecordingsDir(data, dsn, "", sdb.IsPostgres())
		piece := filepath.Join(base, "recordings", "0123456789abcdef", "p", "000000000000000")
		if err := os.MkdirAll(filepath.Dir(piece), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(piece, []byte("RECORDED-SCREEN"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, "recordings.key"), []byte("KEY\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		out := filepath.Join(dir, "out")
		var stdout, stderr strings.Builder
		if code := subcommands["backup"].run([]string{"--out", out}, strings.NewReader(""), &stdout, &stderr); code != 0 {
			t.Fatalf("backup: %d %q", code, stderr.String())
		}
		path := strings.TrimSpace(stdout.String())
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte("RECORDED-SCREEN")) || bytes.Contains(raw, []byte("recordings.key")) {
			t.Fatal("the archive holds a recording or the recordings key")
		}
		files, err := backup.ExtractTarGz(raw, backup.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range files.Names() {
			if strings.Contains(name, "recordings") || strings.HasSuffix(name, "000000000000000") {
				t.Fatalf("the archive holds %s", name)
			}
		}
		if _, err := os.Stat(strings.TrimSuffix(path, ".tar.gz") + "-recordings"); !os.IsNotExist(err) {
			t.Fatalf("a recordings folder without --recordings: %v", err)
		}

		stdout.Reset()
		if code := subcommands["backup"].run([]string{"--out", filepath.Join(dir, "out2"), "--recordings"}, strings.NewReader(""), &stdout, &stderr); code != 0 {
			t.Fatalf("backup --recordings: %d %q", code, stderr.String())
		}
		lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
		if len(lines) != 2 {
			t.Fatalf("output %q", stdout.String())
		}
		copied, err := os.ReadFile(filepath.Join(lines[1], "recordings", "0123456789abcdef", "p", "000000000000000"))
		if err != nil || string(copied) != "RECORDED-SCREEN" {
			t.Fatalf("copied recording: %q %v", copied, err)
		}
		if key, err := os.ReadFile(filepath.Join(lines[1], "recordings.key")); err != nil || string(key) != "KEY\n" {
			t.Fatalf("copied key: %q %v", key, err)
		}
	})
}
