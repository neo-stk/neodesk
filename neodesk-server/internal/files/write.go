package files

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// Replace writes data to a new file beside path and renames it over path: a
// reader sees the old file or the whole new one, and a write that fails leaves
// the old one. The file has the given mode, whatever the umask is and whatever
// mode the old one had. Until all is written only its owner can read it.
func Replace(path string, data []byte, mode fs.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	// CreateTemp made it 0600. Another mode can only be refused by a file
	// system without modes, where every file has the one of the mount.
	_ = f.Chmod(mode)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(f.Name(), path)
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return err
}

// Copy copies the content of the file from into the file to. how is os.O_EXCL
// when to must not be there yet and os.O_TRUNC when it may be written over;
// mode counts, less the umask, for a file Copy makes. A copy that fails leaves
// what it had written.
func Copy(from, to string, how int, mode fs.FileMode) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|how, mode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	return err
}
