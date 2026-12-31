package main

import (
	"context"
	"encoding/json"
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

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console"
	consoleconfig "github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/settingsbackup"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/envvar"
)

const restoreUsage = "restore --offsite FILE --target DIR [--snapshot ID] [--db DSN]  restore to a fresh installation"

const recoveryManifestName = "recovery.json"

type recoveryManifest struct {
	Format       int       `json:"format"`
	Installation string    `json:"installation"`
	Version      string    `json:"server_version"`
	Created      time.Time `json:"created"`
	KeySnapshot  string    `json:"key_snapshot"`
	Database     string    `json:"database"`
	Recordings   bool      `json:"recordings"`
}

func writeRecoveryJSON(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o600)
}

func runOffsiteBackup(path, dsn string, stdout, stderr io.Writer) int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	options, err := readOffsiteConfig(path)
	if err == nil {
		var id string
		id, err = backupOffsite(ctx, options, dsn)
		if err == nil {
			fmt.Fprintln(stdout, id)
			return 0
		}
	}
	fmt.Fprintf(stderr, "neodesk-server backup: %v\n", err)
	return 1
}

func backupOffsite(ctx context.Context, options offsiteConfig, dsn string) (string, error) {
	dataRepo, keyRepo, err := openRecoveryRepos(ctx, options)
	if err != nil {
		return "", err
	}
	panel, err := consoleconfig.Load(os.Getenv)
	if err != nil {
		return "", err
	}
	cfg := config.DefaultConfig()
	cfg.LoadEnv()
	if cfg.Mode == "node" {
		return "", errors.New("run the off-site backup on the main NeoDesk server")
	}
	if dsn == "" {
		dsn = envvar.DatabaseFrom(os.Getenv).DSN
	}
	if dsn == "" {
		dsn = panel.DBPath
		// A native binary without DB_PATH starts with a SQLite file in
		// its working directory. Scheduled jobs use the same directory.
		if os.Getenv("DB_PATH") == "" && isFile(cfg.DBPath) {
			dsn = cfg.DBPath
		}
	}
	postgres := recoveryPostgres(dsn)
	cfg.DBPath = dsn
	cfg.AuthDBPath = resolveAuthDBPath(cfg.AuthDBPath, dsn)
	base := console.RecordingsDir(panel.DataDir, panel.DBPath, dsn, postgres)
	stage, err := os.MkdirTemp(options.StagingDir, "neodesk-offsite-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(stage)
	dataDir, keyDir := filepath.Join(stage, "data"), filepath.Join(stage, "keys")
	data, keys := filepath.Join(dataDir, recoveryPayload), filepath.Join(keyDir, recoveryPayload)
	for _, path := range []string{data, keys} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			return "", err
		}
	}
	started := time.Now().UTC()
	if err := stageRecoveryFiles(ctx, data, keys, options, cfg, panel, base, dsn, postgres); err != nil {
		return "", fmt.Errorf("stage configuration and keys: %w", err)
	}
	paths := settingsbackup.FileOptions(panel, dsn)
	hasRecordings, err := copyRecoveryDatabase(ctx, dsn, data, keys, postgres, paths.ChatFilesDir, paths.AttachmentsDir)
	if err != nil {
		return "", fmt.Errorf("stage database and files: %w", err)
	}
	keyID, err := keyRepo.backup(ctx, keyDir)
	if err != nil {
		return "", fmt.Errorf("publish key snapshot: %w", err)
	}
	manifest := recoveryManifest{Format: 1, Installation: options.Installation, Version: Version, Created: started,
		KeySnapshot: keyID, Database: "sqlite", Recordings: hasRecordings}
	if postgres {
		manifest.Database = "postgres"
	}
	if err := writeRecoveryJSON(filepath.Join(data, recoveryManifestName), manifest); err != nil {
		return "", err
	}
	return dataRepo.backup(ctx, dataDir)
}

