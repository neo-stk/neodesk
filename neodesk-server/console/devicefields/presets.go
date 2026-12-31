package devicefields

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Presets of enrollment tokens (table device_field_presets). A token can
// preset values: every computer that joins with it gets them, for the
// fields that have no value on it yet, so a computer that joins again
// keeps what was set by hand since. A field of an organization is preset
// only on a token of that organization. The rows go with their field; a
// token's rows stay when it is revoked and do nothing after.

// Preset is one value a token presets: the field and the stored value.
type Preset struct {
	Field  *Field
	Stored string
}

// TokenPresets reads the presets of a token, with their fields, in the
// fields' order.
func (s *Service) TokenPresets(ctx context.Context, tokenID int64) ([]Preset, error) {
	all, err := s.Fields(ctx)
	if err != nil {
		return nil, err
	}
	SortFields(all)
	rows, err := s.db.Query(ctx, `SELECT field_id, value FROM device_field_presets WHERE token_id = ?`, tokenID)
	if err != nil {
		return nil, fmt.Errorf("device fields: read presets of token %d: %w", tokenID, err)
	}
	defer rows.Close()
	byField := map[int64]string{}
	for rows.Next() {
		var field int64
		var value string
		if err := rows.Scan(&field, &value); err != nil {
			return nil, fmt.Errorf("device fields: read presets of token %d: %w", tokenID, err)
		}
		byField[field] = value
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := []Preset{}
	for _, f := range all {
		if value, ok := byField[f.ID]; ok {
			out = append(out, Preset{Field: f, Stored: value})
		}
	}
	return out, nil
}

// PresetValues are the presets of a token the viewer sees, by key, as
// JSON gives them (Field.Value).
func (s *Service) PresetValues(ctx context.Context, v *Viewer, tokenID int64) (map[string]any, error) {
	presets, err := s.TokenPresets(ctx, tokenID)
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	for _, p := range presets {
		if !v.Sees(p.Field) {
			continue
		}
		if shown := p.Field.Value(p.Stored); shown != nil {
			out[p.Field.Key] = shown
		}
	}
	return out, nil
}

// PresetChange is a preset that SetPresets changed: the stored values
// before and after ("" for none).
type PresetChange struct {
	Field    *Field
	Old, New string
}

// CheckPresets checks values to preset on a token of the organization
// orgID ("" for none): each key must be a field the viewer sees, a field
// of an organization only on a token of that organization, and each value
// must fit (Field.Parse); null and "" take a preset away. It returns the
// values in their stored form by field.
func (s *Service) CheckPresets(ctx context.Context, v *Viewer, orgID string, values map[string]any) (map[*Field]Parsed, error) {
	all, err := s.Fields(ctx)
	if err != nil {
		return nil, err
	}
	visible := Visible(all, v)
	out := map[*Field]Parsed{}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		f := ByKey(visible, strings.TrimSpace(key))
		if f == nil {
			return nil, unknownField(key)
		}
		// A field an integration keeps has no presets: only it writes it
		if f.KeptBy != "" {
			return nil, keptRefusal(f)
		}
		p, err := f.Parse(values[key])
		if err != nil {
			return nil, err
		}
		if f.OrgID != "" && f.OrgID != orgID && !p.Empty {
			r := bad("preset_other_org", "%s is a field of another organization than the token's", f.Label)
			r.Key = f.Key
			return nil, r
		}
		out[f] = p
	}
	return out, nil
}

