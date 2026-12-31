package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	consoleconfig "github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The off-site backup takes the key of the integrations' secrets into the
// keys repository and nowhere else: without it a restored server holds
// the sealed webhook secrets and tokens and can't open them.
func TestOffsiteStagesIntegrationsKey(t *testing.T) {
	root := t.TempDir()
	server := filepath.Join(root, "server")
	consoleData := filepath.Join(root, "console-data")
	for _, dir := range []string{server, consoleData} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("NEODESK_ENV_FILE", "")
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(server, "id_ed25519"), "server-key")
	const key = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\n"

	for _, tc := range []struct {
		name, keysPath, keyDir string
	}{
		{"keys folder", server, server},
		{"data folder without a keys folder", "", consoleData},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := filepath.Join(tc.keyDir, integrations.KeyFileName)
			write(source, key)
			t.Cleanup(func() { os.Remove(source) })
			data, keys := filepath.Join(t.TempDir(), "data"), filepath.Join(t.TempDir(), "keys")
			cfg := &config.Config{KeyFile: filepath.Join(server, "id_ed25519")}
			panel := &consoleconfig.Config{KeysPath: tc.keysPath, DataDir: consoleData, EnvPath: filepath.Join(root, "absent.env")}
			if err := stageRecoveryFiles(context.Background(), data, keys, offsiteConfig{}, cfg, panel, server, "", false); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(filepath.Join(keys, "server", integrations.KeyFileName))
			if err != nil {
				t.Fatalf("the keys repository lacks the integrations key: %v", err)
			}
			if string(got) != key {
				t.Fatalf("staged key = %q, want %q", got, key)
			}
			if _, err := os.Stat(filepath.Join(data, "server", integrations.KeyFileName)); !os.IsNotExist(err) {
				t.Fatalf("the data repository holds the integrations key: %v", err)
			}
		})
	}
}

// PostgreSQL and its tools refuse the settings of the server's pool that a
// database address may carry: the off-site backup leaves them out and
// keeps the rest.
func TestOffsiteAddressWithoutPoolSettings(t *testing.T) {
	for dsn, want := range map[string]string{
		"postgres://neodesk:p%40ss@db:5432/neodesk?pool_max_conns=20&sslmode=require": "postgres://neodesk:p%40ss@db:5432/neodesk?sslmode=require",
		"postgres://neodesk@db/neodesk?pool_max_conns=20&pool_min_conns=2":            "postgres://neodesk@db/neodesk",
		"postgres://neodesk@db/neodesk?sslmode=disable":                               "postgres://neodesk@db/neodesk?sslmode=disable",
	} {
		if got := withoutPoolSettings(dsn); got != want {
			t.Errorf("%s: %s, want %s", dsn, got, want)
		}
	}
}

// An off-site backup of a damaged SQLite file fails and names the table.
func TestOffsiteNamesADamagedTable(t *testing.T) {
	path := filepath.Join(t.TempDir(), "db.sqlite3")
	db, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`CREATE TABLE sound (a TEXT)`, `CREATE TABLE damaged (a TEXT)`, `INSERT INTO damaged VALUES ('x')`} {
		if _, err := db.Exec(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	var page, size int64
	err = db.QueryRow(t.Context(), `SELECT rootpage, (SELECT page_size FROM pragma_page_size) FROM sqlite_master WHERE name = 'damaged'`).Scan(&page, &size)
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.WriteAt(bytes.Repeat([]byte{0xff}, int(size)), (page-1)*size)
	if err := errors.Join(err, f.Close()); err != nil {
		t.Fatal(err)
	}
	err = snapshotRecoverySQLite(t.Context(), path, filepath.Join(t.TempDir(), "copy", "db.sqlite3"))
	if err == nil || !strings.Contains(err.Error(), "it lacks damaged (") {
		t.Errorf("error %v", err)
	}
}

// Ticket and chat files are copied after the database: an upload writes its
// file first, so whatever the copied database names was there.
func TestOffsiteCopiesFilesAfterTheDatabase(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	server := filepath.Join(root, "server")
	consoleDir := filepath.Join(root, "console")
	consoleData := filepath.Join(root, "console-data")
	attachments := filepath.Join(consoleDir, "data", "attachments")
	chatFiles := filepath.Join(consoleDir, "data", "chat-files")
	for _, dir := range []string{server, consoleData, attachments, chatFiles} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("NEODESK_ENV_FILE", "")
	if err := os.WriteFile(filepath.Join(server, "id_ed25519"), []byte("server-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	dsn := filepath.Join(server, "db.sqlite3")
	db, err := store.OpenSQLite(dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(ctx, "CREATE TABLE ticket_attachments (storage_path TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{KeyFile: filepath.Join(server, "id_ed25519")}
	panel := &consoleconfig.Config{ConsoleDir: consoleDir, DataDir: consoleData, EnvPath: filepath.Join(root, "absent.env")}

	// 1. An attachment and chat file uploaded after stageRecoveryFiles but
	// before copyRecoveryDatabase must still be present in the staged backup.
	data, keys := filepath.Join(t.TempDir(), "data"), filepath.Join(t.TempDir(), "keys")
	if err := stageRecoveryFiles(ctx, data, keys, offsiteConfig{}, cfg, panel, server, dsn, false); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(attachments, "receipt.pdf"), []byte("receipt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(chatFiles, "note.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "INSERT INTO ticket_attachments VALUES ('/old/receipt.pdf')"); err != nil {
		t.Fatal(err)
	}
	if _, err := copyRecoveryDatabase(ctx, dsn, data, keys, false, chatFiles, attachments); err != nil {
		t.Fatal(err)
	}
	if raw, err := os.ReadFile(filepath.Join(data, "console/data/attachments/receipt.pdf")); err != nil || string(raw) != "receipt" {
		t.Fatalf("staged attachment: %q %v", raw, err)
	}
	if raw, err := os.ReadFile(filepath.Join(data, "console/data/chat-files/note.txt")); err != nil || string(raw) != "hello" {
		t.Fatalf("staged chat file: %q %v", raw, err)
	}

	// 2. A file that is gone doesn't keep the rest from being backed up.
	if err := os.Remove(filepath.Join(attachments, "receipt.pdf")); err != nil {
		t.Fatal(err)
	}
	data2, keys2 := filepath.Join(t.TempDir(), "data"), filepath.Join(t.TempDir(), "keys")
	if err := stageRecoveryFiles(ctx, data2, keys2, offsiteConfig{}, cfg, panel, server, dsn, false); err != nil {
		t.Fatal(err)
	}
	if _, err := copyRecoveryDatabase(ctx, dsn, data2, keys2, false, chatFiles, attachments); err != nil {
		t.Fatalf("a missing attachment stops the backup: %v", err)
	}
	copied, err := store.OpenSQLite(filepath.Join(data2, recoverySQLite))
	if err != nil {
		t.Fatal(err)
	}
	defer copied.Close()
	if gone, err := missingRecoveryAttachments(ctx, copied, filepath.Join(data2, "console/data/attachments")); err != nil || len(gone) != 1 || gone[0] != "receipt.pdf" {
		t.Errorf("missing attachments: %v (%v), want receipt.pdf", gone, err)
	}
}
