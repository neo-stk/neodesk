// Package scheduledbackup writes full backups on a schedule
// (services/scheduledBackupService.js): its settings, its state, the
// check of a destination folder, and the job that runs it.
//
// The archive itself comes from package backup, so a scheduled backup
// holds what a download holds. This package stores it, checks it twice
// (as made and as read back from the disk), writes its SHA-256 next to
// it and removes the oldest archives beyond the retention count
// (backup.Prune). An archive that lacks a table is kept and reported as an
// error.
//
// Settings live in the settings table as JSON: scheduled_backup_config,
// scheduled_backup_status and scheduled_backup_checked (what was read from
// archives whose manifest lists no tables). A backup goes to a folder; a network share
// is mounted there by the operating system.
package scheduledbackup

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/backup"
	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jobs"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/logging"
	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
)

// The setting keys and the limits of the schedule.
const (
	ConfigKey = "scheduled_backup_config"
	StatusKey = "scheduled_backup_status"
	// checkedKey holds what backup.Prune read, by file name
	checkedKey = "scheduled_backup_checked"

	DefaultIntervalHours = 24
	DefaultRetention     = 7
	minIntervalHours     = 1
	maxIntervalHours     = 24 * 30
	maxRetention         = 365
)

// Backups makes and checks archives (package backup).
type Backups interface {
	CreateFullBackup(ctx context.Context) ([]byte, string, error)
	ValidateFullBackup(buf []byte) backup.Validation
	// LostRows are the tables whose last backup must stay (backup.Prune).
	LostRows() (backup.LostRows, error)
}

// Options are the settings of a Service.
type Options struct {
	Store   *store.DB
	Backups Backups
	// Audit records backups made by the timer.
	Audit *auditlog.Log
	// DataDir is DATA_DIR; the default destination is
	// DATA_DIR/scheduled-backups.
	DataDir string
	// AppDir is the console's own folder (web-nodejs), which may not be a
	// destination.
	AppDir string
	// Now is the clock; nil is time.Now.
	Now func() time.Time
	// PID is the process id in the name of a file being written; 0 is
	// os.Getpid().
	PID int
	// Windows reads a destination as Windows does, where the root of a
	// network share (a UNC path) is a folder; the default is the system's.
	Windows *bool
	// Ticker gives the job its minute; nil is time.NewTicker.
	Ticker func(d time.Duration) (<-chan time.Time, func())
	// Location is the zone a time of day is read in; nil is the server's
	// time zone, read each time.
	Location *time.Location
	// Lease reports whether this instance runs the schedule of Run for the
	// installation; a minute while it is false runs nothing. Nil always
	// runs it.
	Lease func() bool
}

// Service is the scheduled backup.
type Service struct {
	o       Options
	running atomic.Bool
	// unsaved is the state of a run that ended while the database was away:
	// GetStatus stores it once it can
	unsaved atomic.Pointer[branding.Object]
}

// New returns a Service.
func New(o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.PID == 0 {
		o.PID = os.Getpid()
	}
	if o.Windows == nil {
		w := runtime.GOOS == "windows"
		o.Windows = &w
	}
	if o.Ticker == nil {
		o.Ticker = func(d time.Duration) (<-chan time.Time, func()) {
			t := time.NewTicker(d)
			return t.C, t.Stop
		}
	}
	return &Service{o: o}
}

// DefaultDestination is DATA_DIR/scheduled-backups.
func (s *Service) DefaultDestination() string {
	return filepath.Join(s.o.DataDir, "scheduled-backups")
}

func (s *Service) iso(t time.Time) string { return httpx.ISOTime(t) }

// ---- Values ----

// Values are those of package branding: nil, branding.Undefined, bool,
// float64, string, []any and *branding.Object.

type jsError string

func (e jsError) Error() string { return string(e) }

const errToPrimitive = jsError("Cannot convert object to primitive value")

func prop(v any, key string) any {
	o, ok := v.(*branding.Object)
	if !ok || o == nil {
		return branding.Undefined
	}
	value, has := o.Get(key)
	if !has {
		return branding.Undefined
	}
	return value
}

