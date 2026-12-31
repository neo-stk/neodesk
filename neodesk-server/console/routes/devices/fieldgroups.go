package devices

import (
	"net/http"
	"slices"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicegroups"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	fieldroutes "github.com/neodeskapp/neodesk/neodesk-server/console/routes/devicefields"
)

// Field groups (source_type "field", devicefields.GroupSource): their
// members are the devices whose field values meet the group's filter,
// judged with every field so they don't depend on who looks. An account
// sees only the conditions on fields it sees: every answer that carries a
// group gives field_filter (the conditions it sees, as key:op:value),
// field_filter_hidden_count (how many it doesn't) and filter_locked, and its
// tag_filter holds only the conditions it sees. Only an account that sees
// every field of a filter sets or changes it; one that doesn't may still
// rename the group and change its access lists, sending the filter as it
// was shown.

// isFieldGroupRow reports whether a group row is a field group.
func isFieldGroupRow(group *goapi.Object) bool {
	return group != nil && jsTextOf(devicegroups.Plain(group.Get("source_type"))) == devicefields.GroupSource
}

// isDynamicGroupRow reports whether a group row takes its members from a
// rule (a tag or a field filter) rather than from stored members.
func isDynamicGroupRow(group *goapi.Object) bool {
	kind := jsTextOf(or(devicegroups.Plain(group.Get("source_type")), "manual"))
	return kind == "tag" || kind == devicefields.GroupSource
}

// maskFieldFilters returns the groups with the filters of field groups cut
// to what the account sees. Rows of other groups are returned as they
// are; field groups are copies.
func (h *handlers) maskFieldFilters(r *http.Request, groups []*goapi.Object) ([]*goapi.Object, error) {
	var viewer *devicefields.Viewer
	out := make([]*goapi.Object, len(groups))
	for i, group := range groups {
		out[i] = group
		if !isFieldGroupRow(group) {
			continue
		}
		if viewer == nil {
			viewer = fieldroutes.ViewerOf(h.d, r)
		}
		masked, err := h.maskFieldFilter(r, viewer, group)
		if err != nil {
			return nil, err
		}
		out[i] = masked
	}
	return out, nil
}

// maskFieldFilter is maskFieldFilters for one field group.
func (h *handlers) maskFieldFilter(r *http.Request, viewer *devicefields.Viewer, group *goapi.Object) (*goapi.Object, error) {
	stored := jsTextOf(or(devicegroups.Plain(group.Get("tag_filter")), ""))
	var visible []devicefields.Condition
	hidden := 0
	if h.d.DeviceFields != nil {
		var err error
		if visible, hidden, err = h.d.DeviceFields.FilterFor(r.Context(), viewer, stored); err != nil {
			return nil, err
		}
	} else if conds, err := devicefields.ParseGroupFilter(stored); err == nil {
		hidden = len(conds)
	}
	list := make([]any, len(visible))
	for i, c := range visible {
		list[i] = c.String()
	}
	row := group.Clone()
	row.Set("tag_filter", devicefields.GroupFilterText(visible))
	row.Set("field_filter", list)
	row.Set("field_filter_hidden_count", float64(hidden))
	row.Set("filter_locked", hidden > 0)
	return row, nil
}

// checkFieldFilter decides the stored filter of a field group the account
// saves, and sets it on the payload. stored is the group as it is stored
// (nil for a new one). A filter that names a field the account doesn't
// see is refused like a key that doesn't exist; the filter of a stored
// group that names such a field stays as it is, and a change of it (or of
// the group's kind) is refused with group_filter_locked.
func (h *handlers) checkFieldFilter(r *http.Request, p *devicegroups.GroupPayload, stored *goapi.Object) error {
	var storedConds []devicefields.Condition
	storedText := ""
	if isFieldGroupRow(stored) {
		storedText = jsTextOf(or(devicegroups.Plain(stored.Get("tag_filter")), ""))
		storedConds, _ = devicefields.ParseGroupFilter(storedText)
	}
	viewer := fieldroutes.ViewerOf(h.d, r)
	if storedText != "" {
		visible, hidden := storedConds, 0
		if h.d.DeviceFields != nil {
			var err error
			if visible, hidden, err = h.d.DeviceFields.FilterFor(r.Context(), viewer, storedText); err != nil {
				return err
			}
		}
		if hidden > 0 {
			if p.SourceType != devicefields.GroupSource || p.FieldFilterErr != nil || !slices.Equal(p.FieldFilter, visible) {
				return devicefields.FilterLocked()
			}
			p.FieldFilter, p.TagFilter = storedConds, storedText
			return nil
		}
	}
	if p.SourceType != devicefields.GroupSource {
		return nil
	}
	if p.FieldFilterErr != nil {
		return p.FieldFilterErr
	}
	if storedText != "" && slices.Equal(p.FieldFilter, storedConds) {
		// Unchanged: kept as it is, even if a field changed since
		p.TagFilter = storedText
		return nil
	}
	if h.d.DeviceFields == nil {
		return &devicefields.Refusal{Status: http.StatusBadRequest, Code: "group_filter_required", English: "Device fields are not available"}
	}
	text, err := h.d.DeviceFields.CheckGroupFilter(r.Context(), viewer, p.FieldFilter)
	if err != nil {
		return err
	}
	p.TagFilter = text
	return nil
}

// refuseField answers a refusal of a field filter.
func (h *handlers) refuseField(w http.ResponseWriter, r *http.Request, err error) {
	fieldroutes.Refuse(h.d, w, r, err)
}

// fieldGroupsOf are the field groups of rows that take in the device.
func (h *handlers) fieldGroupsOf(r *http.Request, groups []*goapi.Object, id string) ([]*goapi.Object, error) {
	if h.d.DeviceFields == nil {
		return nil, nil
	}
	var out []*goapi.Object
	for _, group := range groups {
		if !isFieldGroupRow(group) {
			continue
		}
		matched, err := h.d.DeviceFields.GroupMembers(r.Context(), jsTextOf(or(devicegroups.Plain(group.Get("tag_filter")), "")), []string{id})
		if err != nil {
			return nil, err
		}
		if len(matched) == 1 {
			out = append(out, group)
		}
	}
	return out, nil
}

// fieldMemberships are the field groups the account may see that take in
// each device of ids, as rows of guid, name and kind (no filter), for the
// device list's groups. A failed read gives none.
func (h *handlers) fieldMemberships(r *http.Request, ids []string) map[string][]*goapi.Object {
	if h.d.DeviceFields == nil || len(ids) == 0 {
		return nil
	}
	groups, err := h.visibleGroups(r)
	if err != nil {
		return nil
	}
	out := map[string][]*goapi.Object{}
	for _, group := range groups {
		if !isFieldGroupRow(group) {
			continue
		}
		matched, err := h.d.DeviceFields.GroupMembers(r.Context(), jsTextOf(or(devicegroups.Plain(group.Get("tag_filter")), "")), ids)
		if err != nil || len(matched) == 0 {
			continue
		}
		row := goapi.NewObject("guid", group.Get("guid"), "name", group.Get("name"), "source_type", devicefields.GroupSource)
		for _, id := range matched {
			out[id] = append(out[id], row)
		}
	}
	return out
}
