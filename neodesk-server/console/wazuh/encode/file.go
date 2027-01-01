package encode

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/files"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/wait"
)

// FileName is the file the Wazuh agent reads, in the folder wazuh of the
// server's data folder.
const FileName = "neodesk.json"

// File mode of the event files and their folder: the owner writes, the
// group (the Wazuh agent's) reads, nobody else gets in.
const (
	FileMode   os.FileMode = 0o640
	FolderMode os.FileMode = 0o750
)

// FileOptions are the limits of a FileWriter; zero values take the
// defaults.
type FileOptions struct {
	// MaxBytes is the size at which the file is rotated: 50 MB.
	MaxBytes int64
	// HardMaxBytes is the size the file never passes: 200 MB. When a file
	// reaches it before it may be rotated, Write returns ErrFull and the
	// events wait in the queue.
	HardMaxBytes int64
	// Keep is how many rotated files stay (neodesk.json.1 is the newest):
	// 5.
	Keep int
	// MinAge is how long after the last rotation the file may be rotated
	// again: 5 minutes. The agent opens the new file only after it read
	// the old one to its end; a second rename before that leaves the file
	// between unread. The time of the last rotation is the time
	// neodesk.json.1 was last written, so it survives a restart.
	MinAge time.Duration
	// Group, when not nil, is the group id the folder and the files get,
	// the Wazuh agent's group. nil leaves the group the process gives
	// them.
	Group *int
	// Rate is how many lines a second the writer writes at most: 200. The
	// agent's logcollector queues 1024 lines per file and drops lines when
	// a file grows by more than that between two reads.
	Rate float64
	// Burst is how many lines may be written at once above the rate: 500.
	Burst int
}

func (o FileOptions) withDefaults() FileOptions {
	if o.MaxBytes <= 0 {
		o.MaxBytes = 50 << 20
	}
	if o.HardMaxBytes <= 0 {
		o.HardMaxBytes = 200 << 20
	}
	if o.HardMaxBytes < o.MaxBytes {
		o.HardMaxBytes = o.MaxBytes
	}
	if o.Keep <= 0 {
		o.Keep = 5
	}
	if o.MinAge <= 0 {
		o.MinAge = 5 * time.Minute
	}
	if o.Rate <= 0 {
		o.Rate = 200
	}
	if o.Burst <= 0 {
		o.Burst = 500
	}
	return o
}

// ErrNotOneLine is the refusal of a line that is empty, holds a line
// break, or is too long for the agent.
var ErrNotOneLine = errors.New("not exactly one line")

// ErrInUse is the refusal of a second writer for a file: another writer
// of this process, or another process holding the file's lock.
var ErrInUse = errors.New("another writer writes the file")

// ErrFull is what Write returns when the file reached
// FileOptions.HardMaxBytes before it may be rotated. The events wait in
// the queue; Write takes them once the file was rotated.
var ErrFull = errors.New("the Wazuh event file is full until it may be rotated")

// LineError names the line of a batch that was refused.
type LineError struct {
	Index int
	Err   error
}

func (e *LineError) Error() string { return "line " + strconv.Itoa(e.Index) + ": " + e.Err.Error() }
func (e *LineError) Unwrap() error { return e.Err }

// file is what the writer needs of an open file; tests put faults in.
type file interface {
	io.Writer
	io.ReaderAt
	Sync() error
	Stat() (os.FileInfo, error)
	Chmod(mode os.FileMode) error
	Chown(uid, gid int) error
	Close() error
}

