//go:build unix

package encode

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/files"
)

// clock is a time that moves only when told to, also by the writer's
// waits. It starts now, so it agrees with the files' times.
type clock struct {
	mu    sync.Mutex
	t     time.Time
	slept time.Duration
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}
func (c *clock) sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.t, c.slept = c.t.Add(d), c.slept+d
	c.mu.Unlock()
	return nil
}

// faulty is a file that fails as told: the next write writes the given
// number of bytes and fails, the next sync fails. It records how much of
// the file was synced and the largest size it saw, to show the file
// never shrinks.
type faulty struct {
	*os.File
	mu        sync.Mutex
	failWrite error
	writeOnly int // bytes the failing write writes
	failSync  error
	syncs     int
	synced    int64
}

func (f *faulty) Write(b []byte) (int, error) {
	f.mu.Lock()
	err, n := f.failWrite, f.writeOnly
	f.failWrite = nil
	f.mu.Unlock()
	if err != nil {
		k, _ := f.File.Write(b[:min(n, len(b))])
		return k, err
	}
	return f.File.Write(b)
}

func (f *faulty) Sync() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.failSync; err != nil {
		f.failSync = nil
		return err
	}
	f.syncs++
	if fi, err := f.File.Stat(); err == nil {
		f.synced = fi.Size()
	}
	return f.File.Sync()
}

// opened is a writer in a temp folder with a clock and faulty files; the
// last opened file is in files[len-1].
type opened struct {
	*FileWriter
	clock   *clock
	files   []*faulty
	dir     string
	dirSync func(string) error // nil: the real one
}

func openTest(t *testing.T, o FileOptions) *opened {
	t.Helper()
	return openIn(t, t.TempDir(), o)
}

func openIn(t *testing.T, dir string, o FileOptions) *opened {
	t.Helper()
	ot, err := tryOpen(dir, o, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ot.Close() })
	return ot
}

// tryOpen opens a writer; folder syncs go through dirSync when it isn't
// nil.
func tryOpen(dir string, o FileOptions, dirSync func(string) error) (*opened, error) {
	ot := &opened{clock: &clock{t: time.Now()}, dir: dir, dirSync: dirSync}
	w, err := openFile(dir, o, func(w *FileWriter) {
		w.now, w.sleep = ot.clock.now, ot.clock.sleep
		w.wrap = func(f *os.File) file {
			ff := &faulty{File: f}
			ot.files = append(ot.files, ff)
			return ff
		}
		w.sync = func(d string) error {
			if ot.dirSync != nil {
				return ot.dirSync(d)
			}
			return files.SyncDir(d)
		}
	})
	if err != nil {
		return nil, err
	}
	ot.FileWriter = w
	return ot, nil
}

func (o *opened) last() *faulty { return o.files[len(o.files)-1] }

