package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/backup"
	consoleconfig "github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/updater"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/envvar"
)

const (
	applianceUsage       = "appliance update|ssh|ssh-off|ssh-pending|ssh-confirm|ssh-refuse|os-apply|os-status|os-restart   run root appliance maintenance tasks"
	applianceWorkDir     = "/var/lib/neodesk-appliance/update"
	applianceOSDir       = "/var/lib/neodesk-appliance/os"
	applianceRollbackDir = "/var/lib/neodesk-appliance/rollback"
	applianceBackupDir   = "/var/lib/neodesk-appliance/backups"
	applianceBinary      = "/opt/neodesk/neodesk-server"
	applianceService     = "neodesk-server.service"
	applianceKeepBackups = 3
)

func runAppliance(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	if len(args) < 1 {
		fmt.Fprintln(stderr, "neodesk-server: usage: neodesk-server "+applianceUsage)
		return 2
	}
	sub := args[0]
	switch sub {
	case "update", "apply-request":
		if len(args) != 1 {
			fmt.Fprintln(stderr, "neodesk-server: usage: neodesk-server appliance update")
			return 2
		}
		return runApplianceUpdate(stdout, stderr)
	case "ssh", "ssh-apply", "ssh-off":
		if len(args) != 1 {
			fmt.Fprintln(stderr, "neodesk-server: usage: neodesk-server appliance ssh|ssh-off")
			return 2
		}
		return runApplianceSSH(sub == "ssh-off", stdout, stderr)
	case "ssh-pending", "ssh-confirm", "ssh-refuse":
		if want := map[string]int{"ssh-confirm": 2}[sub]; len(args) != max(want, 1) {
			fmt.Fprintln(stderr, "neodesk-server: usage: neodesk-server appliance ssh-pending|ssh-confirm ID|ssh-refuse")
			return 2
		}
		return runApplianceSSHAnswer(args, stdout, stderr)
	case "os-apply", "os-status":
		if len(args) != 1 {
			fmt.Fprintln(stderr, "neodesk-server: usage: neodesk-server appliance os-apply|os-status")
			return 2
		}
		return runApplianceOS(sub == "os-apply", stdout, stderr)
	case "os-restart":
		nowFlag := len(args) == 2 && args[1] == "--now"
		if len(args) > 2 || (len(args) == 2 && !nowFlag) {
			fmt.Fprintln(stderr, "neodesk-server: usage: neodesk-server appliance os-restart [--now]")
			return 2
		}
		return runApplianceOSRestart(nowFlag, stdout, stderr)
	default:
		fmt.Fprintln(stderr, "neodesk-server: usage: neodesk-server "+applianceUsage)
		return 2
	}
}

