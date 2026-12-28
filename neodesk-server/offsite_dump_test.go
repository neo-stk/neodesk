package main

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// emptyPostgres is the URL of a new database on the test server, which goes
// with the test.
func emptyPostgres(t *testing.T) string {
	t.Helper()
	dsn := os.Getenv("NEODESK_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set NEODESK_TEST_POSTGRES_DSN to run against PostgreSQL")
	}
	admin, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("recovery_%d", time.Now().UnixNano())
	if _, err := admin.Exec(t.Context(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)")
		_ = admin.Close(context.Background())
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

// TestRecoveryLoadsADump: a plain pg_dump file is restored with its tables,
// its data as it was (backslashes, line breaks, nulls) and the recordings'
// new folder, all of it or nothing. A file with a command of psql in it is
// refused.
func TestRecoveryLoadsADump(t *testing.T) {
	const tables = `--
-- PostgreSQL database dump
--

\restrict AbC123

SET statement_timeout = 0;
SET client_encoding = 'UTF8';
SELECT pg_catalog.set_config('search_path', '', false);

CREATE TABLE public.recording_recordings (id text NOT NULL, storage text, location text);
CREATE TABLE public.server_config (
    key text NOT NULL,
    value text
);

`
	const rows = `COPY public.recording_recordings (id, storage, location) FROM stdin;
r1	s3	old
\.

COPY public.server_config (key, value) FROM stdin;
\\echo in the data	a\nb\\c
nothing	\N
recording_folder	/old
\.

`
	const end = `ALTER TABLE ONLY public.server_config
    ADD CONSTRAINT server_config_pkey PRIMARY KEY (key);

\unrestrict AbC123

`
	restore := func(dsn, dump string) error {
		path := filepath.Join(t.TempDir(), "database.sql")
		if err := os.WriteFile(path, []byte(dump), 0o600); err != nil {
			t.Fatal(err)
		}
		return restoreRecoveryPG(t.Context(), dsn, path, "/srv/recordings", true)
	}
	dsn := emptyPostgres(t)
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	count := func() (n int) {
		t.Helper()
		if err := conn.QueryRow(t.Context(), `SELECT COUNT(*) FROM pg_tables WHERE schemaname = 'public'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for name, dump := range map[string]string{
		"a command of psql":          tables + "\\echo tables\n" + rows + end,
		"a command within a line":    tables + "SELECT 1 \\g\n" + rows + end,
		"data without its end":       tables + strings.TrimSuffix(rows, "\\.\n\n"),
		"an error in its last lines": tables + rows + "SELECT nothing FROM nowhere;\n",
		"a command after the data":   tables + rows + "\\echo data\n" + end,
	} {
		if err := restore(dsn, dump); err == nil {
			t.Errorf("%s: restored", name)
		}
		if n := count(); n != 0 {
			t.Fatalf("%s: %d tables are left", name, n)
		}
	}
	if err := restore(dsn, tables+rows+end); err != nil {
		t.Fatal(err)
	}
	var value, storage, location string
	if err := conn.QueryRow(t.Context(), `SELECT value FROM server_config WHERE key = '\echo in the data'`).Scan(&value); err != nil || value != "a\nb\\c" {
		t.Errorf("the data: %q %v", value, err)
	}
	if err := conn.QueryRow(t.Context(), `SELECT storage, location FROM recording_recordings`).Scan(&storage, &location); err != nil || storage != "folder" || location != "/srv/recordings" {
		t.Errorf("the recordings: %q %q %v", storage, location, err)
	}
	var left int
	if err := conn.QueryRow(t.Context(), `SELECT COUNT(*) FROM server_config WHERE key = 'recording_folder' OR value IS NULL`).Scan(&left); err != nil || left != 1 {
		t.Errorf("%d rows, want the null one alone (%v)", left, err)
	}
}

// TestRecoveryTakesFilesAndFolders: a restored snapshot is files and
// folders, as a backup writes it.
func TestRecoveryTakesFilesAndFolders(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege on Windows")
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "payload", "console"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "payload", "manifest.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := onlyRecoveryFiles(dir); err != nil {
		t.Errorf("files and folders: %v", err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(dir, "payload", "data")); err != nil {
		t.Fatal(err)
	}
	if err := onlyRecoveryFiles(dir); err == nil || !strings.Contains(err.Error(), filepath.Join("payload", "data")) {
		t.Errorf("a link: %v", err)
	}
}