func lines(s ...string) [][]byte {
	out := make([][]byte, len(s))
	for i, x := range s {
		out[i] = []byte(x)
	}
	return out
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestFileAppendsLinesAndSyncsThem(t *testing.T) {
	w := openTest(t, FileOptions{})
	if want := filepath.Join(w.dir, "wazuh", "neodesk.json"); w.path != want {
		t.Fatalf("path %s, want %s", w.path, want)
	}
	for _, batch := range [][][]byte{lines(`{"a":1}`, `{"b":2}`), lines(`{"c":3}`)} {
		n, err := w.Write(context.Background(), batch)
		if err != nil || n != len(batch) {
			t.Fatalf("wrote %d: %v", n, err)
		}
		// what Write confirmed is synced
		if fi, _ := os.Stat(w.path); w.last().synced != fi.Size() {
			t.Fatalf("synced %d of %d bytes", w.last().synced, fi.Size())
		}
	}
	if got := read(t, w.path); got != "{\"a\":1}\n{\"b\":2}\n{\"c\":3}\n" {
		t.Fatalf("file holds %q", got)
	}
}

func TestFileModes(t *testing.T) {
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	groups, _ := os.Getgroups()
	gid := os.Getgid()
	for _, g := range groups {
		if g != gid {
			gid = g // a group that is not the default, so the test sees the change
			break
		}
	}
	w := openTest(t, FileOptions{Group: &gid})
	if _, err := w.Write(context.Background(), lines("{}")); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(w.path)
	di, _ := os.Stat(filepath.Dir(w.path))
	if fi.Mode().Perm() != 0o640 || di.Mode().Perm() != 0o750 {
		t.Fatalf("file %v, folder %v", fi.Mode().Perm(), di.Mode().Perm())
	}
	if st := fi.Sys().(*syscall.Stat_t); int(st.Gid) != gid {
		t.Fatalf("group %d, want %d", st.Gid, gid)
	}
	if st := di.Sys().(*syscall.Stat_t); int(st.Gid) != gid {
		t.Fatalf("folder group %d, want %d", st.Gid, gid)
	}
	// a file and folder of ours someone opened up are closed again
	_ = w.Close()
	if err := os.Chmod(w.path, 0o666); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(w.path), 0o777); err != nil {
		t.Fatal(err)
	}
	w2 := openIn(t, w.dir, FileOptions{})
	fi, _ = os.Stat(w2.path)
	di, _ = os.Stat(filepath.Dir(w2.path))
	if fi.Mode().Perm() != 0o640 || di.Mode().Perm() != 0o750 {
		t.Fatalf("after opening again: file %v, folder %v", fi.Mode().Perm(), di.Mode().Perm())
	}
}

// A link where the file or the folder belongs is refused, and what it
// points to stays as it was.
func TestFileRefusesLinks(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(victim, []byte("mine\nhalf"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "wazuh"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(dir, "wazuh", FileName)); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFile(dir, FileOptions{}); err == nil || !strings.Contains(err.Error(), "link") {
		t.Fatalf("a link at the file's place: %v", err)
	}
	if fi, _ := os.Stat(victim); fi.Mode().Perm() != 0o600 || read(t, victim) != "mine\nhalf" {
		t.Fatalf("the link's target changed: %v %q", fi.Mode().Perm(), read(t, victim))
	}

	// the folder is a link
	dir2 := t.TempDir()
	if err := os.Symlink(t.TempDir(), filepath.Join(dir2, "wazuh")); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFile(dir2, FileOptions{}); err == nil || !strings.Contains(err.Error(), "not a folder") {
		t.Fatalf("a link at the folder's place: %v", err)
	}

	// a named pipe: refused, without hanging
	dir3 := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir3, "wazuh"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir3, "wazuh", FileName), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFile(dir3, FileOptions{}); err == nil || !strings.Contains(err.Error(), "regular") {
		t.Fatalf("a pipe at the file's place: %v", err)
	}

	// a link that appears after the start is refused on the next write
	w := openTest(t, FileOptions{})
	if err := os.Remove(w.path); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, w.path); err != nil {
		t.Fatal(err)
	}
	if n, err := w.Write(context.Background(), lines("{}")); n != 0 || err == nil || OutcomeOf(err) != Retry {
		t.Fatalf("write through a new link: %d, %v", n, err)
	}
	if read(t, victim) != "mine\nhalf" {
		t.Fatal("wrote through the link")
	}
}

// A folder of another user is refused: run as root to see it.
func TestFileRefusesAFolderOfAnotherUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to make a folder of another user")
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "wazuh"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(filepath.Join(dir, "wazuh"), 65534, 65534); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFile(dir, FileOptions{}); err == nil || !strings.Contains(err.Error(), "another user") {
		t.Fatalf("got %v", err)
	}
}

