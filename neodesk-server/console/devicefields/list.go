package devicefields

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"sort"
	"strings"

	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

// The device list (GET /api/devices) shows the values of the fields an
// account sees on each device, filters by them (Match), sorts by one of
// them and finds text in them. The web app's device list does the same on
// the list it loaded (web-ui/src/lib/devices/fields.ts), with the same
// rules.

// Fieldless reports whether a device can't have field values: a remote
// target (RDP or VNC, an id starting with "rt_"). Field conditions keep
// no such device, and it has no values.
func Fieldless(deviceID string) bool { return strings.HasPrefix(deviceID, "rt_") }

// ListValues are the values of the fields the viewer sees for the device
// list: Values, and on each device a field of its organization that has
// no value as nil, so a client can tell "empty" from "not this device's
// field" (an organization's field meets no condition on other devices,
// not even empty). The fields are the visible ones, in their order.
func (s *Service) ListValues(ctx context.Context, v *Viewer, deviceIDs []string) (map[string]map[string]any, []*Field, error) {
	return s.values(ctx, v, deviceIDs, true)
}

// textType reports whether the search looks through the field's values,
// which also sort as text.
func textType(f *Field) bool {
	return f.Type == TypeText || f.Type == TypeLongText || f.Type == TypeLink
}

// Searcher reports whether a device's values of the text, long text and
// link fields the viewer sees contain the text.
type Searcher func(deviceID string) bool

// Search finds needle, in any letter case, in the values of the text, long
// text and link fields the viewer sees, defaults included. It reads the
// values once; the answer then tells for each device whether one of them
// contains it. An empty needle finds nothing.
func (s *Service) Search(ctx context.Context, v *Viewer, needle string) (Searcher, error) {
	needle = strings.ToLower(needle)
	nothing := func(string) bool { return false }
	if needle == "" {
		return nothing, nil
	}
	all, err := s.Fields(ctx)
	if err != nil {
		return nil, err
	}
	var fields []*Field
	for _, f := range Visible(all, v) {
		if textType(f) {
			fields = append(fields, f)
		}
	}
	if len(fields) == 0 {
		return nothing, nil
	}
	ids := make([]any, len(fields))
	for i, f := range fields {
		ids[i] = f.ID
	}
	rows, err := s.db.Query(ctx, `SELECT device_id, field_id, value FROM device_field_values WHERE field_id IN (`+placeholders(len(ids))+`)`, ids...)
	if err != nil {
		return nil, fmt.Errorf("device fields: search: %w", err)
	}
	defer rows.Close()
	// hit: a stored value contains it; stored: the devices with a stored
	// value of a field whose default contains it (they don't have the default)
	type mark struct {
		device string
		field  int64
	}
	hit := map[mark]bool{}
	byDefault := map[int64]*Field{}
	for _, f := range fields {
		if f.stored != "" && strings.Contains(strings.ToLower(f.stored), needle) {
			byDefault[f.ID] = f
		}
	}
	stored := map[mark]bool{}
	for rows.Next() {
		var m mark
		var value string
		if err := rows.Scan(&m.device, &m.field, &value); err != nil {
			return nil, fmt.Errorf("device fields: search: %w", err)
		}
		if byDefault[m.field] != nil {
			stored[m] = true
		}
		if strings.Contains(strings.ToLower(value), needle) {
			hit[m] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("device fields: search: %w", err)
	}
	if len(hit) == 0 && len(byDefault) == 0 {
		return nothing, nil
	}
	var orgs map[string]map[string]bool
	if hasOrgFields(fields) {
		orgs = DeviceOrgs(ctx, s.db, nil)
	}
	return func(device string) bool {
		if Fieldless(device) {
			return false
		}
		for _, f := range fields {
			if !applies(f, orgs[device]) {
				continue
			}
			m := mark{device, f.ID}
			if hit[m] || (byDefault[f.ID] != nil && !stored[m]) {
				return true
			}
		}
		return false
	}, nil
}

// sortKey is a value as the list sorts it: a number for numbers, dates
// (days since 1970), yes/no (1 or 0) and choices (the place of the first
// value in the field's list), else text. empty for no value.
type sortKey struct {
	num   float64
	text  string
	empty bool
	// coll is text's collation key (SortByValue)
	coll []byte
}

func (f *Field) sortKey(value any) sortKey {
	switch t := value.(type) {
	case nil:
		return sortKey{empty: true}
	case float64:
		if math.IsNaN(t) {
			return sortKey{empty: true}
		}
		return sortKey{num: t}
	case bool:
		if t {
			return sortKey{num: 1}
		}
		return sortKey{num: 0}
	case []string:
		if len(t) == 0 {
			return sortKey{empty: true}
		}
		return f.sortKey(t[0])
	case string:
		switch f.Type {
		case TypeDate:
			if day, ok := ParseDate(t); ok {
				return sortKey{num: float64(day)}
			}
			return sortKey{empty: true}
		case TypeChoice:
			for i, c := range f.Choices {
				if c.Label == t {
					return sortKey{num: float64(i)}
				}
			}
			return sortKey{empty: true}
		}
		if strings.TrimSpace(t) == "" {
			return sortKey{empty: true}
		}
		return sortKey{text: t}
	}
	return sortKey{empty: true}
}

// SortByValue orders ids by their values of the field (values as
// ListValues gives them), ascending or descending: numbers and dates as
// numbers, yes before no when descending, choices in the order of the
// field's list, text in the order of words in English (digits as numbers,
// "PC2" before "PC10"). Devices without a value come last both ways; equal
// values keep their order.
func (f *Field) SortByValue(ids []string, values map[string]map[string]any, descending bool) {
	keys := make(map[string]sortKey, len(ids))
	// Text compares by collation keys, made once per value: comparing
	// with the collator itself makes the keys again on every comparison
	order := collate.New(language.English, collate.Numeric, collate.IgnoreCase)
	var buf collate.Buffer
	for _, id := range ids {
		k := f.sortKey(values[id][f.Key])
		if textType(f) && !k.empty {
			k.coll = append([]byte(nil), order.KeyFromString(&buf, k.text)...)
			buf.Reset()
		}
		keys[id] = k
	}
	sort.SliceStable(ids, func(i, j int) bool {
		a, b := keys[ids[i]], keys[ids[j]]
		if a.empty || b.empty {
			return !a.empty && b.empty
		}
		var c int
		if textType(f) {
			c = bytes.Compare(a.coll, b.coll)
		} else if a.num < b.num {
			c = -1
		} else if a.num > b.num {
			c = 1
		}
		if descending {
			return c > 0
		}
		return c < 0
	})
}