// jsString is String(v).
func jsString(v any) (string, error) {
	switch x := v.(type) {
	case nil:
		return "null", nil
	case bool:
		return strconv.FormatBool(x), nil
	case float64:
		return jsbind.NumberString(x), nil
	case string:
		return x, nil
	case []any:
		parts := make([]string, len(x))
		for i, e := range x {
			if e == nil || e == branding.Undefined {
				continue
			}
			s, err := jsString(e)
			if err != nil {
				return "", err
			}
			parts[i] = s
		}
		return strings.Join(parts, ","), nil
	case *branding.Object:
		if x.Has("toString") {
			return "", errToPrimitive
		}
		return "[object Object]", nil
	}
	return "undefined", nil
}

// jsNumber is Number(v).
func jsNumber(v any) (float64, error) {
	switch x := v.(type) {
	case nil:
		return 0, nil
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	case float64:
		return x, nil
	case string:
		return jsbind.ParseNumber(x), nil
	case []any:
		s, err := jsString(x)
		if err != nil {
			return 0, err
		}
		return jsbind.ParseNumber(s), nil
	case *branding.Object:
		if x.Has("toString") {
			return 0, errToPrimitive
		}
		return math.NaN(), nil
	}
	return math.NaN(), nil
}

// jsRound is Math.round.
func jsRound(f float64) float64 { return math.Floor(f + 0.5) }

// parseStored is parseStored(value, fallback): the stored JSON when it
// is an object or a list, else the fallback.
func parseStored(text sql.NullString, fallback any) any {
	if !text.Valid || text.String == "" {
		return fallback
	}
	v, err := branding.ParseJSON([]byte(text.String))
	if err != nil {
		return fallback
	}
	switch v.(type) {
	case *branding.Object, []any:
		return v
	}
	return fallback
}

func (s *Service) getSetting(ctx context.Context, key string) (sql.NullString, error) {
	var v sql.NullString
	err := s.o.Store.QueryRow(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return sql.NullString{}, nil
	}
	return v, err
}

func (s *Service) setSetting(ctx context.Context, key, value string) error {
	db := s.o.Store
	_, err := db.Exec(ctx, db.Pick(
		`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, datetime('now'))
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = datetime('now')`,
		`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, NOW())
		 ON CONFLICT(key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`), key, value)
	return err
}

// spread is {...v}: the own keys of an object, the indexes of a list.
func spread(v any) *branding.Object {
	out := branding.NewObject()
	switch x := v.(type) {
	case *branding.Object:
		for _, k := range x.Keys() {
			value, _ := x.Get(k)
			out.Set(k, value)
		}
	case []any:
		for i, item := range x {
			out.Set(strconv.Itoa(i), item)
		}
	}
	return out
}

// ---- Schedule ----

// Config is a schedule as normalizeConfig made it.
type Config struct {
	Enabled         bool    `json:"enabled"`
	IntervalHours   float64 `json:"interval_hours"`
	RetentionCount  float64 `json:"retention_count"`
	DestinationType string  `json:"destination_type"`
	DestinationPath string  `json:"destination_path"`
	TimeOfDay       string  `json:"time_of_day,omitempty"`
	ChangedAt       string  `json:"changed_at,omitempty"`
}

// Normalize is normalizeConfig: the interval in whole hours from 1 to 720
// (24 when it is no number), the retention from 1 to 365 (7), "local" or
// "path", and the path only for "path". A time of day ("02:00") stays
// only on an interval of whole days; the old console had none.
func Normalize(v any) (Config, error) {
	interval, err := jsNumber(prop(v, "interval_hours"))
	if err != nil {
		return Config{}, err
	}
	retention, err := jsNumber(prop(v, "retention_count"))
	if err != nil {
		return Config{}, err
	}
	c := Config{
		IntervalHours:   DefaultIntervalHours,
		RetentionCount:  DefaultRetention,
		DestinationType: "local",
	}
	if prop(v, "destination_type") == "path" {
		c.DestinationType = "path"
		if p, ok := prop(v, "destination_path").(string); ok {
			c.DestinationPath = jsbind.Trim(p)
		}
	}
	enabled := prop(v, "enabled")
	c.Enabled = enabled == true || enabled == "true"
	if !math.IsNaN(interval) && !math.IsInf(interval, 0) {
		c.IntervalHours = math.Min(maxIntervalHours, math.Max(minIntervalHours, jsRound(interval)))
	}
	if !math.IsNaN(retention) && !math.IsInf(retention, 0) {
		c.RetentionCount = math.Min(maxRetention, math.Max(1, jsRound(retention)))
	}
	if at, ok := prop(v, "time_of_day").(string); ok && clockTime.MatchString(at) && int(c.IntervalHours)%24 == 0 {
		c.TimeOfDay = at
		if since, ok := prop(v, "changed_at").(string); ok {
			c.ChangedAt = since
		}
	}
	return c, nil
}