func TestFileRefusesWhatIsNotOneLine(t *testing.T) {
	long := `{"x":"` + strings.Repeat("x", catalogue.MaxLine) + `"}`
	for _, bad := range []string{"", "a\nb", "a\r", "\n", long} {
		w := openTest(t, FileOptions{})
		n, err := w.Write(context.Background(), lines(`{"ok":1}`, bad, `{"ok":2}`))
		var le *LineError
		if n != 1 || !errors.As(err, &le) || le.Index != 1 || !errors.Is(err, ErrNotOneLine) || OutcomeOf(err) != Final {
			t.Fatalf("%q: wrote %d: %v", bad, n, err)
		}
		if got := read(t, w.path); got != "{\"ok\":1}\n" {
			t.Fatalf("%q: file holds %q", bad, got)
		}
	}
	w := openTest(t, FileOptions{})
	edge := `"` + strings.Repeat("x", catalogue.MaxLine-3) + `"`
	if n, err := w.Write(context.Background(), lines(edge)); n != 1 || err != nil {
		t.Fatalf("a line of %d bytes: %d, %v", len(edge), n, err)
	}
}

// numbered writes count lines of about 50 bytes from from on, in batches.
func numbered(t *testing.T, w *opened, from, count, batch int) {
	t.Helper()
	for i := from; i < from+count; i += batch {
		var b [][]byte
		for j := i; j < i+batch && j < from+count; j++ {
			b = append(b, []byte(fmt.Sprintf(`{"n":%06d,"pad":"%s"}`, j, strings.Repeat("p", 30))))
		}
		if n, err := w.Write(context.Background(), b); err != nil || n != len(b) {
			t.Fatalf("wrote %d of %d: %v", n, len(b), err)
		}
		w.clock.add(time.Second)
	}
}

func TestFileRotates(t *testing.T) {
	w := openTest(t, FileOptions{MaxBytes: 1000, Keep: 3, MinAge: time.Second, Rate: 1e9, Burst: 1000})
	numbered(t, w, 0, 400, 7)
	var all []string
	for _, name := range []string{".3", ".2", ".1", ""} {
		b := read(t, w.path+name)
		if len(b) > 1000 || !strings.HasSuffix(b, "\n") {
			t.Fatalf("%s: %d bytes, ends %q", name, len(b), b[len(b)-3:])
		}
		all = append(all, strings.Split(strings.TrimSuffix(b, "\n"), "\n")...)
	}
	if _, err := os.Stat(w.path + ".4"); !os.IsNotExist(err) {
		t.Fatalf(".4 exists: %v", err)
	}
	// the kept files hold the newest lines, in order, each once
	first := 400 - len(all)
	for i, l := range all {
		if want := fmt.Sprintf(`{"n":%06d,`, first+i); !strings.HasPrefix(l, want) {
			t.Fatalf("line %d is %s, want %s...", i, l, want)
		}
	}
	if len(all) < 50 {
		t.Fatalf("only %d lines kept", len(all))
	}
}

// A file is not rotated again before MinAge after the last rotation, also
// not after a restart: the agent would skip the file between. It grows
// past MaxBytes meanwhile, up to HardMaxBytes; then Write says ErrFull,
// the events wait, and no line is lost.
func TestFileRotationAgeAndHardLimit(t *testing.T) {
	o := FileOptions{MaxBytes: 1000, HardMaxBytes: 3000, Keep: 3, MinAge: time.Hour, Rate: 1e9, Burst: 1000}
	w := openTest(t, o)
	numbered(t, w, 0, 25, 5) // about 1250 bytes: the first rotation may happen at once
	if _, err := os.Stat(w.path + ".1"); err != nil {
		t.Fatalf("no first rotation: %v", err)
	}
	_ = w.Close()
	// a restart doesn't make the file old enough
	w = openIn(t, w.dir, o)
	numbered(t, w, 25, 50, 5) // about 2500 bytes in the new file
	if _, err := os.Stat(w.path + ".2"); !os.IsNotExist(err) {
		t.Fatalf("rotated again within MinAge after a restart: %v", err)
	}
	var b [][]byte
	for j := 75; j < 100; j++ {
		b = append(b, []byte(fmt.Sprintf(`{"n":%06d,"pad":"%s"}`, j, strings.Repeat("p", 30))))
	}
	n, err := w.Write(context.Background(), b)
	if !errors.Is(err, ErrFull) || OutcomeOf(err) != Retry || n == 0 || n == len(b) {
		t.Fatalf("at the hard limit: %d, %v", n, err)
	}
	if fi, _ := os.Stat(w.path); fi.Size() > 3000 {
		t.Fatalf("file of %d bytes past the hard limit", fi.Size())
	}
	w.clock.add(time.Hour)
	if m, err := w.Write(context.Background(), b[n:]); err != nil || m != len(b)-n {
		t.Fatalf("after MinAge: %d, %v", m, err)
	}
	all := read(t, w.path+".2") + read(t, w.path+".1") + read(t, w.path)
	for j := 0; j < 100; j++ {
		if c := strings.Count(all, fmt.Sprintf(`{"n":%06d,`, j)); c != 1 {
			t.Fatalf("line %d is there %d times", j, c)
		}
	}
}

