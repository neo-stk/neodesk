package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/neodeskapp/neodesk/neodesk-server/console"
	"github.com/neodeskapp/neodesk/neodesk-server/console/backup"
	consoleconfig "github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/recordings"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/settingsbackup"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/envvar"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/fixedpath"
	"github.com/neodeskapp/neodesk/neodesk-server/logging"
)

const backupUsage = "backup [--out DIR] [--db DSN] [--recordings] | backup --offsite FILE [--db DSN]  write a local or encrypted off-site backup"

// backupTimeout bounds a backup command: the dump, the SQLite copy and
// the files.
const backupTimeout = 30 * time.Minute

// runBackup is neodesk-server backup: the archive the console's full
// backup makes (settings, Backup), written into --out (default
// scheduled-backups in DATA_DIR) with mode 0600, and its path printed on
// standard output. The database is --db, else DATABASE_URL (DB_URL and
// DB_TYPE as the server reads them), else DB_PATH; the other paths come
// from the environment as the console reads it. Exit status 0 when the
// archive is written, 1 when it is not or lacks something, 2 for wrong
// arguments. The last line on standard error is then the reason.
func runBackup(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("backup", flag.ContinueOnError)
	flags.SetOutput(stderr)
	out := flags.String("out", "", "the folder the archive goes into (default: scheduled-backups in DATA_DIR)")
	dsn := flags.String("db", "", "the server's database, a SQLite file or a postgres:// URL (default: DATABASE_URL, else DB_PATH)")
	withRecordings := flags.Bool("recordings", false, "also copy the session recordings and the recordings key into a folder beside the archive (they are left out by default)")
	offsite := flags.String("offsite", "", "write the database, configuration, recordings and keys to two encrypted restic repositories")
	if err := flags.Parse(args); err != nil || flags.NArg() > 0 || (*offsite != "" && (*out != "" || *withRecordings)) {
		fmt.Fprintln(stderr, "Usage: neodesk-server "+backupUsage)
		return 2
	}
	if *offsite != "" {
		return runOffsiteBackup(*offsite, *dsn, stdout, stderr)
	}
	if *dsn == "" {
		envvar.DatabaseFrom(os.Getenv).Warn(stderr)
	}
	// Ctrl+C ends the backup and removes what it has written so far
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, backupTimeout)
	defer cancel()
	path, err := writeBackup(ctx, os.Getenv, *dsn, *out, 0)
	fail := func(err error) int {
		fmt.Fprintln(stderr, "neodesk-server backup: "+strings.Join(strings.Fields(err.Error()), " "))
		return 1
	}
	var incomplete *backup.IncompleteError
	if err != nil && !errors.As(err, &incomplete) {
		return fail(err)
	}
	fmt.Fprintln(stdout, path)
	if *withRecordings {
		dir, note, err := copyRecordings(ctx, os.Getenv, *dsn, path)
		if err != nil {
			err = fmt.Errorf("recordings: %w", err)
			if incomplete != nil {
				err = fmt.Errorf("%w; %w", incomplete, err)
			}
			return fail(err)
		}
		fmt.Fprintln(stdout, dir)
		if note != "" {
			fmt.Fprintln(stderr, note)
		}
	}
	if incomplete != nil {
		return fail(incomplete)
	}
	return 0
}

// copyRecordings copies the recordings folder (the one Settings,
// Recordings names, else the one beside the database) and the recordings
// key into <archive>-recordings beside the archive. The full backup never
// holds them: they can be large, and the key opens every recording. With
// S3 storage the recordings stay in the bucket and only the key is
// copied; the note says so.
func copyRecordings(ctx context.Context, getenv func(string) string, dsn, archive string) (dir, note string, err error) {
	cfg, err := consoleconfig.Load(getenv)
	if err != nil {
		return "", "", fmt.Errorf("configuration: %w", err)
	}
	if dsn == "" {
		dsn = envvar.DatabaseFrom(getenv).DSN
	}
	if dsn == "" {
		dsn = cfg.DBPath
	}
	sdb, closeDB, err := openBackupStore(ctx, dsn)
	if err != nil {
		return "", "", err
	}
	defer closeDB()
	base := console.RecordingsDir(cfg.DataDir, cfg.DBPath, dsn, sdb.IsPostgres())
	svc := recordings.New(sdb, recordings.Options{DefaultFolder: filepath.Join(base, "recordings")})
	set, err := svc.Settings(ctx)
	if err != nil {
		return "", "", err
	}
	dir = backup.RecordingsBeside(archive)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", "", err
	}
	if set.Storage == "s3" {
		note = "The recordings are in the S3 bucket " + set.S3.Bucket + "; back up the bucket. Only the recordings key was copied."
	} else {
		folder := set.Folder
		if folder == "" {
			folder = set.DefaultFolder
		}
		if info, statErr := os.Stat(folder); statErr == nil && info.IsDir() {
			if err := os.CopyFS(filepath.Join(dir, "recordings"), os.DirFS(folder)); err != nil {
				return "", "", fmt.Errorf("copy %s: %w", folder, err)
			}
		}
	}
	key, err := os.ReadFile(filepath.Join(base, recordings.KeyFileName))
	if err == nil {
		err = os.WriteFile(filepath.Join(dir, recordings.KeyFileName), key, 0o600)
	} else if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if err != nil {
		return "", "", fmt.Errorf("copy the recordings key: %w", err)
	}
	return dir, note, nil
}

