//go:build unix

package encode

import (
	"errors"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// prepareDir makes the folder when it is missing and checks it: a real
// folder, not a link, of this user, written by nobody else. A folder of
// this user with other modes gets FolderMode. It reports whether it made
// the folder.
func prepareDir(dir string, group *int) (bool, error) {
	created := false
	if err := os.Mkdir(dir, FolderMode); err == nil {
		created = true
	} else if !errors.Is(err, os.ErrExist) {
		return false, err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return false, err
	}
	if !fi.IsDir() {
		return false, fmt.Errorf("%s is not a folder (a link or a file is in its place)", dir)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return false, fmt.Errorf("%s: can't read its owner", dir)
	}
	if int(st.Uid) != os.Geteuid() {
		return false, fmt.Errorf("%s belongs to another user (%d): NeoDesk writes the Wazuh event file only in a folder of its own", dir, st.Uid)
	}
	if fi.Mode().Perm() != FolderMode {
		if err := os.Chmod(dir, FolderMode); err != nil {
			return false, err
		}
	}
	if group != nil && int(st.Gid) != *group {
		if err := os.Lchown(dir, -1, *group); err != nil {
			return false, fmt.Errorf("group of %s: %w", dir, err)
		}
	}
	return created, nil
}

// openInDir opens name in the checked folder dir for appending, making it
// when it is missing, without following a link: through a handle on the
// folder, so the folder can't be swapped between the check and the open.
// Only a regular file of this user is taken. made reports a new file.
// (unix.Openat, not syscall.Openat: the syscall package has it on Linux
// only, and the server builds for macOS and FreeBSD too.)
func openInDir(dir, name string) (f *os.File, made bool, err error) {
	dfd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, false, fmt.Errorf("opening %s: %w", dir, err)
	}
	defer syscall.Close(dfd)
	const flags = syscall.O_RDWR | syscall.O_APPEND | syscall.O_NOFOLLOW | syscall.O_CLOEXEC | syscall.O_NONBLOCK
	fd, err := unix.Openat(dfd, name, flags, 0)
	if errors.Is(err, syscall.ENOENT) {
		fd, err = unix.Openat(dfd, name, flags|syscall.O_CREAT|syscall.O_EXCL, uint32(FileMode))
		made = err == nil
	}
	path := dir + string(os.PathSeparator) + name
	if errors.Is(err, syscall.ELOOP) {
		return nil, false, fmt.Errorf("%s is a link: NeoDesk writes only a file of its own there", path)
	}
	if err != nil {
		return nil, false, fmt.Errorf("opening %s: %w", path, err)
	}
	var st syscall.Stat_t
	if err := syscall.Fstat(fd, &st); err != nil {
		syscall.Close(fd)
		return nil, false, err
	}
	switch {
	case st.Mode&syscall.S_IFMT != syscall.S_IFREG:
		syscall.Close(fd)
		return nil, false, fmt.Errorf("%s is not a regular file", path)
	case int(st.Uid) != os.Geteuid():
		syscall.Close(fd)
		return nil, false, fmt.Errorf("%s belongs to another user (%d)", path, st.Uid)
	}
	return os.NewFile(uintptr(fd), path), made, nil
}

// lockFile takes the file's advisory lock, so a second NeoDesk process
// on the same file gets ErrInUse instead of mixing its lines in. On a
// file system without such locks the writer goes on without one; the
// lease of the wiring is then the only guard.
func lockFile(f *os.File) error {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, syscall.EWOULDBLOCK):
		return ErrInUse
	case errors.Is(err, syscall.ENOLCK), errors.Is(err, syscall.EOPNOTSUPP), errors.Is(err, syscall.ENOTSUP):
		return nil
	}
	return err
}
