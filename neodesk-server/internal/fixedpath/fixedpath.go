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
	"errors"
	"fmt"
	"io/fs"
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
// name it, "" for none. Off Windows every path may be used.
func Usable(path, setting string) bool {
	if runtime.GOOS != "windows" {
		return true
	}
	err := look(path)
	if err != nil && !os.IsNotExist(err) {
		way := "let only administrators and the server change it"
		if setting != "" {
			way = "name it in " + setting + ", or " + way
		}
		say(path, "%s is not used: %v. If it is yours, %s", path, err, way)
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

// WarnSecret names a secret file in one of the default folders in the log that
// others may read or change, and what to do about it.
func WarnSecret(path string) {
	dir := defaultOf(path)
	if runtime.GOOS != "windows" || dir == "" {
		return
	}
	if _, err := os.Lstat(path); err != nil {
		return
	}
	err := check(path, filepath.Dir(dir), trusted())
	if err == nil {
		err = lookReaders(path)
	}
	if err != nil {
		say(path, "WARN: %s is used, but %v. Let only administrators and the server open its folder, delete the file and restart the server: it makes a new secret, and everyone signs in again", path, err)
	}
}

// WarnKey names a key file of the server in the log, in whatever folder it
// is, that others may read or change, or whose folder lets them put another
// in its place. The key stays in use: the apps know the server by it.
func WarnKey(path string) {
	if runtime.GOOS != "windows" {
		return
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return
	}
	if _, err := os.Lstat(path); err != nil {
		return
	}
	err = check(path, filepath.Dir(filepath.Dir(path)), trusted())
	if err == nil {
		err = lookReaders(path)
	}
	if err != nil {
		say(path, "WARN: %s holds a key of this server, but %v. Let only administrators and the server open the file and its folder", path, err)
	}
}

// defaults are the folders on Windows the server makes without a setting that
// names them. Tests replace them.
var defaults = []string{`C:\NeoDeskConsole`, `C:\NeoDesk`}

// defaultOf is the default folder that is path or holds it, else "".
func defaultOf(path string) string {
	for _, dir := range defaults {
		if within(dir, filepath.Clean(path)) {
			return dir
		}
	}
	return ""
}

// MakeDefault makes the default folder that is path or holds it when it isn't
// there, for administrators and the server only (package private): below C:\ it
// would take over rights for every account. One that is there stays as it is.
// It does nothing for other paths and off Windows.
//
// The error is fs.ErrPermission only when this account may make no folder
// there, so that no later call makes it either. Windows gives the same error
// for a name that is just being deleted; that is another one here.
func MakeDefault(path string) error {
	if runtime.GOOS != "windows" {
		return nil
	}
	dir := defaultOf(path)
	if dir == "" {
		return nil
	}
	if _, err := os.Lstat(dir); err == nil {
		return nil
	}
	err := makeFolder(dir)
	switch {
	case errors.Is(err, fs.ErrExist):
		return nil
	case errors.Is(err, fs.ErrPermission) && mayMakeIn(filepath.Dir(dir)):
		return fmt.Errorf("%s can't be made now, start the server again: %v", dir, err)
	}
	return err
}

// MkdirAll is os.MkdirAll after MakeDefault.
func MkdirAll(path string, perm fs.FileMode) error {
	if err := MakeDefault(path); err != nil {
		return err
	}
	return os.MkdirAll(path, perm)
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