// writeBackup makes the console's full backup of the install getenv
// describes and writes it into out. A running server keeps running: the
// dump reads every table in one snapshot and the SQLite file is copied
// with VACUUM INTO, both consistent while the server writes. An archive that
// lacks something is written too, and the error is a *backup.IncompleteError
// that names the file. In the default folder only the newest of those stays,
// with keep also in out, where the newest complete ones up to that number
// stay too (backup.Prune). Another folder may hold the backups of other
// servers: there nothing is deleted.
func writeBackup(ctx context.Context, getenv func(string) string, dsn, out string, keep int) (string, error) {
	cfg, err := consoleconfig.Load(getenv)
	if err != nil {
		return "", fmt.Errorf("configuration: %w", err)
	}
	if dsn == "" {
		dsn = envvar.DatabaseFrom(getenv).DSN
	}
	if dsn == "" {
		dsn = cfg.DBPath
	}
	sdb, closeDB, err := openBackupStore(ctx, dsn)
	if err != nil {
		return "", err
	}
	defer closeDB()

	opts := settingsbackup.FileOptions(cfg, dsn)
	opts.Store = sdb
	service := backup.New(opts)
	archive, name, err := service.CreateFullBackup(ctx)
	var incomplete *backup.IncompleteError
	if err != nil && !errors.As(err, &incomplete) {
		return "", fmt.Errorf("make the archive: %w", err)
	}
	prune := out == "" || keep > 0
	if out == "" {
		out = filepath.Join(cfg.DataDir, "scheduled-backups")
	}
	if err := fixedpath.MkdirAll(out, 0o700); err != nil {
		return "", fmt.Errorf("make the folder %s: %w", out, err)
	}
	path := filepath.Join(out, name)
	tmp, err := os.CreateTemp(out, ".backup-*")
	if err != nil {
		return "", fmt.Errorf("write the archive: %w", err)
	}
	_, err = tmp.Write(archive)
	err = errors.Join(err, tmp.Chmod(0o600), tmp.Close())
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return "", fmt.Errorf("write the archive %s: %w", path, err)
	}
	if prune {
		lost, err := service.LostRows()
		if err == nil {
			_, err = backup.Prune(ctx, sdb, out, keep, nil, lost)
		}
		if err != nil {
			logging.Logf("backup", "No old backup deleted: %s", err.Error())
		}
	}
	if incomplete != nil {
		incomplete.File = path
		return path, incomplete
	}
	return path, nil
}

// openBackupStore opens the server's database for the console's store:
// PostgreSQL for a postgres:// URL, else the SQLite file, which must exist.
func openBackupStore(ctx context.Context, dsn string) (*store.DB, func(), error) {
	lower := strings.ToLower(dsn)
	if strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://") {
		pool, err := pgxpool.New(ctx, dsn)
		if err == nil {
			err = pool.Ping(ctx)
		}
		if err != nil {
			if pool != nil {
				pool.Close()
			}
			return nil, nil, fmt.Errorf("open PostgreSQL: %w", err)
		}
		sdb := store.OpenPostgres(pool)
		return sdb, func() { _ = sdb.Close(); pool.Close() }, nil
	}
	if info, err := os.Stat(dsn); err != nil || !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("no SQLite database at %s", dsn)
	}
	sdb, err := store.OpenSQLite(dsn)
	if err != nil {
		return nil, nil, err
	}
	return sdb, func() { _ = sdb.Close() }, nil
}
