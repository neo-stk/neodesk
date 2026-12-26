package registrations

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// keptPrefix and a device's id are the settings row that keeps the Fields
// of an approval until the server knows the device.
const keptPrefix = "registration_fields_"

// Fields are the name and the tags an approval gives a device.
type Fields struct {
	DisplayName string   `json:"display_name,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	// Replace says the approver confirmed a device the server had, whose
	// name and tags give way. A new device keeps what it got meanwhile.
	Replace bool `json:"replace,omitempty"`
}

// Kept are the Fields of an approved device the server did not know then.
type Kept struct {
	DeviceID string
	Fields   Fields
	stored   string
}

// KeepFields stores the fields for the device until DropKept or
// ForgetFields.
func (s *Service) KeepFields(ctx context.Context, deviceID string, f Fields) error {
	value, err := json.Marshal(f)
	if err != nil {
		return err
	}
	now := store.NowSQL(s.db.Dialect())
	if _, err := s.db.Exec(ctx, `INSERT INTO settings (key, value, updated_at) VALUES (?, ?, `+now+`)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = `+now, keptPrefix+deviceID, string(value)); err != nil {
		return fmt.Errorf("keep the name and tags of device %q: %w", deviceID, err)
	}
	return nil
}

// KeptFields lists what KeepFields stored for devices the server has now.
func (s *Service) KeptFields(ctx context.Context) ([]Kept, error) {
	rows, err := s.db.Query(ctx, `SELECT s.key, s.value FROM settings s
		JOIN peers p ON p.id = substr(s.key, `+strconv.Itoa(len(keptPrefix)+1)+`)
		WHERE s.key LIKE 'registration\_fields\_%' ESCAPE '\' AND NOT COALESCE(p.soft_deleted, `+s.db.Pick("0", "FALSE")+`)
		ORDER BY s.key`)
	if err != nil {
		return nil, fmt.Errorf("read the kept names and tags: %w", err)
	}
	defer rows.Close()
	var out []Kept
	for rows.Next() {
		var key string
		var k Kept
		if err := rows.Scan(&key, &k.stored); err != nil {
			return nil, fmt.Errorf("read the kept names and tags: %w", err)
		}
		if json.Unmarshal([]byte(k.stored), &k.Fields) != nil {
			continue
		}
		k.DeviceID = strings.TrimPrefix(key, keptPrefix)
		out = append(out, k)
	}
	return out, rows.Err()
}

// DropKept deletes k, unless another approval stored other fields since.
func (s *Service) DropKept(ctx context.Context, k Kept) error {
	_, err := s.db.Exec(ctx, `DELETE FROM settings WHERE key = ? AND value = ?`, keptPrefix+k.DeviceID, k.stored)
	return err
}

// ForgetFields deletes what is kept for the device.
func (s *Service) ForgetFields(ctx context.Context, deviceID string) error {
	_, err := s.db.Exec(ctx, `DELETE FROM settings WHERE key = ?`, keptPrefix+deviceID)
	return err
}
