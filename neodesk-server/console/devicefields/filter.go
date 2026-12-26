package devicefields

import (
	"context"
	"fmt"
	"strconv"
	"strings"
)

// Filter operators.
const (
	OpEq       = "eq"       // equals: text in any letter case, a number, a date, yes/no, a choice
	OpContains = "contains" // text that contains the value, in any letter case
	OpMin      = "min"      // a number or date of at least the value
	OpMax      = "max"      // a number or date of at most the value
	OpEmpty    = "empty"    // no value, and no default
	OpNotEmpty = "notempty" // a value, or a default
)

// Condition is one filter condition on a field. In a query it is written
// key:op:value (the value may hold colons), or key:op for empty and
// notempty.
type Condition struct {
	Key   string `json:"key"`
	Op    string `json:"op"`
	Value string `json:"value,omitempty"`
}

// String is the condition as a query writes it.
func (c Condition) String() string {
	if c.Op == OpEmpty || c.Op == OpNotEmpty {
		return c.Key + ":" + c.Op
	}
	return c.Key + ":" + c.Op + ":" + c.Value
}

// MaxConditions is the most conditions one filter has.
const MaxConditions = 20

// ParseConditions reads conditions written key:op:value.
func ParseConditions(list []string) ([]Condition, error) {
	var out []Condition
	for _, item := range list {
		item = strings.TrimSpace(item)
		if item == "" {
			continue
		}
		parts := strings.SplitN(item, ":", 3)
		if len(parts) < 2 {
			return nil, bad("bad_filter", "A field filter is key:operator:value, not %q", item)
		}
		c := Condition{Key: strings.TrimSpace(parts[0]), Op: strings.ToLower(strings.TrimSpace(parts[1]))}
		if len(parts) == 3 {
			c.Value = parts[2]
		}
		out = append(out, c)
	}
	if len(out) > MaxConditions {
		return nil, bad("bad_filter", "A filter has at most %d field conditions", MaxConditions)
	}
	return out, nil
}

// unknownField is the refusal of a key the viewer doesn't see: the same
// for a field that doesn't exist and one the viewer may not see, so a
// filter tells nothing about fields it can't see.
func unknownField(key string) *Refusal {
	r := bad("unknown_field", "No device field has the key %s", key)
	r.Key = key
	return r
}

// checkOn checks that the operator and the value fit the field f.
func (c Condition) checkOn(f *Field) (*Field, float64, error) {
	badOp := func() (*Field, float64, error) {
		r := bad("bad_filter", "The operator %s doesn't work on %s", c.Op, f.Label)
		r.Key = f.Key
		return nil, 0, r
	}
	switch c.Op {
	case OpEmpty, OpNotEmpty:
		return f, 0, nil
	case OpContains:
		if f.Type == TypeText || f.Type == TypeLongText || f.Type == TypeLink {
			return f, 0, nil
		}
		return badOp()
	case OpMin, OpMax:
		if f.Type != TypeNumber && f.Type != TypeDate {
			return badOp()
		}
	case OpEq:
	default:
		return badOp()
	}
	switch f.Type {
	case TypeNumber:
		n, ok := numberInput(c.Value)
		if !ok {
			return nil, 0, f.misfit("a number")
		}
		return f, n, nil
	case TypeDate:
		day, ok := ParseDate(c.Value)
		if !ok {
			return nil, 0, f.misfit("a date (2026-12-31)")
		}
		return f, float64(day), nil
	case TypeYesNo:
		b, ok := yesNoInput(c.Value)
		if !ok {
			return nil, 0, f.misfit("yes or no")
		}
		if b {
			return f, 1, nil
		}
		return f, 0, nil
	case TypeChoice:
		choice := f.choiceByLabel(c.Value)
		if choice == nil {
			r := bad("value_not_a_choice", "%s has no value %q", f.Label, strings.TrimSpace(c.Value))
			r.Key = f.Key
			return nil, 0, r
		}
		return f, float64(choice.ID), nil
	}
	return f, 0, nil
}

// checked is a condition on one field, with its value as a number.
type checked struct {
	c   Condition
	f   *Field
	num float64
}

// checkAll checks a condition against every field the viewer sees under
// its key. Two organizations may each have a field with the same key; the
// condition then applies to each on its own organization's devices, and
// it must fit at least one of them: those it doesn't fit are left out. A
// key no visible field has is the refusal unknown_field.
func (c Condition) checkAll(visible []*Field) ([]checked, error) {
	var out []checked
	var firstErr error
	for _, f := range visible {
		if f.Key != c.Key {
			continue
		}
		_, num, err := c.checkOn(f)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		out = append(out, checked{c, f, num})
	}
	if len(out) == 0 {
		if firstErr == nil {
			firstErr = unknownField(c.Key)
		}
		return nil, firstErr
	}
	return out, nil
}

// Check checks conditions against the fields the viewer sees, without
// reading any value.
func Check(fields []*Field, v *Viewer, conds []Condition) error {
	visible := Visible(fields, v)
	for _, c := range conds {
		if _, err := c.checkAll(visible); err != nil {
			return err
		}
	}
	return nil
}

// Match keeps the devices of candidates whose values meet every condition,
// in their order. Conditions name fields by key among the fields the
// viewer sees; any other key is the refusal unknown_field. A device
// without a stored value is judged by the field's default. A field of an
// organization meets no condition on a device outside the organization,
// not even empty. When fields of several organizations share the key, a
// device meets the condition when the field of one of its organizations
// does.
//
// Numbers and dates compare in the database as numbers (value_num), so
// 9 is less than 10 and 2026-12-01 comes before 2027-01-01.
func (s *Service) Match(ctx context.Context, v *Viewer, conds []Condition, candidates []string) ([]string, error) {
	return s.matchWith(ctx, v, conds, candidates, nil)
}

