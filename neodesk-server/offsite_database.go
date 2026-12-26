package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/neodeskapp/neodesk/neodesk-server/console/backup"
	"github.com/neodeskapp/neodesk/neodesk-server/console/recordings"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/crypto/devicevault"
	gosrvdb "github.com/neodeskapp/neodesk/neodesk-server/db"
)

func snapshotRecoverySQLite(ctx context.Context, source, dest string) error {
	db, closeDB, err := openBackupStore(ctx, source)
	if err != nil {
		return err
	}
	defer closeDB()
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return err
	}
	if err := backup.CopySQLiteTo(ctx, db, dest); err != nil {
		// SQLite doesn't say which table is damaged
		if dump, dumpErr := backup.DumpAllTables(ctx, db); dumpErr == nil && len(dump.Missing) > 0 {
			return fmt.Errorf("%w: %w", err, &backup.IncompleteError{Missing: dump.Missing})
		}
		return err
	}
	return os.Chmod(dest, 0o600)
}

func copyRecoveryDatabase(ctx context.Context, dsn, data, keys string, postgres bool) (bool, error) {
	var hasRecordings bool
	copyReferencedFiles := func(db store.Querier) error {
		if err := checkRecoveryDeviceKey(ctx, db, filepath.Join(keys, "server", devicevault.KeyFileName)); err != nil {
			return err
		}
		var err error
		hasRecordings, err = recordings.CopyForRecovery(ctx, db, filepath.Join(keys, recoveryRecordingKey(postgres)),
			&recordings.Folder{Root: filepath.Join(data, recoveryRecordingsFolder(postgres))})
		return err
	}
	if !postgres {
		path := filepath.Join(data, recoverySQLite)
		if err := snapshotRecoverySQLite(ctx, dsn, path); err != nil {
			return false, err
		}
		db, closeDB, err := openBackupStore(ctx, path)
		if err != nil {
			return false, err
		}
		defer closeDB()
		err = copyReferencedFiles(db)
		return hasRecordings, err
	}
	db, closeDB, err := openBackupStore(ctx, dsn)
	if err != nil {
		return false, errors.New("could not connect to source PostgreSQL database")
	}
	defer closeDB()
	err = db.InSnapshot(ctx, func(tx *store.Tx) error {
		if err := tx.NoTimeLimits(ctx); err != nil {
			return err
		}
		var id string
		if err := tx.QueryRow(ctx, `SELECT pg_export_snapshot()`).Scan(&id); err != nil {
			return err
		}
		dest := filepath.Join(data, recoveryPG)
		if err := runRecoveryPG(ctx, dsn, "pg_dump", "--no-owner", "--no-acl", "--exclude-table-data", "*."+gosrvdb.PrivateTable, "--snapshot", id, "--file", dest); err != nil {
			return err
		}
		if err := os.Chmod(dest, 0o600); err != nil {
			return err
		}
		return copyReferencedFiles(tx)
	})
	return hasRecordings, err
}

func checkRecoveryDeviceKey(ctx context.Context, db store.Querier, path string) error {
	err := validateRecoveryDeviceKey(path)
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, table := range []string{"org_peer_credentials", "device_signin", "device_passwords"} {
		var exists bool
		query := db.Pick(`SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE name = ?)`, `SELECT to_regclass(?) IS NOT NULL`)
		if err := db.QueryRow(ctx, query, table).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			continue
		}
		if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM `+table+` WHERE key_id = ?)`, devicevault.KeyID).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return fmt.Errorf("%s needs the missing device vault key", table)
		}
	}
	return nil
}

func recoveryRecordingsFolder(postgres bool) string {
	if postgres {
		return "data/recordings"
	}
	return "server/recordings"
}

func restoreRecoverySQLite(ctx context.Context, path, recordingsDir string, hasRecordings bool) error {
	db, closeDB, err := openBackupStore(ctx, path)
	if err != nil {
		return err
	}
	defer closeDB()
	var result string
	if err := db.QueryRow(ctx, `PRAGMA integrity_check`).Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return errors.New("restored SQLite database failed its integrity check")
	}
	if !hasRecordings {
		return nil
	}
	return db.InTx(ctx, func(tx *store.Tx) error {
		queries := recordings.RecoveryLocationSQL("?")
		if _, err := tx.Exec(ctx, queries[0], recordingsDir); err != nil {
			return err
		}
		for _, query := range queries[1:] {
			if _, err := tx.Exec(ctx, query); err != nil {
				return err
			}
		}
		return nil
	})
}

func restoreRecoveryPG(ctx context.Context, dsn, stage, dump, recordingsDir string, hasRecordings bool) error {
	conn, err := pgx.Connect(ctx, withoutPoolSettings(dsn))
	if err != nil {
		return errors.New("could not connect to destination PostgreSQL database")
	}
	defer conn.Close(context.Background())
	var acquired bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(374196, 1)`).Scan(&acquired); err != nil {
		return err
	}
	if !acquired {
		return errors.New("another recovery is using the PostgreSQL database")
	}
	var populated bool
	err = conn.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname NOT IN ('pg_catalog', 'information_schema') AND n.nspname NOT LIKE 'pg_%'
	)`).Scan(&populated)
	if err != nil {
		return err
	}
	if populated {
		return errors.New("the destination PostgreSQL database must be empty")
	}
	args := []string{"--no-psqlrc", "--single-transaction", "--set", "ON_ERROR_STOP=1", "--file", dump}
	if hasRecordings {
		path := filepath.Join(stage, "relocate.sql")
		sql := "SET search_path = public, pg_catalog;\n" + strings.Join(recordings.RecoveryLocationSQL(":'recordings_dir'"), ";\n") + ";\n"
		if err := os.WriteFile(path, []byte(sql), 0o600); err != nil {
			return err
		}
		args = append(args, "--set", "recordings_dir="+recordingsDir, "--file", path)
	}
	return runRecoveryPG(ctx, dsn, "psql", args...)
}

// withoutPoolSettings is a PostgreSQL URL without pool_max_conns and the
// other settings of the server's pool. PostgreSQL refuses a connection that
// names them, and so do its tools.
func withoutPoolSettings(dsn string) string {
	u, err := url.Parse(dsn)
	if err != nil {
		return dsn
	}
	query := u.Query()
	for name := range query {
		if strings.HasPrefix(name, "pool_") {
			query.Del(name)
		}
	}
	u.RawQuery = query.Encode()
	return u.String()
}

func runRecoveryPG(ctx context.Context, dsn, tool string, args ...string) error {
	u, err := url.Parse(withoutPoolSettings(dsn))
	if err != nil || u.Host == "" {
		return errors.New("invalid PostgreSQL destination or source URL")
	}
	var password string
	if u.User != nil {
		password, _ = u.User.Password()
		u.User = url.User(u.User.Username())
	}
	query := u.Query()
	if query.Has("password") {
		password = query.Get("password")
		query.Del("password")
	}
	u.RawQuery = query.Encode()
	args = append(args, "--dbname", u.String(), "--no-password")
	cmd := exec.CommandContext(ctx, tool, args...)
	if password != "" {
		cmd.Env = append(os.Environ(), "PGPASSWORD="+password)
	}
	var said bytes.Buffer
	if tool == "pg_dump" {
		// it names the table it could not read; the other tools may print rows
		cmd.Stderr = &said
	}
	if err := cmd.Run(); err != nil {
		if text := strings.Join(strings.Fields(said.String()), " "); text != "" {
			return fmt.Errorf("%w: %.600s", err, text)
		}
		return fmt.Errorf("%s: %w", tool, err)
	}
	return nil
}
