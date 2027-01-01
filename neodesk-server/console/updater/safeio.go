package updater

import (
	"encoding/json"
	"errors"
	"io"
)

const maxControlJSONBytes = 64 << 10

// readRegularJSON reads and decodes name in dir without following symlinks.
func readRegularJSON(dir, name string, limit int64, v any) error {
	file, err := openRegular(dir, name)
	if err != nil {
		return err
	}
	defer file.Close()
	return decodeLimitedJSON(file, limit, v)
}

func decodeLimitedJSON(r io.Reader, limit int64, v any) error {
	raw, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return err
	}
	if int64(len(raw)) > limit {
		return errors.New("JSON file exceeds maximum size")
	}
	return json.Unmarshal(raw, v)
}