// clockTime is a time of day as "HH:MM", 00:00 to 23:59.
var clockTime = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

// ErrRetention refuses a save whose number of archives to keep is not a
// whole number from 1 to 365, which Normalize would turn into 1, 7 or 365
// without a word (L418).
var ErrRetention = errors.New("retention_count must be a whole number from 1 to 365")

// retentionGiven reports whether a save gave a number of archives to keep
// that it takes as it is: a whole number from 1 to 365, as a number or as
// text of its digits.
func retentionGiven(v any) bool {
	var n float64
	switch x := v.(type) {
	case float64:
		n = x
	case string:
		text := strings.TrimSpace(x)
		if text == "" || strings.Trim(text, "0123456789") != "" {
			return false
		}
		n, _ = strconv.ParseFloat(text, 64)
	default:
		return false
	}
	return n == math.Trunc(n) && n >= 1 && n <= maxRetention
}

// Public is publicConfig: a local destination is named by its folder.
func (s *Service) Public(c Config) Config {
	if c.DestinationType == "local" {
		c.DestinationPath = s.DefaultDestination()
	}
	return c
}

// ValidateDestinationPath is validateDestinationPath: an absolute path
// that is neither the root of a file system nor the console's folder or
// one below it. It returns the path cleaned.
func (s *Service) ValidateDestinationPath(p string) (string, error) {
	input := jsbind.Trim(p)
	if input == "" {
		return "", errors.New("Backup destination path is required")
	}
	if !filepath.IsAbs(input) {
		return "", errors.New("Backup destination path must be absolute")
	}
	resolved := filepath.Clean(input)
	root := filepath.VolumeName(resolved) + string(filepath.Separator)
	uncRoot := *s.o.Windows && strings.HasPrefix(resolved, `\\`)
	if resolved == root && !uncRoot {
		return "", errors.New("The filesystem root cannot be used as a backup destination")
	}
	app := filepath.Clean(s.o.AppDir)
	if s.o.AppDir != "" && (resolved == app || strings.HasPrefix(resolved, app+string(filepath.Separator))) {
		return "", errors.New("The NeoDesk application directory cannot be used as a backup destination")
	}
	return resolved, nil
}

// ResolveDestination is where a schedule writes.
func (s *Service) ResolveDestination(c Config) (string, error) {
	if c.DestinationType == "local" {
		return s.DefaultDestination(), nil
	}
	return s.ValidateDestinationPath(c.DestinationPath)
}

// GetConfig reads the schedule.
func (s *Service) GetConfig(ctx context.Context) (Config, error) {
	stored, err := s.getSetting(ctx, ConfigKey)
	if err != nil {
		return Config{}, err
	}
	return Normalize(parseStored(stored, branding.NewObject()))
}

// SaveConfig stores a schedule and returns it as Public shows it. A path
// destination is checked first.
func (s *Service) SaveConfig(ctx context.Context, v any) (Config, error) {
	if keep := prop(v, "retention_count"); keep != branding.Undefined && !retentionGiven(keep) {
		return Config{}, ErrRetention
	}
	c, err := Normalize(v)
	if err != nil {
		return Config{}, err
	}
	if c.DestinationType == "path" {
		if _, err := s.ValidateDestinationPath(c.DestinationPath); err != nil {
			return Config{}, err
		}
	}
	// A time of day counts from when its timing was last changed: a save
	// of another setting keeps tonight's backup where it was
	c.ChangedAt = ""
	if c.TimeOfDay != "" {
		c.ChangedAt = s.iso(s.o.Now())
		if old, err := s.GetConfig(ctx); err == nil && old.ChangedAt != "" &&
			old.Enabled == c.Enabled && old.IntervalHours == c.IntervalHours && old.TimeOfDay == c.TimeOfDay {
			c.ChangedAt = old.ChangedAt
		}
	}
	raw := branding.Stringify(configObject(c))
	if err := s.setSetting(ctx, ConfigKey, raw); err != nil {
		return Config{}, err
	}
	return s.Public(c), nil
}