// FileWriter appends lines to the file the Wazuh agent reads. One writer
// per file; its methods may be called from several goroutines.
type FileWriter struct {
	dataDir, dir, path string
	o                  FileOptions

	mu   sync.Mutex
	f    file
	size int64 // bytes in the file as far as the writer knows
	// rotatedAt is when the file was last rotated, zero for never
	rotatedAt time.Time
	// recheck: the file may hold lines of a write that failed, or end in
	// half a line; the next write looks at its end first
	recheck bool
	// pendingSync and pendingDirSync are syncs that failed or are still
	// due; nothing more is written before they succeed
	pendingSync, pendingDirSync bool
	tokens                      float64
	filled                      time.Time // when tokens was last topped up
	closed                      bool

	// test hooks
	now   func() time.Time
	sleep func(ctx context.Context, d time.Duration) error
	wrap  func(*os.File) file
	sync  func(dir string) error
}

var (
	inUseMu sync.Mutex
	inUse   = map[string]bool{}
)

// OpenFile starts the writer of <dataDir>/wazuh/neodesk.json, making the
// folder and the file when they are missing. It refuses a folder or file
// that isn't this user's to write alone, a link in their place, and a
// file another writer holds.
func OpenFile(dataDir string, o FileOptions) (*FileWriter, error) {
	return openFile(dataDir, o, nil)
}

// openFile is OpenFile with the test hooks of w already set.
func openFile(dataDir string, o FileOptions, set func(w *FileWriter)) (*FileWriter, error) {
	dataDir, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(dataDir, "wazuh")
	path := filepath.Join(dir, FileName)
	inUseMu.Lock()
	defer inUseMu.Unlock()
	if inUse[path] {
		return nil, fmt.Errorf("%s: %w", path, ErrInUse)
	}
	w := &FileWriter{dataDir: dataDir, dir: dir, path: path, o: o.withDefaults(), now: time.Now, sleep: wait.Sleep,
		wrap: func(f *os.File) file { return f }, sync: files.SyncDir}
	if set != nil {
		set(w)
	}
	w.tokens = float64(w.o.Burst)
	w.filled = w.now()
	if err := w.open(); err != nil {
		return nil, err
	}
	inUse[path] = true
	return w, nil
}

