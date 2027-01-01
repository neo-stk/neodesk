package scheduledbackup

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/backup"
	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// fakeBackups makes small archives with the real archive code, so the
// checks of a run are the real ones; it can be told to fail or to wait.
type fakeBackups struct {
	mu      sync.Mutex
	now     func() time.Time
	made    int
	fail    error
	corrupt bool
	parts   string // the manifest's components, "" for the dump
	dump    string // the dump, "" for one with a table
	missing []backup.Missing
	lost    backup.LostRows
	hold    chan struct{}
	started chan struct{}
}

func (f *fakeBackups) CreateFullBackup(context.Context) ([]byte, string, error) {
	if f.started != nil {
		f.started <- struct{}{}
	}
	if f.hold != nil {
		<-f.hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return nil, "", f.fail
	}
	f.made++
	missing, err := json.Marshal(f.missing)
	if err != nil {
		return nil, "", err
	}
	manifest := `{"_format":"neodesk-full-backup","_version":1,"tables":["users"],"missing":` + string(missing) + `,"components":[` + cmp.Or(f.parts, `"console/data.json"`) + `]}`
	if f.corrupt {
		manifest = `{"_format":"other","_version":1}`
	}
	archive, err := backup.CreateTarGz([]backup.Entry{
		{Name: "manifest.json", Data: []byte(manifest)},
		{Name: "console/data.json", Data: []byte(cmp.Or(f.dump, `{"_engine":"sqlite","tables":{"users":[]}}`))},
	}, 1)
	if err != nil {
		return nil, "", err
	}
	name := "neodesk-backup-" + f.now().UTC().Format("2006-01-02-15-04-05")
	if f.missing != nil {
		return archive, name + "-incomplete.tar.gz", &backup.IncompleteError{Missing: f.missing}
	}
	return archive, name + ".tar.gz", nil
}

func (f *fakeBackups) LostRows() (backup.LostRows, error) { return f.lost, nil }

func (f *fakeBackups) ValidateFullBackup(buf []byte) backup.Validation {
	return backup.New(backup.Options{}).ValidateFullBackup(buf)
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newTestService(t *testing.T) (*Service, *fakeBackups, *clock, string) {
	t.Helper()
	db := storetest.Migrated(t)
	clk := &clock{t: time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)}
	fb := &fakeBackups{now: clk.now}
	data := t.TempDir()
	s := New(Options{Store: db, Backups: fb, DataDir: data, AppDir: "/app/console", Now: clk.now, PID: 42})
	return s, fb, clk, data
}

func status(t *testing.T, s *Service) *branding.Object {
	t.Helper()
	v, err := s.GetStatus(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return v.(*branding.Object)
}

func TestRunWritesArchiveAndChecksum(t *testing.T) {
	s, _, _, data := newTestService(t)
	ctx := context.Background()
	res, err := s.CreateScheduledBackup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(data, "scheduled-backups")
	name := "neodesk-backup-2026-11-10-10-00-00.tar.gz"
	if res.Filename != filepath.Join(dir, name) {
		t.Errorf("filename %q", res.Filename)
	}
	archive, err := os.ReadFile(res.Filename)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(archive)
	if res.SHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("sha256 %s", res.SHA256)
	}
	side, err := os.ReadFile(res.Filename + ".sha256")
	if err != nil || string(side) != res.SHA256+"  "+name+"\n" {
		t.Errorf("checksum file %q %v", side, err)
	}
	for _, f := range []string{res.Filename, res.Filename + ".sha256"} {
		if info, _ := os.Stat(f); info.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %o", f, info.Mode().Perm())
		}
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Errorf("leftovers in the folder: %v", entries)
	}
	st := status(t, s)
	if got := branding.Stringify(st); got != `{"last_attempt_at":"2026-11-10T10:00:00.000Z","last_success_at":"2026-11-10T10:00:00.000Z","last_file":"`+res.Filename+
		`","last_sha256":"`+res.SHA256+`","last_validation":{"valid":true,"components":["console/data.json"],"size_bytes":`+strconv.Itoa(len(archive))+`},"last_error":null,"last_pruned":0}` {
		t.Errorf("status %s", got)
	}
}