func runApplianceUpdate(stdout, stderr io.Writer) int {
	cfg, err := consoleconfig.Load(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "neodesk-server: configuration: %v\n", err)
		return 1
	}
	req, err := updater.TakeApplianceRequest(cfg.DataDir)
	if errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintln(stdout, "No appliance update was requested.")
		return 0
	}
	if err != nil {
		fmt.Fprintf(stderr, "neodesk-server: appliance update request: %v\n", err)
		return 1
	}

	svc := updater.New(updater.Options{
		DataDir:    cfg.DataDir,
		ConsoleDir: cfg.ConsoleDir,
		EnvFile:    os.Getenv("NEODESK_ENV_FILE"),
		Version:    Version,
		Commit:     Commit,
		Docker:     cfg.Docker,
		Appliance:  true,
		Getenv:     os.Getenv,
	})

	ctx, cancel := context.WithTimeout(context.Background(), updater.ApplianceRunLimit)
	defer cancel()
	logf := func(format string, v ...any) { fmt.Fprintf(stdout, format+"\n", v...) }

	envvar.DatabaseFrom(os.Getenv).Warn(stderr)
	dbPath := resolveApplianceDBPath(cfg)
	// The person accepted what this update's backup lacks
	incompleteBackup := false
	run := updater.ApplianceRun{
		DataDir: cfg.DataDir,
		WorkDir: applianceWorkDir,
		Version: Version,
		Arch:    runtime.GOARCH,
		Keys:    svc.TrustedKeys(),
		Logf:    logf,
		Download: func(ctx context.Context, version, tag, dest string) error {
			return svc.DownloadApplianceBundle(ctx, version, tag, dest)
		},
		DatabaseBytes: func() int64 { return applianceSQLiteBytes(dbPath) },
		Backup: func(ctx context.Context, fromVersion string, accept []string) error {
			if err := os.MkdirAll(applianceBackupDir, 0o700); err != nil {
				return err
			}
			_, err := writeBackup(ctx, os.Getenv, "", applianceBackupDir, applianceKeepBackups)
			var incomplete *backup.IncompleteError
			if errors.As(err, &incomplete) {
				if err := acceptMissing(incomplete.Lost(), accept); err != nil {
					return err
				}
				incompleteBackup = true
				logf("WARN: going on without a complete backup, as asked: %v", incomplete)
			} else if err != nil {
				return err
			}
			return saveApplianceRollbackSnapshot(ctx, fromVersion, applianceBinary, dbPath, incompleteBackup)
		},
		Install: func(ctx context.Context, dir string) error {
			cmd := exec.CommandContext(ctx, "bash", filepath.Join(dir, "appliance", "apply.sh"), dir)
			cmd.Stdout, cmd.Stderr = stdout, stderr
			if incompleteBackup {
				// The installer makes a backup of its own
				cmd.Env = append(os.Environ(), "NEODESK_INCOMPLETE_BACKUP=accepted")
			}
			err := cmd.Run()
			if err != nil {
				logf("WARN: apply.sh failed (%v); verifying rollback state", err)
				// Ensure previous binary + DB + appliance files are restored cleanly.
				if rerr := restoreApplianceRollbackSnapshot(ctx, cfg, logf); rerr != nil {
					logf("ERROR: automatic rollback failed: %v", rerr)
					return fmt.Errorf("install failed (%w) and rollback failed (%v)", err, rerr)
				}
				return err
			}
			// Verify the updated server actually answers HTTPS /api/health with the expected binary version.
			wantVer := binaryVersion(ctx, applianceBinary)
			if err := waitForApplianceHealth(ctx, cfg, wantVer, 90*time.Second); err != nil {
				logf("WARN: updated server did not become healthy (%v); rolling back", err)
				if rerr := restoreApplianceRollbackSnapshot(ctx, cfg, logf); rerr != nil {
					return fmt.Errorf("health check failed (%w) and rollback failed (%v)", err, rerr)
				}
				return err
			}
			if err := updater.WriteApplianceRollback(cfg.DataDir, &updater.ApplianceRollbackInfo{
				PreviousVersion: Version,
				CreatedAt:       time.Now().UTC(),
			}); err != nil {
				logf("WARN: write rollback metadata: %v", err)
			}
			return nil
		},
		GoBack: func(ctx context.Context) error {
			if err := restoreApplianceRollbackSnapshot(ctx, cfg, logf); err != nil {
				return err
			}
			_ = updater.WriteApplianceRollback(cfg.DataDir, nil)
			return nil
		},
		Installed: func(ctx context.Context) string { return binaryVersion(ctx, applianceBinary) },
	}

	res, err := run.Run(ctx, req)
	logf("appliance update outcome=%s from=%s to=%s", res.Outcome, res.From, res.To)
	if res.Outcome == updater.OutcomeRolledBack {
		_ = updater.WriteApplianceRollback(cfg.DataDir, nil)
	}
	if err != nil {
		fmt.Fprintf(stderr, "neodesk-server: appliance update: %v\n", err)
		return 1
	}
	return 0
}

type rollbackSnapshotMeta struct {
	PreviousVersion string    `json:"previous_version"`
	BinaryPath      string    `json:"binary_path"`
	DBPath          string    `json:"db_path"`
	CreatedAt       time.Time `json:"created_at"`
}

