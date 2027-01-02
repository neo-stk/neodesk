package store

import (
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/logging"
)

// On SQLite the console writes through one connection, and the file has
// one writer at a time: while a statement or transaction holds it, every
// other write of the console waits (saved sessions give up after ten
// seconds), and the signal and API servers' own connection finds the file
// locked after five. A hold longer than holdWarnAfter is logged with the
// code that started it, once when it passes the limit and once when it
// ends.
var holdWarnAfter = 5 * time.Second

// storePackage prefixes the functions of this package in a stack.
const storePackage = "github.com/neo-stk/neodesk/neodesk-server/console/store."

// watchHold starts watching a hold of the write connection; the function
// it returns ends it. what names the kind of hold (a transaction, a
// statement).
func (d *DB) watchHold(what string) func() {
	if d.dialect != SQLite {
		return func() {}
	}
	var pcs [16]uintptr
	n := runtime.Callers(2, pcs[:])
	start := time.Now()
	timer := time.AfterFunc(holdWarnAfter, func() {
		logging.Logf(logComponent, "WARN: %s from %s has held the write connection for %s; the console's other writes wait",
			what, holdCaller(pcs[:n]), holdWarnAfter)
	})
	return func() {
		if !timer.Stop() {
			logging.Logf(logComponent, "WARN: %s from %s held the write connection for %s",
				what, holdCaller(pcs[:n]), time.Since(start).Round(time.Millisecond))
		}
	}
}

// holdCaller names the first function outside this package in pcs, with
// its file and line.
func holdCaller(pcs []uintptr) string {
	frames := runtime.CallersFrames(pcs)
	for {
		f, more := frames.Next()
		if !strings.HasPrefix(f.Function, storePackage) || strings.HasSuffix(f.File, "_test.go") {
			return shortFunction(f.Function) + " (" + shortFile(f.File) + ":" + strconv.Itoa(f.Line) + ")"
		}
		if !more {
			return "an unknown caller"
		}
	}
}

// shortFunction drops the module path: console/routes/devices.(*Store).Save.
func shortFunction(name string) string {
	return strings.TrimPrefix(name, "github.com/neo-stk/neodesk/neodesk-server/")
}

// shortFile keeps the folder and the name of a source file.
func shortFile(path string) string {
	if i := strings.LastIndexByte(path, '/'); i > 0 {
		if j := strings.LastIndexByte(path[:i], '/'); j >= 0 {
			return path[j+1:]
		}
	}
	return path
}
