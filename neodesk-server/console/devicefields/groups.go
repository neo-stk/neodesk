package devicefields

import (
	"context"
	"net/http"
	"strings"
)

// GroupSource is the source_type of a device group whose members are the
// devices whose field values meet its filter: a field group. The filter
// is kept in the group's tag_filter column, one condition per line
// written key:op:value (GroupFilterText).
//
// A field group's members are judged with every field (System), so they
// don't depend on who looks: an account on the group's access list sees
// the devices the filter takes in, also when the filter names a field
// the account doesn't see. What such an account never gets is the
// condition itself: FilterFor leaves out the conditions on fields the
// viewer doesn't see, and only an account that sees every field a filter
// names may set or change it (CheckGroupFilter, FilterLocked). Being on
// the access list does tell the account that the group's devices meet
// the filter; the admin who gives the list decides that.
const GroupSource = "field"

// MaxGroupFilter is the longest stored filter of a field group, in bytes.
const MaxGroupFilter = 4000

// ParseGroupFilter reads the stored filter of a field group.
func ParseGroupFilter(text string) ([]Condition, error) {
	return ParseConditions(strings.Split(text, "\n"))
}

// GroupFilterText is conditions as a field group stores them.
func GroupFilterText(conds []Condition) string {
	lines := make([]string, len(conds))
	for i, c := range conds {
		lines[i] = c.String()
	}
	return strings.Join(lines, "\n")
}

// GroupFilterInput reads a submitted filter of a field group: a list of
// conditions written key:op:value, a list of {key, op, value}, or text
// with one condition per line. ok is false for anything else.
func GroupFilterInput(v any) (conds []Condition, ok bool, err error) {
	var lines []string
	switch t := v.(type) {
	case nil:
		return nil, true, nil
	case string:
		lines = strings.Split(t, "\n")
	case []string:
		lines = t
	case []any:
		for _, item := range t {
			switch c := item.(type) {
			case string:
				lines = append(lines, c)
			case map[string]any:
				key, _ := c["key"].(string)
				op, _ := c["op"].(string)
				value := ""
				switch x := c["value"].(type) {
				case nil:
				case string:
					value = x
				case bool:
					value = "no"
					if x {
						value = "yes"
					}
				default:
					text, isText := textInput(x)
					if !isText {
						return nil, false, nil
					}
					value = text
				}
				lines = append(lines, Condition{Key: key, Op: op, Value: value}.String())
			default:
				return nil, false, nil
			}
		}
	default:
		return nil, false, nil
	}
	for i, line := range lines {
		lines[i] = strings.TrimRight(line, "\r")
	}
	conds, err = ParseConditions(lines)
	return conds, true, err
}

// CheckGroupFilter checks the filter of a field group the viewer sets: at
// least one condition, at most MaxConditions, each on a field the viewer
// sees and with an operator and a value that fit it. It returns the
// filter as the group stores it.
func (s *Service) CheckGroupFilter(ctx context.Context, v *Viewer, conds []Condition) (string, error) {
	if len(conds) == 0 {
		return "", bad("group_filter_required", "A field group needs at least one condition")
	}
	if len(conds) > MaxConditions {
		return "", bad("bad_filter", "A filter has at most %d field conditions", MaxConditions)
	}
	for _, c := range conds {
		if strings.ContainsAny(c.Value, "\r\n") {
			return "", bad("bad_filter", "A condition's value can't have a line break")
		}
	}
	all, err := s.Fields(ctx)
	if err != nil {
		return "", err
	}
	if err := Check(all, v, conds); err != nil {
		return "", err
	}
	text := GroupFilterText(conds)
	if len(text) > MaxGroupFilter {
		return "", bad("bad_filter", "A field group's filter takes at most %d characters", MaxGroupFilter)
	}
	return text, nil
}

// GroupMembers are the devices of candidates that a field group's stored
// filter takes in, in their order, judged with every field (System). A
// filter that names a field that is gone, or no longer fits it, takes in
// no device.
func (s *Service) GroupMembers(ctx context.Context, filter string, candidates []string) ([]string, error) {
	return s.groupMembers(ctx, filter, candidates, nil)
}

// LeavingMembers are the devices of candidates that a field group's stored
// filter takes in now and no longer once sets are written.
func (s *Service) LeavingMembers(ctx context.Context, filter string, candidates []string, sets []Set) ([]string, error) {
	now, err := s.groupMembers(ctx, filter, candidates, nil)
	if err != nil || len(now) == 0 {
		return nil, err
	}
	next, err := s.groupMembers(ctx, filter, now, sets)
	if err != nil {
		return nil, err
	}
	stays := make(map[string]bool, len(next))
	for _, id := range next {
		stays[id] = true
	}
	var leaving []string
	for _, id := range now {
		if !stays[id] {
			leaving = append(leaving, id)
		}
	}
	return leaving, nil
}

func (s *Service) groupMembers(ctx context.Context, filter string, candidates []string, sets []Set) ([]string, error) {
	conds, err := ParseGroupFilter(filter)
	if err != nil || len(conds) == 0 {
		return nil, nil
	}
	out, err := s.matchWith(ctx, System, conds, candidates, sets)
	if IsRefusal(err) != nil {
		return nil, nil
	}
	return out, err
}

// FilterFor is the part of a field group's stored filter the viewer may
// see: the conditions on fields it sees, and how many conditions it
// doesn't see. A condition on a field that is gone counts as one it
// doesn't see.
func (s *Service) FilterFor(ctx context.Context, v *Viewer, filter string) (visible []Condition, hidden int, err error) {
	conds, err := ParseGroupFilter(filter)
	if err != nil {
		return []Condition{}, 0, nil
	}
	all, err := s.Fields(ctx)
	if err != nil {
		return nil, 0, err
	}
	return splitFilter(Visible(all, v), conds)
}

func splitFilter(visible []*Field, conds []Condition) ([]Condition, int, error) {
	out := []Condition{}
	hidden := 0
	for _, c := range conds {
		if ByKey(visible, c.Key) == nil {
			hidden++
			continue
		}
		out = append(out, c)
	}
	return out, hidden, nil
}

// FilterLocked is the refusal of a change to the filter of a field group
// that names a field the account doesn't see.
func FilterLocked() *Refusal {
	return refuse(http.StatusForbidden, "group_filter_locked", "This group selects by device fields you can't see, so only an account that sees them can change its filter")
}

// SameFilter reports whether two filters hold the same conditions in the
// same order.
func SameFilter(a, b []Condition) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