// With damaged set, a database that can't be copied table by table is copied
// file by file, damage included.
func saveApplianceRollbackSnapshot(ctx context.Context, fromVersion, binPath, dbPath string, damaged bool) error {
	tmp := applianceRollbackDir + ".new"
	_ = os.RemoveAll(tmp)
	if err := os.MkdirAll(filepath.Join(tmp, "rootfs"), 0o700); err != nil {
		return err
	}
	if err := copyFileExact(binPath, filepath.Join(tmp, "neodesk-server"), 0o755); err != nil {
		_ = os.RemoveAll(tmp)
		return fmt.Errorf("snapshot server binary: %w", err)
	}
	if dbPath != "" {
		snap := filepath.Join(tmp, "db.sqlite3")
		err := snapshotApplianceDB(ctx, dbPath, snap)
		if err != nil && damaged {
			err = copyApplianceDBFiles(ctx, dbPath, snap)
		}
		if err != nil {
			_ = os.RemoveAll(tmp)
			return fmt.Errorf("snapshot database %s: %w", dbPath, err)
		}
	}
	// Snapshot appliance rootfs scripts and units so Go back restores them too.
	for _, rel := range []string{"/usr/lib/neodesk-appliance"} {
		if info, err := os.Stat(rel); err == nil && info.IsDir() {
			dst := filepath.Join(tmp, "rootfs", strings.TrimPrefix(rel, "/"))
			_ = os.MkdirAll(filepath.Dir(dst), 0o755)
			_ = os.CopyFS(dst, os.DirFS(rel))
		}
	}
	meta := rollbackSnapshotMeta{
		PreviousVersion: fromVersion,
		BinaryPath:      binPath,
		DBPath:          dbPath,
		CreatedAt:       time.Now().UTC(),
	}
	raw, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	if err := os.WriteFile(filepath.Join(tmp, "meta.json"), raw, 0o600); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	old := applianceRollbackDir + ".old"
	_ = os.RemoveAll(old)
	if _, err := os.Stat(applianceRollbackDir); err == nil {
		_ = os.Rename(applianceRollbackDir, old)
	}
	if err := os.Rename(tmp, applianceRollbackDir); err != nil {
		_ = os.Rename(old, applianceRollbackDir)
		_ = os.RemoveAll(tmp)
		return err
	}
	_ = os.RemoveAll(old)
	return nil
}

// acceptMissing is nil when a backup that lacks missing may be used: accept
// names each of them.
func acceptMissing(missing []backup.Missing, accept []string) error {
	lacks := &updater.BackupLacksError{}
	accepted := true
	for _, m := range missing {
		lacks.Missing = append(lacks.Missing, updater.MissingPart{Name: m.Name(), Reason: m.Reason})
		accepted = accepted && slices.Contains(accept, m.Name())
	}
	if accepted {
		return nil
	}
	return lacks
}

// copyApplianceDBFiles copies the SQLite file and its write-ahead log as they
// are, next to dest, for a database SQLite can't read whole. The write lock
// is held meanwhile, so no change and no reset of the log falls in between.
func copyApplianceDBFiles(ctx context.Context, dbPath, dest string) error {
	db, closeDB, err := openBackupStore(ctx, dbPath)
	if err != nil {
		return err
	}
	defer closeDB()
	_ = os.Remove(dest)
	return db.InTx(ctx, func(*store.Tx) error {
		for _, suffix := range []string{"", "-wal"} {
			if err := copyFileExact(dbPath+suffix, dest+suffix, 0o600); err != nil && (suffix == "" || !errors.Is(err, fs.ErrNotExist)) {
				return err
			}
		}
		return nil
	})
}

// snapshotApplianceDB copies the SQLite database into the new file dest
// with VACUUM INTO: the server still runs and writes. The copy holds every
// table, also the private one a backup leaves out.
func snapshotApplianceDB(ctx context.Context, dbPath, dest string) error {
	db, closeDB, err := openBackupStore(ctx, dbPath)
	if err != nil {
		return err
	}
	defer closeDB()
	if err := db.CopySQLiteTo(ctx, dest); err != nil {
		return err
	}
	return os.Chmod(dest, 0o600)
}