func configObject(c Config) *branding.Object {
	o := branding.NewObject()
	o.Set("enabled", c.Enabled)
	o.Set("interval_hours", c.IntervalHours)
	o.Set("retention_count", c.RetentionCount)
	o.Set("destination_type", c.DestinationType)
	o.Set("destination_path", c.DestinationPath)
	if c.TimeOfDay != "" {
		o.Set("time_of_day", c.TimeOfDay)
		if c.ChangedAt != "" {
			o.Set("changed_at", c.ChangedAt)
		}
	}
	return o
}

// ConfigJSON is the JSON of a schedule.
func ConfigJSON(c Config) string { return branding.Stringify(configObject(c)) }

// defaultStatus is the state before the first run.
func defaultStatus() *branding.Object {
	o := branding.NewObject()
	for _, k := range []string{"last_attempt_at", "last_success_at", "last_file", "last_sha256", "last_validation", "last_error"} {
		o.Set(k, nil)
	}
	return o
}

// notFinished is the last_error of a run until it ends. It stays when the
// server stops meanwhile, and shows an hour after the start: until then
// another instance of the server may still be at it.
const notFinished = "the backup has not finished"

// GetStatus reads the state of the last runs.
func (s *Service) GetStatus(ctx context.Context) (any, error) {
	if unsaved := s.unsaved.Load(); unsaved != nil {
		if err := s.saveStatus(ctx, unsaved); err != nil {
			return nil, err
		}
		s.unsaved.CompareAndSwap(unsaved, nil)
	}
	stored, err := s.getSetting(ctx, StatusKey)
	if err != nil {
		return nil, err
	}
	status := parseStored(stored, defaultStatus())
	started, _ := parseDate(prop(status, "last_attempt_at"))
	if prop(status, "last_error") == notFinished && (s.running.Load() || s.o.Now().Sub(time.UnixMilli(started)) < time.Hour) {
		status = spread(status)
		status.(*branding.Object).Set("last_error", nil)
	}
	return status, nil
}

// endRun stores the state a run ended with, also when the caller went away
// or the database is gone, which may be why it failed.
func (s *Service) endRun(ctx context.Context, status *branding.Object) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := s.saveStatus(ctx, status); err != nil {
		logging.Logf("backup", "Scheduled backup state not saved yet: %s", err.Error())
		s.unsaved.Store(status)
	}
}

func (s *Service) saveStatus(ctx context.Context, status *branding.Object) error {
	return s.setSetting(ctx, StatusKey, branding.Stringify(status))
}

// ---- Runs ----

// Result is what a run wrote.
type Result struct {
	Filename   string
	SHA256     string
	Validation *branding.Object
	Deleted    []string
}

// ErrRunning is the answer while a run is going on.
var ErrRunning = errors.New("A scheduled backup is already running")

// CreateScheduledBackup writes one archive now (createScheduledBackup).
// The attempt is noted first. The archive is checked as made, written to
// a temporary name and renamed, read back and checked again, and its
// SHA-256 is written next to it as "<hex>  <name>\n". Then the archives go
// that the retention doesn't keep (backup.Prune). A run that fails leaves
// no file. An archive that lacks something stays, and the error is a
// *backup.IncompleteError that names the file. The state records the
// outcome either way. When the state cannot be read or noted at the
// start, the error is returned and nothing is written. Either way the
// service is free for the next run when this one returns.
func (s *Service) CreateScheduledBackup(ctx context.Context) (*Result, error) {
	if !s.running.CompareAndSwap(false, true) {
		return nil, ErrRunning
	}
	defer s.running.Store(false)
	startedAt := s.iso(s.o.Now())
	stored, err := s.GetStatus(ctx)
	if err != nil {
		return nil, err
	}
	status := spread(stored)
	status.Set("last_attempt_at", startedAt)
	status.Set("last_error", notFinished)
	if err := s.saveStatus(ctx, status); err != nil {
		return nil, err
	}

	res, err := s.write(ctx, status)
	if err != nil {
		failed := spread(status)
		validation := branding.NewObject()
		validation.Set("valid", false)
		var incomplete *backup.IncompleteError
		if errors.As(err, &incomplete) {
			missing := make([]any, len(incomplete.Missing))
			for i, m := range incomplete.Missing {
				item := branding.NewObject()
				item.Set("name", m.Name())
				item.Set("reason", m.Reason)
				missing[i] = item
			}
			validation.Set("missing", missing)
		}
		failed.Set("last_validation", validation)
		failed.Set("last_error", err.Error())
		s.endRun(ctx, failed)
		return nil, err
	}
	return res, nil
}

