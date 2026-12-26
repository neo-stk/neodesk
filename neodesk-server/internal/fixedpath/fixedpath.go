// Package fixedpath tells whether the server may use a file or folder it
// knows by a fixed name, without a setting that names it.
//
// On Linux such places are root's. On Windows one counts only when it
// belongs to administrators, the system, the server's service or the
// account of this process and nobody else may change it or what leads to
// it. What lies in the folder of this program counts like the program, and
// a path relative to the working folder that stays in it like any file
// there. A path without a drive is a Linux one and names nothing on Windows.
//
// Ask about the file that is used. A folder that may be used says nothing
// about the files that are in it already.
package fixedpath

import (
	"log"
	"os"
	"path/filepath"
	"runtime"
	"sync"
)

var named sync.Map

// executable is os.Executable. Tests replace it.
var executable = os.Executable

// Usable reports whether path is there and may be used. One that may not
// is named in the log, once, with the reason and the setting that would
// name it. Off Windows every path may be used.
func Usable(path, setting string) bool {
	if runtime.GOOS != "windows" {
		return true
	}
	err := look(path)
	if err != nil && !os.IsNotExist(err) {
		say(path, "%s is not used: %v. If it is yours, name it in %s, or let only administrators and the server change it", path, err, setting)
	}
	return err == nil
}

// WarnDefault names a file or folder in the log that is used although
// others may change it.
func WarnDefault(path, setting string) {
	if runtime.GOOS != "windows" {
		return
	}
	if err := look(path); err != nil && !os.IsNotExist(err) {
		say(path, "WARN: %s is used, but %v. Let only administrators and the server change it, or move it and name the new place in %s", path, err, setting)
	}
}

func say(path, format string, args ...any) {
	if _, before := named.LoadOrStore(path, true); !before {
		log.Printf(format, args...)
	}
}

// look is nil for a path that may be used, os.ErrNotExist for one that is
// not there or has no drive, else the reason against it.
func look(path string) error {
	if path == "" || filepath.VolumeName(path) == "" && os.IsPathSeparator(path[0]) {
		return os.ErrNotExist
	}
	if _, err := os.Lstat(path); err != nil || filepath.IsLocal(path) {
		return err
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if exe, err := executable(); err == nil && within(filepath.Dir(exe), path) {
		return nil
	}
	return check(path, filepath.VolumeName(path)+`\`, trusted())
}

// within reports whether path is folder or lies in it. A drive as a whole
// is nobody's own folder.
func within(folder, path string) bool {
	if folder == "" || folder == "." || filepath.Dir(folder) == folder {
		return false
	}
	rel, err := filepath.Rel(folder, path)
	return err == nil && filepath.IsLocal(rel)
}
