package recordings

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ErrNoObject is an object the storage doesn't have.
var ErrNoObject = errors.New("recordings: not on the storage")

// Storage keeps the pieces of the recordings as objects with names like
// "<recording id>/p/000000000001024". A folder on the server and an
// S3-compatible bucket both do.
type Storage interface {
	// Kind is "folder" or "s3".
	Kind() string
	Put(ctx context.Context, name string, data []byte) error
	// Get answers ErrNoObject for a name the storage doesn't have.
	Get(ctx context.Context, name string) ([]byte, error)
	// DeleteAll removes every object of a recording; none is no error.
	DeleteAll(ctx context.Context, recordingID string) error
	// Check writes, reads and removes a probe object.
	Check(ctx context.Context) error
}

// validName is a name the service makes: the recording's ID (hex), a
// slash, then letters, digits, slashes and dashes, never "..".
func validName(name string) bool {
	if name == "" || strings.Contains(name, "..") || strings.HasPrefix(name, "/") {
		return false
	}
	for _, r := range name {
		ok := r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '/' || r == '-' || r == '.'
		if !ok {
			return false
		}
	}
	return true
}

func validID(id string) bool {
	return len(id) >= 8 && len(id) <= 64 && strings.Trim(id, "0123456789abcdef") == ""
}

// Folder keeps the recordings in a folder on the server: one folder per
// recording, one file per piece.
type Folder struct {
	Root string
}

// Kind is "folder".
func (f *Folder) Kind() string { return "folder" }

func (f *Folder) path(name string) (string, error) {
	if !validName(name) {
		return "", fmt.Errorf("recordings: bad object name %q", name)
	}
	return filepath.Join(f.Root, filepath.FromSlash(name)), nil
}

// Put writes the object through a temporary file, so a reader never sees
// half of it.
func (f *Folder) Put(_ context.Context, name string, data []byte) error {
	p, err := f.path(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp := p + ".tmp-" + randomHex(4)
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// Get reads the object.
func (f *Folder) Get(_ context.Context, name string) ([]byte, error) {
	p, err := f.path(name)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNoObject
	}
	return data, err
}

// DeleteAll removes the recording's folder.
func (f *Folder) DeleteAll(_ context.Context, recordingID string) error {
	if !validID(recordingID) {
		return fmt.Errorf("recordings: bad recording id %q", recordingID)
	}
	return os.RemoveAll(filepath.Join(f.Root, recordingID))
}

// Check makes the folder when it is missing and writes, reads and removes
// a probe file in it.
func (f *Folder) Check(ctx context.Context) error {
	if f.Root == "" {
		return errors.New("recordings: no folder is set")
	}
	if err := os.MkdirAll(f.Root, 0o700); err != nil {
		return err
	}
	return probe(ctx, f, func(name string) error {
		p, _ := f.path(name)
		return os.Remove(p)
	})
}

// probe writes, reads back and removes one small object.
func probe(ctx context.Context, s Storage, remove func(name string) error) error {
	name := "probe-" + randomHex(8)
	want := []byte("neodesk recordings probe " + name)
	if err := s.Put(ctx, name, want); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	got, err := s.Get(ctx, name)
	if err != nil {
		return fmt.Errorf("read: %w", err)
	}
	if string(got) != string(want) {
		return errors.New("read back other bytes than were written")
	}
	if err := remove(name); err != nil {
		return fmt.Errorf("remove: %w", err)
	}
	return nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