func restoreApplianceRollbackSnapshot(ctx context.Context, cfg *consoleconfig.Config, logf func(string, ...any)) error {
	raw, err := os.ReadFile(filepath.Join(applianceRollbackDir, "meta.json"))
	if err != nil {
		return fmt.Errorf("read rollback snapshot: %w", err)
	}
	var meta rollbackSnapshotMeta
	if err := json.Unmarshal(raw, &meta); err != nil {
		return fmt.Errorf("parse rollback snapshot: %w", err)
	}
	if meta.BinaryPath == "" {
		meta.BinaryPath = applianceBinary
	}

	logf("stopping %s for rollback to %s", applianceService, meta.PreviousVersion)
	_ = exec.CommandContext(ctx, "systemctl", "stop", applianceService).Run()

	if err := copyFileExact(filepath.Join(applianceRollbackDir, "neodesk-server"), meta.BinaryPath+".rollback", 0o755); err != nil {
		return fmt.Errorf("stage rollback binary: %w", err)
	}
	if err := os.Rename(meta.BinaryPath+".rollback", meta.BinaryPath); err != nil {
		return fmt.Errorf("replace binary: %w", err)
	}
	// Keep /usr/local/bin/neodesk CLI copy in sync with the restored binary.
	if _, err := os.Stat("/usr/local/bin/neodesk"); err == nil {
		if err := copyFileExact(meta.BinaryPath, "/usr/local/bin/neodesk.rollback", 0o755); err == nil {
			_ = os.Rename("/usr/local/bin/neodesk.rollback", "/usr/local/bin/neodesk")
		}
	}

	if meta.DBPath != "" {
		snapDB := filepath.Join(applianceRollbackDir, "db.sqlite3")
		if _, err := os.Stat(snapDB); err == nil {
			_ = os.Remove(meta.DBPath + "-wal")
			_ = os.Remove(meta.DBPath + "-shm")
			if err := copyFileExact(snapDB, meta.DBPath+".rollback", 0o640); err != nil {
				return fmt.Errorf("restore database: %w", err)
			}
			if err := os.Rename(meta.DBPath+".rollback", meta.DBPath); err != nil {
				return fmt.Errorf("replace database: %w", err)
			}
			for _, suffix := range []string{"-wal", "-shm"} {
				if _, err := os.Stat(snapDB + suffix); err == nil {
					_ = copyFileExact(snapDB+suffix, meta.DBPath+suffix, 0o640)
				}
			}
			// Preserve ownership of all restored SQLite files for the neodesk user.
			for _, suffix := range []string{"", "-wal", "-shm"} {
				p := meta.DBPath + suffix
				if _, err := os.Stat(p); err == nil {
					_ = exec.CommandContext(ctx, "chown", "-h", "neodesk:neodesk", p).Run()
				}
			}
		}
	}

	// Restore appliance scripts if snapshotted.
	snapLib := filepath.Join(applianceRollbackDir, "rootfs", "usr", "lib", "neodesk-appliance")
	if info, err := os.Stat(snapLib); err == nil && info.IsDir() {
		entries, _ := os.ReadDir(snapLib)
		for _, e := range entries {
			if e.Type().IsRegular() {
				mode := os.FileMode(0o755)
				if strings.HasSuffix(e.Name(), ".sh") {
					mode = 0o644
				}
				_ = copyFileExact(filepath.Join(snapLib, e.Name()), filepath.Join("/usr/lib/neodesk-appliance", e.Name()), mode)
			}
		}
	}

	_ = exec.CommandContext(ctx, "systemctl", "reset-failed", applianceService).Run()
	if out, err := exec.CommandContext(ctx, "systemctl", "start", applianceService).CombinedOutput(); err != nil {
		return fmt.Errorf("start %s after rollback: %w (%s)", applianceService, err, strings.TrimSpace(string(out)))
	}
	if err := waitForApplianceHealth(ctx, cfg, meta.PreviousVersion, 90*time.Second); err != nil {
		return fmt.Errorf("rolled back server did not answer health check: %w", err)
	}
	return nil
}