// matchWith is Match as it answers once sets are written.
func (s *Service) matchWith(ctx context.Context, v *Viewer, conds []Condition, candidates []string, sets []Set) ([]string, error) {
	if len(conds) == 0 {
		return candidates, nil
	}
	all, err := s.Fields(ctx)
	if err != nil {
		return nil, err
	}
	visible := Visible(all, v)
	var list [][]checked
	orgFields := false
	for _, c := range conds {
		items, err := c.checkAll(visible)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			orgFields = orgFields || item.f.OrgID != ""
		}
		list = append(list, items)
	}
	keep := make(map[string]bool, len(candidates))
	for _, id := range candidates {
		keep[id] = true
	}
	var orgs map[string]map[string]bool
	if orgFields {
		orgs = DeviceOrgs(ctx, s.db, nil)
	}
	for _, items := range list {
		meets := map[string]bool{}
		for _, item := range items {
			match, withRow, err := s.matchOne(ctx, item.f, item.c, item.num)
			if err != nil {
				return nil, err
			}
			for _, set := range sets {
				if set.Field.ID != item.f.ID {
					continue
				}
				withRow[set.DeviceID] = !set.Value.Empty
				// Judged as a default is, which has the same stored form
				f := *item.f
				f.stored = set.Value.Stored
				match[set.DeviceID] = f.defaultMeets(item.c, item.num)
			}
			byDefault := item.f.defaultMeets(item.c, item.num)
			for id := range keep {
				if meets[id] || !applies(item.f, orgs[id]) {
					continue
				}
				if withRow[id] {
					meets[id] = match[id]
				} else {
					meets[id] = byDefault
				}
			}
		}
		for id := range keep {
			if !meets[id] {
				delete(keep, id)
			}
		}
		if len(keep) == 0 {
			break
		}
	}
	out := make([]string, 0, len(keep))
	for _, id := range candidates {
		if keep[id] {
			out = append(out, id)
		}
	}
	return out, nil
}

// matchOne reads which devices with a stored value of the field meet the
// condition (match), and which devices have a stored value (withRow).
func (s *Service) matchOne(ctx context.Context, f *Field, c Condition, num float64) (match, withRow map[string]bool, err error) {
	match, withRow = map[string]bool{}, map[string]bool{}
	var pred string
	var args []any
	text := false
	switch {
	case c.Op == OpEmpty || c.Op == OpNotEmpty:
		pred = "0 = 1"
	case c.Op == OpContains || (c.Op == OpEq && (f.Type == TypeText || f.Type == TypeLongText || f.Type == TypeLink)):
		// Text compares in Go: lower() of SQLite knows only ASCII
		text = true
		pred = "0 = 1"
	case c.Op == OpMin:
		pred, args = "value_num >= ?", []any{num}
	case c.Op == OpMax:
		pred, args = "value_num <= ?", []any{num}
	case f.Type == TypeChoice && f.Multiple:
		pred = s.db.Pick(`instr(',' || value || ',', ?) > 0`, `strpos(',' || value || ',', ?) > 0`)
		args = []any{"," + strconv.FormatInt(int64(num), 10) + ","}
	default:
		pred, args = "value_num = ?", []any{num}
	}
	query := `SELECT device_id, value, CASE WHEN ` + pred + ` THEN 1 ELSE 0 END FROM device_field_values WHERE field_id = ?`
	rows, err := s.db.Query(ctx, query, append(args, f.ID)...)
	if err != nil {
		return nil, nil, fmt.Errorf("device fields: filter by %s: %w", f.Key, err)
	}
	defer rows.Close()
	want := strings.ToLower(strings.TrimSpace(c.Value))
	for rows.Next() {
		var device, value string
		var hit int64
		if err := rows.Scan(&device, &value, &hit); err != nil {
			return nil, nil, fmt.Errorf("device fields: filter by %s: %w", f.Key, err)
		}
		withRow[device] = true
		switch {
		case c.Op == OpNotEmpty:
			match[device] = true
		case c.Op == OpEmpty:
		case text:
			match[device] = textMeets(c.Op, value, want)
		default:
			match[device] = hit == 1
		}
	}
	return match, withRow, rows.Err()
}

func textMeets(op, value, want string) bool {
	value = strings.ToLower(value)
	if op == OpContains {
		return strings.Contains(value, want)
	}
	return value == want
}

// defaultMeets reports whether a device without a stored value, which has
// the default, meets the condition.
func (f *Field) defaultMeets(c Condition, num float64) bool {
	switch c.Op {
	case OpEmpty:
		return f.stored == ""
	case OpNotEmpty:
		return f.stored != ""
	}
	if f.stored == "" {
		return false
	}
	want := strings.ToLower(strings.TrimSpace(c.Value))
	switch f.Type {
	case TypeText, TypeLongText, TypeLink:
		return textMeets(c.Op, f.stored, want)
	case TypeChoice:
		for _, id := range choiceIDs(f.stored) {
			if float64(id) == num {
				return true
			}
		}
		return false
	}
	p, err := f.Parse(f.stored)
	if err != nil || p.Num == nil {
		return false
	}
	switch c.Op {
	case OpMin:
		return *p.Num >= num
	case OpMax:
		return *p.Num <= num
	}
	return *p.Num == num
}