func (s *Service) write(ctx context.Context, status *branding.Object) (*Result, error) {
	schedule, err := s.GetConfig(ctx)
	if err != nil {
		return nil, err
	}
	destination, err := s.ResolveDestination(schedule)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(destination, 0o777); err != nil {
		return nil, backup.NodeFSError(err, "mkdir", destination)
	}
	archive, filename, err := s.o.Backups.CreateFullBackup(ctx)
	var incomplete *backup.IncompleteError
	if err != nil && !errors.As(err, &incomplete) {
		return nil, err
	}
	first := s.check(archive)
	if len(first.Errors) > 0 {
		return nil, fmt.Errorf("Generated backup failed validation: %s", strings.Join(first.Errors, "; "))
	}
	finalPath := filepath.Join(destination, filename)
	tempPath := fmt.Sprintf("%s.%d.%d.tmp", finalPath, s.o.PID, s.o.Now().UnixMilli())
	// the temporary file holds what the archive holds: it goes on every
	// failure
	if err := os.WriteFile(tempPath, archive, 0o600); err != nil {
		removeFile(tempPath)
		return nil, backup.NodeFSError(err, "open", tempPath)
	}
	if err := os.Rename(tempPath, finalPath); err != nil {
		removeFile(tempPath)
		return nil, backup.NodeFSError(err, "rename", tempPath)
	}
	kept := false
	defer func() {
		if !kept {
			removeFile(finalPath)
			removeFile(finalPath + ".sha256")
		}
	}()
	persisted, err := os.ReadFile(finalPath)
	if err != nil {
		return nil, backup.NodeFSError(err, "open", finalPath)
	}
	second := s.check(persisted)
	if len(second.Errors) > 0 {
		return nil, fmt.Errorf("Stored backup failed validation: %s", strings.Join(second.Errors, "; "))
	}
	sum := sha256.Sum256(persisted)
	digest := hex.EncodeToString(sum[:])
	if err := os.WriteFile(finalPath+".sha256", []byte(digest+"  "+filename+"\n"), 0o600); err != nil {
		return nil, backup.NodeFSError(err, "open", finalPath+".sha256")
	}
	kept = true
	removeStaleTemporaryFiles(destination, s.o.Now().Add(-staleTemporary))
	deleted := s.prune(ctx, destination, int(schedule.RetentionCount))
	if len(second.Missing) > 0 {
		return nil, &backup.IncompleteError{Missing: second.Missing, File: finalPath}
	}

	var components any = []any{}
	if c := prop(second.Manifest, "components"); branding.Truthy(c) {
		components = c
	}
	validation := branding.NewObject()
	validation.Set("valid", true)
	validation.Set("components", components)
	validation.Set("size_bytes", float64(len(persisted)))
	done := spread(status)
	done.Set("last_success_at", s.iso(s.o.Now()))
	done.Set("last_file", finalPath)
	done.Set("last_sha256", digest)
	done.Set("last_validation", validation)
	done.Set("last_pruned", float64(len(deleted)))
	done.Set("last_error", nil)
	s.endRun(ctx, done)
	return &Result{Filename: finalPath, SHA256: digest, Validation: validation, Deleted: deleted}, nil
}

// check is ValidateFullBackup, and the archive must hold every part its
// manifest names and a dump with tables in it.
func (s *Service) check(archive []byte) backup.Validation {
	v := s.o.Backups.ValidateFullBackup(archive)
	if len(v.Errors) > 0 {
		return v
	}
	parts, _ := prop(v.Manifest, "components").([]any)
	for _, part := range parts {
		if name, _ := part.(string); !v.Files.Has(name) {
			v.Errors = append(v.Errors, "Archive is missing "+name)
		}
	}
	if len(v.Tables) == 0 {
		v.Errors = append(v.Errors, "Archive holds no tables of the database (console/data.json)")
	}
	return v
}