func waitForApplianceHealth(ctx context.Context, cfg *consoleconfig.Config, wantVersion string, timeout time.Duration) error {
	port := cfg.HTTPSPort
	if port <= 0 {
		port = 443
	}
	url := fmt.Sprintf("https://127.0.0.1:%d/api/health", port)
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // local loopback check against self-signed appliance cert
		},
	}
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		resp, err := client.Do(req)
		if err == nil {
			var body struct {
				Status  string `json:"status"`
				Version string `json:"version"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK && body.Status == "ok" && (wantVersion == "" || body.Version == wantVersion) {
				return nil
			}
			lastErr = fmt.Errorf("status=%d health=%q version=%q (want %q)", resp.StatusCode, body.Status, body.Version, wantVersion)
		} else {
			lastErr = err
		}
		time.Sleep(time.Second)
	}
	if lastErr == nil {
		lastErr = errors.New("timed out waiting for health check")
	}
	return lastErr
}

// copyFileExact copies src to dst with mode. The copy is a new file that takes
// dst's place whole: some of these folders are the server account's too, and
// what has the name dst there is replaced, not written to.
func copyFileExact(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.CreateTemp(filepath.Dir(dst), "."+filepath.Base(dst)+".*")
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Chmod(mode)
	}
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(out.Name(), dst)
	}
	if err != nil {
		_ = os.Remove(out.Name())
	}
	return err
}

func resolveApplianceDBPath(cfg *consoleconfig.Config) string {
	dbSpec := envvar.DatabaseFrom(os.Getenv)
	if dbSpec.Postgres {
		return ""
	}
	if dbSpec.DSN != "" {
		return dbSpec.DSN
	}
	return cfg.DBPath
}

func applianceSQLiteBytes(path string) int64 {
	if path == "" {
		return 0
	}
	var n int64
	for _, f := range []string{path, path + "-wal", path + "-shm"} {
		if info, err := os.Stat(f); err == nil {
			n += info.Size()
		}
	}
	return n
}

func binaryVersion(ctx context.Context, bin string) string {
	tctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(tctx, bin, "-version")
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(out))
	if len(fields) < 2 || fields[0] != "neodesk-server" {
		return ""
	}
	return fields[1]
}

func runApplianceSSH(off bool, stdout, stderr io.Writer) int {
	cfg, err := consoleconfig.Load(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "neodesk-server: configuration: %v\n", err)
		return 1
	}
	req := updater.SSHRequest{By: "VM console"}
	if !off {
		req, err = updater.TakeSSHRequest(cfg.DataDir)
		if errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintln(stdout, "No SSH change was requested.")
			return 0
		}
		if err != nil {
			fmt.Fprintf(stderr, "neodesk-server: invalid SSH request (disabling SSH): %v\n", err)
			req = updater.SSHRequest{By: "system"}
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return recordSSH(cfg.DataDir, applianceSSHAccess().Submit(ctx, req), stdout, stderr)
}

// runApplianceSSHAnswer is the VM's screen: ssh-pending prints the ID of the
// request that waits and its keys' fingerprints, ssh-confirm ID carries that one
// out and ssh-refuse drops it.
func runApplianceSSHAnswer(args []string, stdout, stderr io.Writer) int {
	access := applianceSSHAccess()
	if args[0] == "ssh-pending" {
		id, keys, _, err := access.Pending()
		if errors.Is(err, fs.ErrNotExist) {
			return 0
		}
		if err != nil {
			fmt.Fprintf(stderr, "neodesk-server: SSH request: %v\n", err)
			return 1
		}
		fmt.Fprintln(stdout, id)
		for _, k := range keys {
			fmt.Fprintln(stdout, k.Type, k.Fingerprint)
		}
		return 0
	}
	cfg, err := consoleconfig.Load(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "neodesk-server: configuration: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var st updater.SSHStatus
	if args[0] == "ssh-confirm" {
		st, err = access.Confirm(ctx, args[1])
	} else {
		st, err = access.Refuse("VM console")
	}
	if err != nil {
		fmt.Fprintf(stderr, "neodesk-server: SSH request: %v\n", err)
		return 1
	}
	return recordSSH(cfg.DataDir, st, stdout, stderr)
}

func applianceSSHAccess() updater.SSHAccess {
	return updater.SSHAccess{
		Run: func(ctx context.Context, name string, args ...string) (string, error) {
			out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
			if err != nil {
				return string(out), fmt.Errorf("%s: %w: %s", name, err, strings.TrimSpace(string(out)))
			}
			return string(out), nil
		},
	}
}

// recordSSH writes st for the console and says it.
func recordSSH(dataDir string, st updater.SSHStatus, stdout, stderr io.Writer) int {
	if err := updater.WriteSSHStatus(dataDir, st); err != nil {
		fmt.Fprintf(stderr, "neodesk-server: record SSH status: %v\n", err)
	}
	switch {
	case st.Error != "":
		fmt.Fprintf(stderr, "neodesk-server: SSH: %s\n", st.Error)
		return 1
	case len(st.Confirm) > 0:
		fmt.Fprintf(stdout, "%d SSH key(s) wait for a confirmation on the VM's screen.\n", len(st.Confirm))
	case st.Enabled:
		fmt.Fprintf(stdout, "SSH enabled for %s with %d key(s).\n", st.User, len(st.Keys))
	default:
		fmt.Fprintln(stdout, "SSH disabled.")
	}
	return 0
}

func applianceOSAccess() updater.OSAccess {
	return updater.OSAccess{
		Run: func(ctx context.Context, name string, args ...string) (string, error) {
			cmd := exec.CommandContext(ctx, name, args...)
			cmd.Env = append(os.Environ(), "LC_ALL=C")
			out, err := cmd.Output()
			if err != nil {
				return string(out), fmt.Errorf("%s: %w", name, err)
			}
			return string(out), nil
		},
	}
}

func runApplianceOS(apply bool, stdout, stderr io.Writer) int {
	cfg, err := consoleconfig.Load(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "neodesk-server: configuration: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	access := applianceOSAccess()
	code := 0
	if apply {
		req, err := updater.TakeOSRequest(cfg.DataDir)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			fmt.Fprintf(stderr, "neodesk-server: OS settings request: %v\n", err)
			code = 1
		default:
			if err := access.Apply(ctx, req.OSSettings); err != nil {
				fmt.Fprintf(stderr, "neodesk-server: apply OS update window: %v\n", err)
				code = 1
			} else {
				fmt.Fprintf(stdout, "Update window set to %02d:00 for %d h (auto-restart: %t).\n",
					req.WindowStart, req.WindowHours, req.Restart)
			}
		}
		// Check whether an immediate OS restart was also requested.
		if _, rerr := updater.TakeOSRestartRequest(cfg.DataDir); rerr == nil {
			did, err := access.RestartNow(ctx, applianceOSDir, cfg.DataDir)
			fmt.Fprintf(stdout, "%s.\n", did)
			if err != nil {
				fmt.Fprintf(stderr, "neodesk-server: OS restart: %v\n", err)
				code = 1
			}
		}
	}
	st, err := access.Record(ctx, applianceOSDir, cfg.DataDir)
	if err != nil {
		fmt.Fprintf(stderr, "neodesk-server: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "%d update(s) waiting (%d security), restart_needed=%t, clock_synced=%t.\n",
		st.Updates, st.SecurityUpdates, st.RestartNeeded, st.ClockSynced)
	if st.Error != "" {
		fmt.Fprintf(stderr, "neodesk-server: %s\n", strings.TrimSpace(st.Error))
	}
	return code
}

func runApplianceOSRestart(nowFlag bool, stdout, stderr io.Writer) int {
	cfg, err := consoleconfig.Load(os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "neodesk-server: configuration: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var did updater.RestartOutcome
	if nowFlag {
		if _, rerr := updater.TakeOSRestartRequest(cfg.DataDir); rerr != nil {
			if errors.Is(rerr, fs.ErrNotExist) {
				fmt.Fprintln(stdout, "No OS restart was requested.")
				return 0
			}
			fmt.Fprintf(stderr, "neodesk-server: OS restart request: %v\n", rerr)
			return 1
		}
		did, err = applianceOSAccess().RestartNow(ctx, applianceOSDir, cfg.DataDir)
	} else {
		did, err = applianceOSAccess().RestartIfDue(ctx, applianceOSDir, cfg.DataDir)
	}
	fmt.Fprintf(stdout, "%s.\n", did)
	if err != nil {
		fmt.Fprintf(stderr, "neodesk-server: %v\n", err)
		return 1
	}
	return 0
}