// open opens the file at the path in the checked folder, making both
// when they are missing, with the modes and the group, and takes the
// file's lock. The next write looks at the file's end first.
func (w *FileWriter) open() error {
	created, err := prepareDir(w.dir, w.o.Group)
	if err != nil {
		return err
	}
	if created {
		// the folder's name in the data folder
		if err := w.sync(w.dataDir); err != nil {
			return fmt.Errorf("syncing %s: %w", w.dataDir, err)
		}
	}
	of, made, err := openInDir(w.dir, FileName)
	if err != nil {
		return err
	}
	if err := lockFile(of); err != nil {
		_ = of.Close()
		return fmt.Errorf("%s: %w", w.path, err)
	}
	f := w.wrap(of)
	fail := func(err error) error {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(FileMode); err != nil {
		return fail(err)
	}
	if w.o.Group != nil {
		if err := f.Chown(-1, *w.o.Group); err != nil {
			return fail(fmt.Errorf("group of %s: %w", w.path, err))
		}
	}
	fi, err := f.Stat()
	if err != nil {
		return fail(err)
	}
	w.rotatedAt = time.Time{}
	if old, err := os.Lstat(w.path + ".1"); err == nil {
		// nothing writes a rotated file: it was last written when it was
		// rotated
		w.rotatedAt = old.ModTime()
	}
	w.f, w.size, w.recheck = f, fi.Size(), true
	w.pendingDirSync = w.pendingDirSync || made || created
	return nil
}

// current makes sure the writer writes to the file that is at the path
// now: one that was deleted or replaced is let go and the path opened
// again.
func (w *FileWriter) current() error {
	if w.f == nil {
		return w.open()
	}
	held, herr := w.f.Stat()
	at, aerr := os.Lstat(w.path)
	if herr != nil || aerr != nil || !os.SameFile(held, at) {
		_ = w.f.Close()
		w.f = nil
		return w.open()
	}
	if held.Size() != w.size {
		w.recheck = true
	}
	return nil
}

// Write appends the lines, each with a line break, and returns how many
// of them are on disk: written and synced, in order. An error says why
// the rest isn't; OutcomeOf sorts it. A line that is empty, holds a line
// break or is catalogue.MaxLine bytes or longer is refused with a
// *LineError (ErrNotOneLine), after the lines before it. Write waits
// while the lines would go out faster than the options' rate, and stops
// when ctx ends.
//
// A batch that is tried again after a failure doesn't double the lines
// that reached the file: the lines at the file's end that equal the
// batch's first ones are counted as written.
func (w *FileWriter) Write(ctx context.Context, lines [][]byte) (int, error) {
	bad := -1
	for i, l := range lines {
		if len(l) == 0 || len(l) >= catalogue.MaxLine || bytes.ContainsAny(l, "\r\n") {
			bad = i
			break
		}
	}
	good := lines
	if bad >= 0 {
		good = lines[:bad]
	}
	done := 0
	for done < len(good) {
		n := min(len(good)-done, w.o.Burst)
		if err := w.take(ctx, n); err != nil {
			return done, err
		}
		k, err := w.write(ctx, good[done:done+n])
		done += k
		if err != nil {
			return done, err
		}
	}
	if bad >= 0 {
		return done, &LineError{Index: bad, Err: ErrNotOneLine}
	}
	return done, nil
}

// take waits until n lines may go out at the rate.
func (w *FileWriter) take(ctx context.Context, n int) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		w.mu.Lock()
		now := w.now()
		w.tokens = min(float64(w.o.Burst), w.tokens+now.Sub(w.filled).Seconds()*w.o.Rate)
		w.filled = now
		if w.tokens >= float64(n) {
			w.tokens -= float64(n)
			w.mu.Unlock()
			return nil
		}
		wait := time.Duration((float64(n) - w.tokens) / w.o.Rate * float64(time.Second))
		w.mu.Unlock()
		if err := w.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// write appends lines, rotating the file between two lines when it
// would pass MaxBytes and may be rotated.
func (w *FileWriter) write(ctx context.Context, lines [][]byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, errors.New("the Wazuh event file is closed")
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if err := w.current(); err != nil {
		return 0, err
	}
	if err := w.settle(); err != nil {
		return 0, err
	}
	done := 0
	var prefix []byte
	if w.recheck {
		skip, half, err := w.alreadyWritten(lines)
		if err != nil {
			return 0, err
		}
		if skip > 0 {
			// they reached the file before a sync failed or the process
			// stopped: sync them and count them
			w.pendingSync = true
			if err := w.settle(); err != nil {
				return 0, err
			}
			done, lines = skip, lines[skip:]
		}
		if half {
			// end the half line of a failed write; it reaches no rule
			prefix = []byte{'\n'}
		}
		w.recheck = false
	}
	buf := prefix
	pending := 0
	for _, l := range lines {
		grow := int64(len(buf) + len(l) + 1)
		if w.size+int64(len(buf)) > 0 && w.size+grow > w.o.MaxBytes && w.mayRotate() {
			if err := w.flush(buf); err != nil {
				return done, err
			}
			done += pending
			buf, pending = buf[:0], 0
			if err := w.rotate(); err != nil {
				return done, err
			}
			grow = int64(len(l) + 1)
		}
		if w.size+grow > w.o.HardMaxBytes && !w.mayRotate() {
			if err := w.flush(buf); err != nil {
				return done, err
			}
			return done + pending, ErrFull
		}
		buf = append(append(buf, l...), '\n')
		pending++
	}
	if err := w.flush(buf); err != nil {
		return done, err
	}
	return done + pending, nil
}

func (w *FileWriter) mayRotate() bool {
	return w.rotatedAt.IsZero() || w.now().Sub(w.rotatedAt) >= w.o.MinAge
}

// settle runs the syncs that are due: the file's, then the folder's.
func (w *FileWriter) settle() error {
	if w.pendingSync {
		if err := w.f.Sync(); err != nil {
			return fmt.Errorf("syncing %s: %w", w.path, err)
		}
		w.pendingSync = false
	}
	if w.pendingDirSync {
		if err := w.sync(w.dir); err != nil {
			return fmt.Errorf("syncing %s: %w", w.dir, err)
		}
		w.pendingDirSync = false
	}
	return nil
}

// alreadyWritten looks at the end of the file: how many of lines, from
// the first, are its last whole lines (written by a try that failed
// later), and whether it ends in half a line. Every line carries its
// event's id, so equal bytes are the same event.
func (w *FileWriter) alreadyWritten(lines [][]byte) (int, bool, error) {
	fi, err := w.f.Stat()
	if err != nil {
		return 0, false, err
	}
	w.size = fi.Size()
	if w.size == 0 {
		return 0, false, nil
	}
	want := int64(catalogue.MaxLine + 1)
	for _, l := range lines {
		want += int64(len(l) + 1)
	}
	start := max(w.size-want, 0)
	tail := make([]byte, w.size-start)
	if _, err := w.f.ReadAt(tail, start); err != nil && !errors.Is(err, io.EOF) {
		return 0, false, err
	}
	half := tail[len(tail)-1] != '\n'
	if i := bytes.LastIndexByte(tail, '\n'); i >= 0 {
		tail = tail[:i]
	} else {
		return 0, half, nil
	}
	var whole [][]byte
	if start > 0 {
		// the first piece may be the end of an older line
		if i := bytes.IndexByte(tail, '\n'); i >= 0 {
			tail = tail[i+1:]
		} else {
			tail = nil
		}
	}
	if len(tail) > 0 || start == 0 {
		whole = bytes.Split(tail, []byte{'\n'})
	}
	for k := min(len(whole), len(lines)); k > 0; k-- {
		match := true
		for i := 0; i < k; i++ {
			if !bytes.Equal(whole[len(whole)-k+i], lines[i]) {
				match = false
				break
			}
		}
		if match {
			return k, half, nil
		}
	}
	return 0, half, nil
}

// flush appends buf and syncs it, and the folder when that is due. The
// file is never cut back: Wazuh's logcollector reads a file that shrank
// again from its start. After a failure the next write looks at the
// file's end first.
func (w *FileWriter) flush(buf []byte) error {
	if len(buf) == 0 {
		return nil
	}
	n, err := w.f.Write(buf)
	w.size += int64(n)
	if err == nil && n < len(buf) {
		err = io.ErrShortWrite
	}
	if n > 0 {
		w.pendingSync = true
	}
	if err != nil {
		w.recheck = true
		return fmt.Errorf("writing %s: %w", w.path, err)
	}
	if err := w.settle(); err != nil {
		w.recheck = true
		return err
	}
	return nil
}

// rotate renames the file to neodesk.json.1 and the older ones one
// number up, which drops the one past Keep, and opens a new file. The
// agent reads the renamed file to its end and then the new one from its
// start.
func (w *FileWriter) rotate() error {
	_ = w.f.Close()
	w.f = nil
	old := func(i int) string { return w.path + "." + strconv.Itoa(i) }
	// a rename replaces the file at its new name, so the oldest goes
	for i := w.o.Keep - 1; i >= 1; i-- {
		if err := os.Rename(old(i), old(i+1)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := os.Rename(w.path, old(1)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	w.pendingDirSync = true
	if err := w.open(); err != nil {
		return err
	}
	w.rotatedAt = w.now()
	return w.settle()
}

// Close syncs and closes the file and lets another writer open it.
func (w *FileWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	inUseMu.Lock()
	delete(inUse, w.path)
	inUseMu.Unlock()
	if w.f == nil {
		return nil
	}
	err := w.f.Sync()
	if cerr := w.f.Close(); err == nil {
		err = cerr
	}
	w.f = nil
	return err
}