func runRestore(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("restore", flag.ContinueOnError)
	flags.SetOutput(stderr)
	file := flags.String("offsite", "", "off-site backup configuration file")
	target := flags.String("target", "", "new directory on the recovery server")
	snapshot := flags.String("snapshot", "latest", "full data snapshot ID or latest")
	dsn := flags.String("db", "", "empty PostgreSQL destination (or set NEODESK_RESTORE_DATABASE_URL)")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *file == "" || *target == "" || !validRecoverySnapshot(*snapshot) {
		fmt.Fprintln(stderr, "Usage: neodesk-server "+restoreUsage)
		return 2
	}
	if *dsn == "" {
		*dsn = os.Getenv("NEODESK_RESTORE_DATABASE_URL")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	options, err := readOffsiteConfig(*file)
	if err == nil {
		var envPath string
		envPath, err = restoreOffsite(ctx, options, *target, *snapshot, *dsn)
		if err == nil {
			fmt.Fprintln(stdout, envPath)
			return 0
		}
	}
	fmt.Fprintf(stderr, "neodesk-server restore: %v\n", err)
	return 1
}

func restoreOffsite(ctx context.Context, options offsiteConfig, target, snapshot, dsn string) (string, error) {
	target, err := filepath.Abs(target)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return "", err
		}
		return "", errors.New("restore target must be a new directory")
	}
	dataRepo, keyRepo, err := openRecoveryRepos(ctx, options)
	if err != nil {
		return "", err
	}
	// Stage beside the final path to publish the result with one rename.
	stage, err := os.MkdirTemp(filepath.Dir(target), ".neodesk-restore-")
	if err != nil {
		return "", err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.RemoveAll(stage)
		}
	}()
	dataDir, keyDir := filepath.Join(stage, "data"), filepath.Join(stage, "keys")
	if err := dataRepo.restore(ctx, snapshot, dataDir); err != nil {
		return "", fmt.Errorf("restore data snapshot: %w", err)
	}
	if err := onlyRecoveryFiles(dataDir); err != nil {
		return "", err
	}
	data := filepath.Join(dataDir, recoveryPayload)
	var m recoveryManifest
	if err := readRecoveryJSON(filepath.Join(data, recoveryManifestName), &m); err != nil {
		return "", fmt.Errorf("read recovery manifest: %w", err)
	}
	if m.Format != 1 || m.Installation != options.Installation || !recoveryID.MatchString(m.KeySnapshot) {
		return "", errors.New("snapshot format or installation does not match the recovery configuration")
	}
	postgres := m.Database == "postgres"
	if postgres && !recoveryPostgres(dsn) {
		return "", errors.New("supply a PostgreSQL URL for a new, empty destination database")
	}
	if !postgres && (m.Database != "sqlite" || dsn != "") {
		return "", errors.New("a SQLite snapshot restores to a file in the target directory")
	}
	if err := keyRepo.restore(ctx, m.KeySnapshot, keyDir); err != nil {
		return "", fmt.Errorf("restore required key snapshot %s: %w", m.KeySnapshot, err)
	}
	if err := onlyRecoveryFiles(keyDir); err != nil {
		return "", err
	}
	keys := filepath.Join(keyDir, recoveryPayload)
	var env map[string]string
	if err := readRecoveryJSON(filepath.Join(keys, recoveryEnv), &env); err != nil {
		return "", fmt.Errorf("read recovery environment: %w", err)
	}
	if env == nil || env["KEY_FILE"] != "server/id_ed25519" {
		return "", errors.New("recovered configuration is missing the server identity path")
	}
	if err := os.Remove(filepath.Join(keys, recoveryEnv)); err != nil {
		return "", err
	}
	if err := copyRecoveryTree(ctx, keys, data); err != nil {
		return "", fmt.Errorf("install recovery keys: %w", err)
	}
	if err := writeRecoveredEnv(data, target, dsn, env, postgres); err != nil {
		return "", err
	}
	recordingsDir := filepath.Join(target, recoveryRecordingsFolder(postgres))
	if postgres {
		// Keep the SQL in the staging directory while publishing the
		// recovered files. It contains a plaintext database dump.
		dump := filepath.Join(stage, recoveryPG)
		if err := os.Rename(filepath.Join(data, recoveryPG), dump); err != nil {
			return "", err
		}
		if err := restoreRecoveryPG(ctx, dsn, dump, recordingsDir, m.Recordings); err != nil {
			return "", err
		}
	} else if err := restoreRecoverySQLite(ctx, filepath.Join(data, recoverySQLite), recordingsDir, m.Recordings); err != nil {
		return "", err
	}
	if err := os.Rename(data, target); err != nil {
		if postgres {
			cleanup = false
			return "", fmt.Errorf("PostgreSQL was restored. Move %s to %s to finish recovery: %w", data, target, err)
		}
		return "", err
	}
	return filepath.Join(target, "console", ".env"), nil
}

func recoveryPostgres(dsn string) bool {
	lower := strings.ToLower(dsn)
	return strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://")
}