// fileSizes records the file's size after each step, to show it never
// shrinks.
type fileSizes struct {
	t    *testing.T
	path string
	last int64
}

func (s *fileSizes) check() {
	s.t.Helper()
	fi, err := os.Stat(s.path)
	if err != nil {
		s.t.Fatal(err)
	}
	if fi.Size() < s.last {
		s.t.Fatalf("the file shrank from %d to %d bytes", s.last, fi.Size())
	}
	s.last = fi.Size()
}

// A full disk or a failed sync: the file is never cut back (Wazuh would
// read it again from its start), a half line is ended with a line break,
// and a retry doesn't double the lines that reached the file.
func TestFileFailures(t *testing.T) {
	w := openTest(t, FileOptions{})
	ctx := context.Background()
	sizes := &fileSizes{t: t, path: w.path}
	if _, err := w.Write(ctx, lines(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	sizes.check()

	// the disk fills in the middle of the second line
	w.last().failWrite, w.last().writeOnly = syscall.ENOSPC, len(`{"b":2}`+"\n")+3
	n, err := w.Write(ctx, lines(`{"b":2}`, `{"c":3}`))
	if n != 0 || !errors.Is(err, syscall.ENOSPC) || OutcomeOf(err) != Retry {
		t.Fatalf("wrote %d: %v", n, err)
	}
	sizes.check()
	if n, err := w.Write(ctx, lines(`{"b":2}`, `{"c":3}`)); n != 2 || err != nil {
		t.Fatalf("again: %d, %v", n, err)
	}
	sizes.check()
	if got := read(t, w.path); got != "{\"a\":1}\n{\"b\":2}\n{\"c\n{\"c\":3}\n" {
		t.Fatalf("file holds %q", got)
	}

	// a failed sync: the line is in the file but not confirmed; the
	// retry syncs it and doesn't write it again
	w.last().failSync = syscall.EIO
	if n, err := w.Write(ctx, lines(`{"d":4}`)); n != 0 || !errors.Is(err, syscall.EIO) {
		t.Fatalf("failed sync: %d, %v", n, err)
	}
	sizes.check()
	syncs := w.last().syncs
	if n, err := w.Write(ctx, lines(`{"d":4}`, `{"e":5}`)); n != 2 || err != nil {
		t.Fatalf("after the failed sync: %d, %v", n, err)
	}
	if strings.Count(read(t, w.path), `{"d":4}`) != 1 || w.last().syncs <= syncs {
		t.Fatalf("file holds %q", read(t, w.path))
	}
	sizes.check()

	// nothing is written while a sync is due
	w.last().failSync = syscall.EIO
	_, _ = w.Write(ctx, lines(`{"f":6}`))
	w.last().failSync = syscall.EIO
	before := read(t, w.path)
	if n, err := w.Write(ctx, lines(`{"g":7}`)); n != 0 || err == nil || read(t, w.path) != before {
		t.Fatalf("wrote while a sync was due: %d, %v", n, err)
	}
	if n, err := w.Write(ctx, lines(`{"f":6}`, `{"g":7}`)); n != 2 || err != nil {
		t.Fatal(n, err)
	}
	if got := read(t, w.path); strings.Count(got, `{"f":6}`) != 1 || strings.Count(got, `{"g":7}`) != 1 {
		t.Fatalf("file holds %q", got)
	}
	sizes.check()
}

// A folder sync that fails holds the lines back until it works.
func TestFileFolderSync(t *testing.T) {
	dir := t.TempDir()
	fail := true
	var synced []string
	dirSync := func(d string) error {
		if fail {
			return syscall.EIO
		}
		synced = append(synced, d)
		return nil
	}
	if _, err := tryOpen(dir, FileOptions{}, dirSync); err == nil {
		t.Fatal("opened although the new folder's name could not be synced")
	}
	// the folder exists now and isn't new to the next writer: remove it so
	// the file is new
	if err := os.RemoveAll(filepath.Join(dir, "wazuh")); err != nil {
		t.Fatal(err)
	}
	fail = false
	w, err := tryOpen(dir, FileOptions{}, dirSync)
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	// the file is new: its name is synced before a line counts
	fail = true
	if n, err := w.Write(context.Background(), lines(`{"a":1}`)); n != 0 || !errors.Is(err, syscall.EIO) {
		t.Fatalf("with a failing folder sync: %d, %v", n, err)
	}
	fail = false
	if n, err := w.Write(context.Background(), lines(`{"a":1}`)); n != 1 || err != nil {
		t.Fatalf("after: %d, %v", n, err)
	}
	if strings.Count(read(t, w.path), `{"a":1}`) != 1 {
		t.Fatalf("file holds %q", read(t, w.path))
	}
	if len(synced) == 0 || synced[len(synced)-1] != filepath.Dir(w.path) {
		t.Fatalf("synced %v", synced)
	}
}

func TestFileDeletedOrReplaced(t *testing.T) {
	w := openTest(t, FileOptions{})
	ctx := context.Background()
	if _, err := w.Write(ctx, lines(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(w.path); err != nil {
		t.Fatal(err)
	}
	if n, err := w.Write(ctx, lines(`{"b":2}`)); n != 1 || err != nil {
		t.Fatalf("after deletion: %d, %v", n, err)
	}
	if got := read(t, w.path); got != "{\"b\":2}\n" {
		t.Fatalf("file holds %q", got)
	}
	if fi, _ := os.Stat(w.path); fi.Mode().Perm() != FileMode {
		t.Fatalf("new file has mode %v", fi.Mode().Perm())
	}
	// someone puts another file there, ending in half a line
	other := filepath.Join(w.dir, "other")
	if err := os.WriteFile(other, []byte("{\"x\":0}\n{\"half"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(other, w.path); err != nil {
		t.Fatal(err)
	}
	if n, err := w.Write(ctx, lines(`{"c":3}`)); n != 1 || err != nil {
		t.Fatalf("after replacement: %d, %v", n, err)
	}
	if got := read(t, w.path); got != "{\"x\":0}\n{\"half\n{\"c\":3}\n" {
		t.Fatalf("file holds %q", got)
	}
	// the folder is gone
	if err := os.RemoveAll(filepath.Dir(w.path)); err != nil {
		t.Fatal(err)
	}
	if n, err := w.Write(ctx, lines(`{"d":4}`)); n != 1 || err != nil {
		t.Fatalf("after the folder went: %d, %v", n, err)
	}
}

// After a crash: half a line at the end is ended, not cut away, and the
// lines of the batch that reached the file before are not written again.
func TestFileAfterACrash(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wazuh", FileName)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{\"a\":1}\n{\"b\":"), 0o640); err != nil {
		t.Fatal(err)
	}
	w := openIn(t, dir, FileOptions{})
	if fi, _ := os.Stat(path); fi.Size() != int64(len("{\"a\":1}\n{\"b\":")) {
		t.Fatal("opening changed the file")
	}
	if _, err := w.Write(context.Background(), lines(`{"b":2}`)); err != nil {
		t.Fatal(err)
	}
	if got := read(t, path); got != "{\"a\":1}\n{\"b\":\n{\"b\":2}\n" {
		t.Fatalf("file holds %q", got)
	}
	_ = w.Close()

	// the process stopped after writing b and c but before they counted
	w = openIn(t, dir, FileOptions{})
	if n, err := w.Write(context.Background(), lines(`{"b":2}`, `{"c":3}`)); n != 2 || err != nil {
		t.Fatalf("%d, %v", n, err)
	}
	if got := read(t, path); got != "{\"a\":1}\n{\"b\":\n{\"b\":2}\n{\"c\":3}\n" {
		t.Fatalf("file holds %q", got)
	}
}

func TestFileOneWriterPerPath(t *testing.T) {
	dir := t.TempDir()
	w, err := OpenFile(dir, FileOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFile(dir+"/.", FileOptions{}); !errors.Is(err, ErrInUse) {
		t.Fatalf("second writer: %v", err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(context.Background(), lines("{}")); err == nil {
		t.Fatal("a closed writer wrote")
	}
	// another process holding the file's lock
	f, err := os.OpenFile(w.path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFile(dir, FileOptions{}); !errors.Is(err, ErrInUse) {
		t.Fatalf("with another process's lock: %v", err)
	}
	_ = f.Close()
	w2, err := OpenFile(dir, FileOptions{})
	if err != nil {
		t.Fatalf("after the lock went: %v", err)
	}
	_ = w2.Close()
}

// Lines go out at the rate; a burst goes at once; a context that ended
// writes nothing.
func TestFilePacing(t *testing.T) {
	w := openTest(t, FileOptions{Rate: 10, Burst: 5})
	ctx := context.Background()
	many := func(n int) [][]byte {
		var b [][]byte
		for i := 0; i < n; i++ {
			b = append(b, []byte(fmt.Sprintf(`{"i":%d}`, i)))
		}
		return b
	}
	if _, err := w.Write(ctx, many(5)); err != nil || w.clock.slept != 0 {
		t.Fatalf("burst waited %v: %v", w.clock.slept, err)
	}
	if n, err := w.Write(ctx, many(12)); n != 12 || err != nil {
		t.Fatalf("%d, %v", n, err)
	}
	// 12 more lines at 10 a second, none left of the burst
	if s := w.clock.slept; s < 1150*time.Millisecond || s > 1250*time.Millisecond {
		t.Fatalf("waited %v for 12 lines at 10 a second", s)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	w.clock.add(time.Hour) // tokens enough: the context alone stops it
	if n, err := w.Write(canceled, many(3)); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %d, %v", n, err)
	}
	if strings.Count(read(t, w.path), "\n") != 17 {
		t.Fatal("wrong number of lines")
	}
}

// Writers on several goroutines never mix their lines.
func TestFileConcurrentWrites(t *testing.T) {
	w := openTest(t, FileOptions{MaxBytes: 4000, MinAge: time.Nanosecond, Keep: 50, Rate: 1e9, Burst: 1000})
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				a := []byte(fmt.Sprintf(`{"g":%d,"i":%d,"n":0,"pad":"%s"}`, g, i, strings.Repeat("x", 40)))
				b := []byte(fmt.Sprintf(`{"g":%d,"i":%d,"n":1,"pad":"%s"}`, g, i, strings.Repeat("x", 40)))
				if _, err := w.Write(context.Background(), [][]byte{a, b}); err != nil {
					t.Error(err)
					return
				}
				w.clock.add(time.Millisecond)
			}
		}(g)
	}
	wg.Wait()
	matches, _ := filepath.Glob(w.path + "*")
	total := 0
	for _, m := range matches {
		for _, l := range bytes.Split(bytes.TrimSuffix([]byte(read(t, m)), []byte("\n")), []byte("\n")) {
			if !bytes.HasPrefix(l, []byte(`{"g":`)) || !bytes.HasSuffix(l, []byte(`"}`)) || bytes.Count(l, []byte("{")) != 1 {
				t.Fatalf("%s: mixed line %q", m, l)
			}
			total++
		}
	}
	if total != 800 {
		t.Fatalf("%d lines, want 800", total)
	}
}