// prune is backup.Prune with what earlier runs read. The new archive is
// there, so an error of it is logged and doesn't fail the run.
func (s *Service) prune(ctx context.Context, dir string, keep int) []string {
	known := map[string]backup.Checked{}
	stored, err := s.getSetting(ctx, checkedKey)
	if err == nil && stored.Valid {
		_ = json.Unmarshal([]byte(stored.String), &known)
	}
	lost, err := s.o.Backups.LostRows()
	var deleted []string
	if err == nil {
		deleted, err = backup.Prune(ctx, s.o.Store, dir, keep, known, lost)
	}
	if err != nil {
		logging.Logf("backup", "No old backup deleted: %s", err.Error())
	}
	text, _ := json.Marshal(known)
	if string(text) != cmp.Or(stored.String, "{}") {
		if err := s.setSetting(ctx, checkedKey, string(text)); err != nil {
			logging.Logf("backup", "Checked backups not noted: %s", err.Error())
		}
	}
	if deleted == nil {
		return []string{}
	}
	return deleted
}

// temporaryName is the name of a run's temporary file:
// <archive name>.<pid>.<milliseconds>.tmp.
var temporaryName = regexp.MustCompile(`^neodesk-backup-[^\n\r\x{2028}\x{2029}]*\.tar\.gz\.[0-9]+\.[0-9]+\.tmp$`)

// staleTemporary is the age from which a temporary file counts as left by
// a run that ended without removing it (a crash, a kill); a younger one
// may belong to a run of another process that still writes it.
const staleTemporary = time.Hour

// removeStaleTemporaryFiles removes the temporary files of runs in dir
// last changed before the given time.
func removeStaleTemporaryFiles(dir string, before time.Time) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !temporaryName.MatchString(e.Name()) {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() || !info.ModTime().Before(before) {
			continue
		}
		removeFile(filepath.Join(dir, e.Name()))
	}
}

// removeFile is fs.rmSync(path, {force: true}): a missing file is fine, a
// folder is an error.
func removeFile(path string) bool {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil || info.IsDir() {
		return false
	}
	return os.Remove(path) == nil
}

// Skip says why RunIfDue did not run.
type Skip struct {
	Reason string
}

// RunIfDue runs a backup when the schedule is on and its next run is due
// (runIfDue, see NextRun). It returns the skip reason ("running",
// "disabled", "not_due") or the run's result.
func (s *Service) RunIfDue(ctx context.Context) (*Skip, *Result, error) {
	if s.running.Load() {
		return &Skip{"running"}, nil, nil
	}
	schedule, err := s.GetConfig(ctx)
	if err != nil {
		return nil, nil, err
	}
	if !schedule.Enabled {
		return &Skip{"disabled"}, nil, nil
	}
	status, err := s.GetStatus(ctx)
	if err != nil {
		return nil, nil, err
	}
	// The time is taken after nextRun, which answers with it when there was
	// no attempt yet: the other way round that run would never be due
	next := s.nextRun(schedule, status)
	if s.o.Now().Before(next) {
		return &Skip{"not_due"}, nil, nil
	}
	res, err := s.CreateScheduledBackup(ctx)
	return nil, res, err
}

// NextRun is when the next scheduled backup is due; on is false while the
// schedule is off. A time that has passed is due now: the job runs it
// within a minute.
func (s *Service) NextRun(ctx context.Context) (next time.Time, on bool, err error) {
	schedule, err := s.GetConfig(ctx)
	if err != nil || !schedule.Enabled {
		return time.Time{}, false, err
	}
	status, err := s.GetStatus(ctx)
	if err != nil {
		return time.Time{}, false, err
	}
	return s.nextRun(schedule, status), true, nil
}