func TestRetentionKeepsTheNewest(t *testing.T) {
	s, _, clk, data := newTestService(t)
	ctx := context.Background()
	if _, err := s.SaveConfig(ctx, mustParse(t, `{"retention_count":2}`)); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(data, "scheduled-backups")
	var names []string
	for i := 0; i < 4; i++ {
		res, err := s.CreateScheduledBackup(ctx)
		if err != nil {
			t.Fatal(err)
		}
		// modification times in the order of the runs
		mod := clk.now()
		if err := os.Chtimes(res.Filename, mod, mod); err != nil {
			t.Fatal(err)
		}
		names = append(names, filepath.Base(res.Filename))
		if i >= 2 && (len(res.Deleted) != 1 || res.Deleted[0] != names[i-2]) {
			t.Errorf("run %d deleted %q", i, res.Deleted)
		}
		clk.add(time.Hour)
	}
	var left []string
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		left = append(left, e.Name())
	}
	want := []string{names[2], names[2] + ".sha256", names[3], names[3] + ".sha256"}
	if strings.Join(left, ",") != strings.Join(want, ",") {
		t.Errorf("left %q, want %q", left, want)
	}
	// other files of the folder are never touched
	other := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(other, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateScheduledBackup(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Error("prune removed a file that is no archive")
	}
}

// An incomplete backup is kept and is an error that names what it lacks. It
// is no success, and the complete ones stay whatever comes after them.
func TestAnIncompleteRunIsAnErrorAndKeepsTheCompleteOnes(t *testing.T) {
	s, fb, clk, data := newTestService(t)
	ctx := t.Context()
	if _, err := s.SaveConfig(ctx, mustParse(t, `{"retention_count":1}`)); err != nil {
		t.Fatal(err)
	}
	whole, err := s.CreateScheduledBackup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fb.missing = []backup.Missing{{Table: "audit_log", Reason: "malformed"}}
	var last string
	for range 2 {
		clk.add(time.Hour)
		_, err := s.CreateScheduledBackup(ctx)
		var incomplete *backup.IncompleteError
		if !errors.As(err, &incomplete) || !strings.Contains(err.Error(), "audit_log (malformed)") {
			t.Fatalf("incomplete: %v", err)
		}
		last = incomplete.File
		if err := os.Chtimes(last, clk.now(), clk.now()); err != nil {
			t.Fatal(err)
		}
	}
	var left []string
	entries, _ := os.ReadDir(filepath.Join(data, "scheduled-backups"))
	for _, e := range entries {
		left = append(left, e.Name())
	}
	want := []string{filepath.Base(whole.Filename), filepath.Base(whole.Filename) + ".sha256", filepath.Base(last), filepath.Base(last) + ".sha256"}
	if !slices.Equal(left, want) {
		t.Errorf("left %q, want %q", left, want)
	}
	st := branding.Stringify(status(t, s))
	for _, part := range []string{`"last_success_at":"2026-11-10T10:00:00.000Z"`, `"last_file":"` + whole.Filename + `"`,
		`"last_validation":{"valid":false,"missing":[{"name":"audit_log","reason":"malformed"}]}`, `"last_error":"the backup is incomplete, it lacks audit_log (malformed)`} {
		if !strings.Contains(st, part) {
			t.Errorf("status %s lacks %s", st, part)
		}
	}
}