// SetPresets sets the presets of a token that CheckPresets returned:
// each named field is preset, or no longer preset when its value is
// empty. Presets of fields it doesn't name stay, so do those the account
// doesn't see. Presets of another organization's fields than orgID go.
func (s *Service) SetPresets(ctx context.Context, tokenID int64, orgID string, values map[*Field]Parsed) ([]PresetChange, error) {
	var changes []PresetChange
	err := s.db.InTx(ctx, func(tx *store.Tx) error {
		for _, f := range sortedFields(values) {
			p := values[f]
			var old string
			err := tx.QueryRow(ctx, `SELECT value FROM device_field_presets WHERE token_id = ? AND field_id = ?`, tokenID, f.ID).Scan(&old)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if p.Empty {
				if old == "" {
					continue
				}
				if _, err := tx.Exec(ctx, `DELETE FROM device_field_presets WHERE token_id = ? AND field_id = ?`, tokenID, f.ID); err != nil {
					return err
				}
				changes = append(changes, PresetChange{Field: f, Old: old})
				continue
			}
			if old == p.Stored {
				continue
			}
			if _, err := tx.Exec(ctx, `INSERT INTO device_field_presets (token_id, field_id, value, updated_ms) VALUES (?, ?, ?, ?)
				ON CONFLICT (token_id, field_id) DO UPDATE SET value = excluded.value, updated_ms = excluded.updated_ms`,
				tokenID, f.ID, p.Stored, s.nowMS()); err != nil {
				return err
			}
			changes = append(changes, PresetChange{Field: f, Old: old, New: p.Stored})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("device fields: set presets of token %d: %w", tokenID, err)
	}
	pruned, err := s.PrunePresets(ctx, tokenID, orgID)
	if err != nil {
		return changes, err
	}
	return append(changes, pruned...), nil
}

// PrunePresets takes away the presets of a token of the organization
// orgID ("" for none) whose fields belong to another organization: after
// the token moved to another organization.
func (s *Service) PrunePresets(ctx context.Context, tokenID int64, orgID string) ([]PresetChange, error) {
	presets, err := s.TokenPresets(ctx, tokenID)
	if err != nil {
		return nil, err
	}
	var changes []PresetChange
	for _, p := range presets {
		if p.Field.OrgID == "" || p.Field.OrgID == orgID {
			continue
		}
		if _, err := s.db.Exec(ctx, `DELETE FROM device_field_presets WHERE token_id = ? AND field_id = ?`, tokenID, p.Field.ID); err != nil {
			return changes, fmt.Errorf("device fields: prune presets of token %d: %w", tokenID, err)
		}
		changes = append(changes, PresetChange{Field: p.Field, Old: p.Stored})
	}
	return changes, nil
}

// ApplyPresets gives a device that joined with a token of the
// organization orgID the token's presets: each field that applies (a
// field of the server, or of orgID) and has no stored value on the device
// gets the preset; a field an integration keeps gets none. by 0 is the
// server. It returns what it changed.
func (s *Service) ApplyPresets(ctx context.Context, tokenID int64, deviceID, orgID string) ([]Changed, error) {
	presets, err := s.TokenPresets(ctx, tokenID)
	if err != nil || len(presets) == 0 {
		return nil, err
	}
	fields := make([]*Field, 0, len(presets))
	for _, p := range presets {
		fields = append(fields, p.Field)
	}
	stored, err := s.StoredValues(ctx, fields, []string{deviceID})
	if err != nil {
		return nil, err
	}
	var sets []Set
	for _, p := range presets {
		f := p.Field
		if f.OrgID != "" && f.OrgID != orgID {
			continue
		}
		// A preset made before an integration kept the field is skipped
		if f.KeptBy != "" {
			continue
		}
		if _, ok := stored[deviceID][f.ID]; ok {
			continue
		}
		// The stored form goes through the field as it is now: a choice
		// taken off the list since is left out
		parsed, err := f.Parse(f.Value(p.Stored))
		if err != nil || parsed.Empty {
			continue
		}
		sets = append(sets, Set{Field: f, DeviceID: deviceID, Value: parsed})
	}
	if len(sets) == 0 {
		return nil, nil
	}
	return s.Write(ctx, sets, 0)
}

// sortedFields returns the fields of m in the order the console lists
// them.
func sortedFields(m map[*Field]Parsed) []*Field {
	out := make([]*Field, 0, len(m))
	for f := range m {
		out = append(out, f)
	}
	SortFields(out)
	return out
}