// nextRun is when a schedule that is on runs next. Without a time of day
// it is the interval after the last attempt (now when there was none). With
// one it is that time in the server's zone: the first one after the save
// that set the timing, and the first one a whole interval less a day after
// the last attempt.
func (s *Service) nextRun(c Config, status any) time.Time {
	last, attempted := parseDate(prop(status, "last_attempt_at"))
	if c.TimeOfDay == "" {
		if !attempted {
			return s.o.Now()
		}
		return time.UnixMilli(last + int64(c.IntervalHours)*3600*1000)
	}
	next := time.Time{}
	if since, ok := parseDate(c.ChangedAt); ok {
		next = s.slotAfter(time.UnixMilli(since), c.TimeOfDay)
	} else if !attempted {
		// stored without the time it was set: from now
		next = s.slotAfter(s.o.Now(), c.TimeOfDay)
	}
	if attempted {
		days := max(int(c.IntervalHours)/24-1, 0)
		if after := s.slotAfter(time.UnixMilli(last).In(s.location()).AddDate(0, 0, days), c.TimeOfDay); after.After(next) {
			next = after
		}
	}
	return next
}

// slotAfter is the first time after t at which a clock in the server's
// zone shows the time of day.
func (s *Service) slotAfter(t time.Time, timeOfDay string) time.Time {
	hour, _ := strconv.Atoi(timeOfDay[:2])
	minute, _ := strconv.Atoi(timeOfDay[3:])
	zone := s.location()
	local := t.In(zone)
	slot := time.Date(local.Year(), local.Month(), local.Day(), hour, minute, 0, 0, zone)
	for !slot.After(t) {
		local = local.AddDate(0, 0, 1)
		slot = time.Date(local.Year(), local.Month(), local.Day(), hour, minute, 0, 0, zone)
	}
	return slot
}

// location is Options.Location, else the server's time zone.
func (s *Service) location() *time.Location {
	if s.o.Location != nil {
		return s.o.Location
	}
	return serverzone.Location()
}

// TimeZone names the zone a backup's time of day is read in: "UTC",
// "Europe/Berlin".
func (s *Service) TimeZone() string {
	return s.location().String()
}

// parseDate is Date.parse(v || "") for the times this service writes.
func parseDate(v any) (int64, bool) {
	text, ok := v.(string)
	if !ok || text == "" {
		return 0, false
	}
	for _, layout := range []string{"2006-01-02T15:04:05.000Z07:00", time.RFC3339Nano, "2006-01-02"} {
		if t, err := time.Parse(layout, text); err == nil {
			return t.UnixMilli(), true
		}
	}
	return 0, false
}

// Run is the job: every minute RunIfDue, until ctx ends. A failed run is
// logged.
func (s *Service) Run(ctx context.Context) {
	tick, stop := s.o.Ticker(time.Minute)
	defer stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
			if s.o.Lease != nil && !s.o.Lease() {
				continue
			}
			skip, result, err := s.RunIfDue(ctx)
			entry := ""
			var incomplete *backup.IncompleteError
			if result != nil {
				entry = "Scheduled full backup created (" + filepath.Base(result.Filename) + ")"
			} else if errors.As(err, &incomplete) {
				entry = "Scheduled full backup: " + incomplete.Error()
			}
			if entry != "" && s.o.Audit != nil {
				if auditErr := s.o.Audit.Write(ctx, 0, "backup_created", entry, ""); auditErr != nil {
					logging.Logf("backup", "Scheduled backup audit: %s", auditErr.Error())
				}
			}
			if skip == nil || err != nil {
				jobs.Ran(ctx, err)
			}
			if err != nil {
				logging.Logf("backup", "Scheduled backup failed: %s", err.Error())
			}
		}
	}
}

// TestDestination makes the destination of a schedule, writes a probe file
// there and removes it.
func (s *Service) TestDestination(v any) (string, error) {
	c, err := Normalize(v)
	if err != nil {
		return "", err
	}
	destination, err := s.ResolveDestination(c)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(destination, 0o777); err != nil {
		return "", backup.NodeFSError(err, "mkdir", destination)
	}
	probe := filepath.Join(destination, fmt.Sprintf(".neodesk-backup-probe-%d-%d", s.o.PID, s.o.Now().UnixMilli()))
	f, err := os.OpenFile(probe, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", backup.NodeFSError(err, "open", probe)
	}
	_, werr := f.WriteString("NeoDesk backup destination test\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	_ = os.Remove(probe)
	if werr != nil {
		return "", backup.NodeFSError(werr, "write", "")
	}
	return destination, nil
}