// A run that fails after the archive is in place leaves no file.
func TestAFailedRunLeavesNoFile(t *testing.T) {
	s, _, _, data := newTestService(t)
	dir := filepath.Join(data, "scheduled-backups")
	blocker := filepath.Join(dir, "neodesk-backup-2026-11-10-10-00-00.tar.gz.sha256")
	if err := os.MkdirAll(filepath.Join(blocker, "inside"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateScheduledBackup(t.Context()); err == nil {
		t.Fatal("the checksum went over a folder")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("left in the folder: %v", entries)
	}
}

// Why a run failed is noted also when its caller went away, or when the
// database was away with it and comes back later.
func TestTheEndOfARunIsNotedLater(t *testing.T) {
	s, fb, _, _ := newTestService(t)
	fb.fail = errors.New("connection lost")
	fb.started = make(chan struct{})
	fb.hold = make(chan struct{})
	run := func(ctx context.Context, meanwhile func()) {
		done := make(chan struct{})
		go func() {
			_, _ = s.CreateScheduledBackup(ctx)
			close(done)
		}()
		<-fb.started
		if branding.Field(status(t, s), "last_error") != nil {
			t.Error("a run that goes on counts as failed")
		}
		meanwhile()
		fb.hold <- struct{}{}
		<-done
	}
	ctx, cancel := context.WithCancel(t.Context())
	run(ctx, cancel)
	if got := branding.Field(status(t, s), "last_error"); got != "connection lost" {
		t.Errorf("after the caller went away: %v", got)
	}
	run(t.Context(), func() {
		if _, err := s.o.Store.Exec(t.Context(), `ALTER TABLE settings RENAME TO gone`); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := s.o.Store.Exec(t.Context(), `ALTER TABLE gone RENAME TO settings`); err != nil {
		t.Fatal(err)
	}
	if got := branding.Field(status(t, s), "last_error"); got != "connection lost" {
		t.Errorf("after the database came back: %v", got)
	}
}

func TestFailedRunsAreRecorded(t *testing.T) {
	s, fb, _, data := newTestService(t)
	ctx := context.Background()

	fb.corrupt = true
	if _, err := s.CreateScheduledBackup(ctx); err == nil || err.Error() != "Generated backup failed validation: Archive is not a NeoDesk full backup (wrong _format)" {
		t.Errorf("corrupt: %v", err)
	}
	st := branding.Stringify(status(t, s))
	if !strings.Contains(st, `"last_validation":{"valid":false},"last_error":"Generated backup failed validation`) {
		t.Errorf("status %s", st)
	}
	fb.corrupt = false
	fb.dump = `{"_engine":"sqlite","tables":{}}`
	if _, err := s.CreateScheduledBackup(ctx); err == nil || err.Error() != "Generated backup failed validation: Archive holds no tables of the database (console/data.json)" {
		t.Errorf("no tables: %v", err)
	}
	fb.dump = ""
	fb.parts = `"console/data.json","goserver/db_v2.sqlite3"`
	if _, err := s.CreateScheduledBackup(ctx); err == nil || err.Error() != "Generated backup failed validation: Archive is missing goserver/db_v2.sqlite3" {
		t.Errorf("no database file: %v", err)
	}
	fb.parts = ""

	fb.fail = errors.New("dump failed")
	if _, err := s.CreateScheduledBackup(ctx); err == nil || err.Error() != "dump failed" {
		t.Errorf("fail: %v", err)
	}
	fb.fail = nil

	// a destination that cannot be made
	blocker := filepath.Join(data, "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveConfig(ctx, mustParse(t, `{"destination_type":"path","destination_path":"`+filepath.Join(blocker, "sub")+`"}`)); err != nil {
		t.Fatal(err)
	}
	_, err := s.CreateScheduledBackup(ctx)
	want := "ENOTDIR: not a directory, mkdir '" + filepath.Join(blocker, "sub") + "'"
	if err == nil || err.Error() != want {
		t.Errorf("unwritable: %v, want %s", err, want)
	}
	if !strings.Contains(branding.Stringify(status(t, s)), `"last_error":"`+want+`"`) {
		t.Errorf("status %s", branding.Stringify(status(t, s)))
	}
	// the service is free again after every failure
	if _, err := s.SaveConfig(ctx, mustParse(t, `{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateScheduledBackup(ctx); err != nil {
		t.Errorf("after the failures: %v", err)
	}
}

// RV20: a run that cannot put its archive in place removes its temporary
// file, and a run that succeeds removes the temporary files earlier runs
// left an hour or more ago, but not a younger one, which a run may still
// be writing.
func TestTemporaryFilesDoNotStay(t *testing.T) {
	s, _, clk, data := newTestService(t)
	ctx := context.Background()
	dir := filepath.Join(data, "scheduled-backups")
	name := "neodesk-backup-2026-11-10-10-00-00.tar.gz"
	// a folder that holds a file cannot take the archive's place
	if err := os.MkdirAll(filepath.Join(dir, name, "inside"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateScheduledBackup(ctx); err == nil {
		t.Fatal("the run put its archive over a folder")
	}
	tmpFiles := func() []string {
		var out []string
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".tmp") {
				out = append(out, e.Name())
			}
		}
		return out
	}
	if left := tmpFiles(); len(left) != 0 {
		t.Fatalf("the failed run left %v", left)
	}
	if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}

	old := filepath.Join(dir, name+".7.1762768800000.tmp")
	young := filepath.Join(dir, name+".8.1762772000000.tmp")
	other := filepath.Join(dir, "notes.tmp")
	for _, p := range []string{old, young, other} {
		if err := os.WriteFile(p, []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	clk.add(time.Minute)
	for p, age := range map[string]time.Duration{old: 61 * time.Minute, young: 10 * time.Minute, other: 5 * time.Hour} {
		at := clk.now().Add(-age)
		if err := os.Chtimes(p, at, at); err != nil {
			t.Fatal(err)
		}
	}
	res, err := s.CreateScheduledBackup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if left := tmpFiles(); strings.Join(left, ",") != filepath.Base(young)+",notes.tmp" {
		t.Errorf("temporary files after the run: %v", left)
	}
	if len(res.Deleted) != 0 {
		t.Errorf("deleted %v", res.Deleted)
	}
}

func TestOneRunAtATime(t *testing.T) {
	s, fb, _, _ := newTestService(t)
	ctx := context.Background()
	fb.hold = make(chan struct{})
	fb.started = make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() {
		_, err := s.CreateScheduledBackup(ctx)
		done <- err
	}()
	<-fb.started
	second := make(chan error, 1)
	go func() {
		_, err := s.CreateScheduledBackup(ctx)
		second <- err
	}()
	select {
	case err := <-second:
		if !errors.Is(err, ErrRunning) || err.Error() != "A scheduled backup is already running" {
			t.Errorf("second run: %v", err)
		}
	case <-time.After(15 * time.Second):
		// it started a second backup and waits behind the first
		t.Fatal("a second run started while the first one was going on")
	}
	if skip, _, err := s.RunIfDue(ctx); err != nil || skip == nil || skip.Reason != "running" {
		t.Errorf("due check while running: %+v %v", skip, err)
	}
	fb.started = nil
	close(fb.hold)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateScheduledBackup(ctx); err != nil {
		t.Errorf("after the run: %v", err)
	}
}

// BK7: a run whose state cannot be read or saved at the start frees the
// service again, so the next run is not refused as already running.
func TestRunFlagClearsWhenTheStateFails(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		clk := &clock{t: time.Date(2026, 11, 10, 10, 0, 0, 0, time.UTC)}
		s := New(Options{Store: db, Backups: &fakeBackups{now: clk.now}, DataDir: t.TempDir(), AppDir: "/app/console", Now: clk.now, PID: 42})
		if _, err := db.Exec(ctx, `ALTER TABLE settings RENAME TO settings_away`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CreateScheduledBackup(ctx); err == nil || errors.Is(err, ErrRunning) {
			t.Fatalf("run without the settings table: %v", err)
		}
		if _, err := db.Exec(ctx, `ALTER TABLE settings_away RENAME TO settings`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CreateScheduledBackup(ctx); err != nil {
			t.Errorf("the run after the failed one: %v", err)
		}
		if skip, _, err := s.RunIfDue(ctx); err != nil || skip == nil || skip.Reason != "disabled" {
			t.Errorf("due check after the failed run: %+v %v", skip, err)
		}
	})
}

func TestRunIfDue(t *testing.T) {
	s, fb, clk, _ := newTestService(t)
	// A real clock has moved on by the next look
	s.o.Now = func() time.Time { clk.add(time.Nanosecond); return clk.now() }
	ctx := context.Background()
	if skip, _, _ := s.RunIfDue(ctx); skip == nil || skip.Reason != "disabled" {
		t.Errorf("disabled: %+v", skip)
	}
	if _, err := s.SaveConfig(ctx, mustParse(t, `{"enabled":true,"interval_hours":2}`)); err != nil {
		t.Fatal(err)
	}
	if skip, res, err := s.RunIfDue(ctx); skip != nil || res == nil || err != nil {
		t.Fatalf("first run: %+v %v", skip, err)
	}
	clk.add(2*time.Hour - time.Millisecond)
	if skip, _, _ := s.RunIfDue(ctx); skip == nil || skip.Reason != "not_due" {
		t.Errorf("before the interval: %+v", skip)
	}
	clk.add(time.Millisecond)
	if skip, res, _ := s.RunIfDue(ctx); skip != nil || res == nil {
		t.Errorf("at the interval: %+v", skip)
	}
	if fb.made != 2 {
		t.Errorf("%d archives", fb.made)
	}
	// a failed attempt counts as an attempt
	fb.fail = errors.New("x")
	clk.add(2 * time.Hour)
	if _, _, err := s.RunIfDue(ctx); err == nil {
		t.Error("the failing run did not report")
	}
	fb.fail = nil
	clk.add(time.Hour)
	if skip, _, _ := s.RunIfDue(ctx); skip == nil || skip.Reason != "not_due" {
		t.Errorf("after a failed attempt: %+v", skip)
	}
}

// The job checks once a minute; it is driven here by a ticker the test
// owns, so nothing waits for a real minute.
func TestJobRunsOnItsTicker(t *testing.T) {
	s, fb, clk, _ := newTestService(t)
	s.o.Audit = auditlog.New(s.o.Store)
	ctx, cancel := context.WithCancel(context.Background())
	tick := make(chan time.Time)
	var interval time.Duration
	s.o.Ticker = func(d time.Duration) (<-chan time.Time, func()) {
		interval = d
		return tick, func() {}
	}
	if _, err := s.SaveConfig(context.Background(), mustParse(t, `{"enabled":true,"interval_hours":1}`)); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	tick <- time.Now()
	tick <- time.Now() // the second tick waits until the first check is through
	cancel()
	<-done
	if interval != time.Minute {
		t.Errorf("interval %v", interval)
	}
	if fb.made != 1 {
		t.Errorf("%d runs, want 1 (the second tick is not due)", fb.made)
	}
	var details string
	var count int
	if err := s.o.Store.QueryRow(t.Context(), `SELECT COUNT(*), COALESCE(MAX(details), '') FROM audit_log WHERE action = 'backup_created' AND user_id IS NULL`).Scan(&count, &details); err != nil {
		t.Fatal(err)
	}
	if want := "Scheduled full backup created (neodesk-backup-" + clk.now().Format("2006-01-02-15-04-05") + ".tar.gz)"; count != 1 || details != want {
		t.Errorf("timer wrote %d system audit entries with details %q, want one with %q", count, details, want)
	}
}

// With several instances only the one that holds the scheduled-backups
// lease makes the due backup; the ticks of the others make none.
func TestJobRunsOnlyOnTheLeaseHolder(t *testing.T) {
	for _, held := range []bool{false, true} {
		s, fb, _, _ := newTestService(t)
		s.o.Lease = func() bool { return held }
		tick := make(chan time.Time)
		s.o.Ticker = func(time.Duration) (<-chan time.Time, func()) { return tick, func() {} }
		if _, err := s.SaveConfig(context.Background(), mustParse(t, `{"enabled":true,"interval_hours":1}`)); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { s.Run(ctx); close(done) }()
		tick <- time.Now()
		tick <- time.Now() // the second tick waits until the first check is through
		cancel()
		<-done
		want := 0
		if held {
			want = 1
		}
		if fb.made != want {
			t.Errorf("lease held %v: %d backups, want %d", held, fb.made, want)
		}
	}
}

func TestDestinationProbe(t *testing.T) {
	s, _, _, data := newTestService(t)
	dir := filepath.Join(data, "probe", "deep")
	got, err := s.TestDestination(mustParse(t, `{"destination_type":"path","destination_path":" `+dir+` "}`))
	if err != nil || got != dir {
		t.Fatalf("%q %v", got, err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Errorf("the probe stayed: %v", entries)
	}
	if _, err := s.TestDestination(mustParse(t, `{"destination_type":"path","destination_path":"/app/console/sub"}`)); err == nil ||
		err.Error() != "The NeoDesk application directory cannot be used as a backup destination" {
		t.Errorf("app folder: %v", err)
	}
}

// A folder that cannot be made answers at once. Node's recursive mkdir
// looped for ever below /proc (BUGS.md BK15).
func TestDestinationBelowProc(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs /proc")
	}
	s, _, _, _ := newTestService(t)
	done := make(chan error, 1)
	go func() {
		_, err := s.TestDestination(mustParse(t, `{"destination_type":"path","destination_path":"/proc/bk-test"}`))
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || err.Error() != "ENOENT: no such file or directory, mkdir '/proc/bk-test'" {
			t.Errorf("err %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no answer")
	}
}

func mustParse(t *testing.T, text string) any {
	t.Helper()
	v, err := branding.ParseJSON([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return v
}
