// Package keyfile reads or makes a file that holds one random 32-byte key in
// hex, the keys that never go into the database.
package keyfile

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Size is the key's length in bytes.
const Size = 32

// emptyWait is how long an empty file may take to get its key. A version
// before this one creates the file first and writes the key into it then.
var emptyWait = time.Second

// Load reads the key at path, or makes the file with a new key when there is
// none. The file appears with the key in it or not at all, also when the
// power goes in between, and of several processes that make it at once all
// get the same key. An empty file, which a power cut could leave before,
// gets a key too; a file with anything else in it is an error.
func Load(path string) ([]byte, error) {
	text, err := readFilled(path, emptyWait)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		err = create(path)
	case err == nil && empty(text):
		err = fill(path)
	}
	if err != nil {
		return nil, err
	}
	// What is there now, which may be another process's
	text, err = os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	key, err := hex.DecodeString(strings.TrimSpace(string(text)))
	if err != nil || len(key) != Size {
		return nil, fmt.Errorf("%s does not hold a %d-byte key in hex", path, Size)
	}
	return key, nil
}

func empty(text []byte) bool { return strings.TrimSpace(string(text)) == "" }

// readFilled reads path, and an empty file again for as long as wait.
func readFilled(path string, wait time.Duration) ([]byte, error) {
	text, err := os.ReadFile(path)
	for until := time.Now().Add(wait); err == nil && empty(text) && time.Now().Before(until); {
		time.Sleep(wait / 20)
		text, err = os.ReadFile(path)
	}
	return text, err
}

// create gives a new key the name path, unless the name is taken by then.
func create(path string) error {
	file, err := write(path)
	if err != nil {
		return err
	}
	defer os.Remove(file)
	// A link refuses a name that is taken, a rename would replace it
	if err = os.Link(file, path); err != nil && !errors.Is(err, fs.ErrExist) {
		// A file system without links
		if _, statErr := os.Stat(path); statErr == nil {
			return nil
		}
		err = os.Rename(file, path)
	}
	if errors.Is(err, fs.ErrExist) {
		err = nil
	}
	syncDir(filepath.Dir(path))
	return err
}

// fill puts a new key in the place of an empty file. Only the process that
// got the name <path>.next may replace the file, after it saw once more that
// it is empty, so two never use different keys. When that process stopped in
// between, its key is there under that name, and the others put it in place.
func fill(path string) error {
	file, err := write(path)
	if err != nil {
		return err
	}
	defer os.Remove(file)
	next := path + ".next"
	switch err := os.Link(file, next); {
	case err == nil:
	case errors.Is(err, fs.ErrExist):
		if text, err := readFilled(path, 5*emptyWait); err != nil || !empty(text) {
			return err
		}
	default:
		// A file system without links
		next = file
	}
	var renameErr error
	for range 20 {
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if !empty(text) {
			_ = os.Remove(next)
			return nil
		}
		if renameErr = os.Rename(next, path); renameErr == nil {
			syncDir(filepath.Dir(path))
			return nil
		}
		// Another process was first, or on Windows one reads the file
		time.Sleep(emptyWait / 20)
	}
	return renameErr
}

// write puts a new key into a file of its own next to path.
func write(path string) (name string, err error) {
	key := make([]byte, Size)
	if _, err := rand.Read(key); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".new-*") // mode 0600
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(hex.EncodeToString(key) + "\n")
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
	return f.Name(), err
}

// syncDir makes the new name last a power cut. Windows can't sync a folder.
func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}
