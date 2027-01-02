//go:build !unix

package updater

import (
	"fmt"
	"os"
	"path/filepath"
)

func openRegular(dir, name string) (*os.File, error) {
	full := filepath.Join(dir, name)
	info, err := os.Lstat(full)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file", name)
	}
	return os.Open(full)
}

func takeRegularJSON(dir, name string, limit int64, v any) error {
	file, err := openRegular(dir, name)
	if err != nil {
		return err
	}
	defer file.Close()
	_ = os.Remove(filepath.Join(dir, name))
	return decodeLimitedJSON(file, limit, v)
}
