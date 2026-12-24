package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// Field groups (source_type "field", devicefields.GroupSource) take in the
// devices whose device field values meet the group's filter, kept in the
// group's tag_filter column one condition per line. The fields live in
// the console's tables of the same database; the console hands their
// service over at start (SetDeviceFields). Without it a field group takes
// in no device and none can be made here.
//
// Members are judged with every field, whoever asks (see
// devicefields.GroupSource for what that means for access lists). A caller
// sees only the conditions on fields it sees, and sets or changes a filter
// only when it sees every field the filter names.

// SetDeviceFields gives the server the console's device fields.
func (s *Server) SetDeviceFields(fields *devicefields.Service) {
	s.deviceFields.Store(fields)
}

// fields is the device fields service, nil when the console gave none.
func (s *Server) fields() *devicefields.Service {
	return s.deviceFields.Load()
}

// fieldGroupMembers are the devices of candidates that a field group's
// filter takes in. A failed read takes in none.
func (s *Server) fieldGroupMembers(ctx context.Context, filter string, candidates []string) ([]string, error) {
	fields := s.fields()
	if fields == nil || strings.TrimSpace(filter) == "" || len(candidates) == 0 {
		return nil, nil
	}
	return fields.GroupMembers(ctx, filter, candidates)
}

// fieldViewer is what the caller may see of device fields: restricted
// fields with device.fields_restricted, every organization's fields for a
// server-level role, else the fields of the organizations it is a member
// of.
func (s *Server) fieldViewer(r *http.Request) *devicefields.Viewer {
	role := getRoleFromCtx(r)
	v := &devicefields.Viewer{
		Restricted: s.roleHolds(role, auth.PermDeviceFieldsRestricted),
		Edit:       s.roleHolds(role, auth.PermDeviceFieldsEdit),
		AllOrgs:    auth.IsServerLevel(role),
	}
	v.ManageServer = v.Edit && (v.AllOrgs || s.roleHolds(role, auth.PermServerConfig))
	fields := s.fields()
	if fields == nil {
		return v
	}
	user, _ := s.panelCaller(r)
	if user != nil {
		v.UserID = user.ID
		v.Orgs, _ = devicefields.Memberships(r.Context(), fields.DB(), user.ID, user.Username)
	}
	return v
}

// fieldFilterView is a field group's filter as the caller may see it: the
// conditions on fields it sees as stored text and as a list, and how many
// it doesn't see.
func (s *Server) fieldFilterView(r *http.Request, viewer **devicefields.Viewer, filter string) (text string, list []string, hidden int) {
	list = []string{}
	fields := s.fields()
	if fields == nil {
		conds, _ := devicefields.ParseGroupFilter(filter)
		return "", list, len(conds)
	}
	if *viewer == nil {
		*viewer = s.fieldViewer(r)
	}
	visible, hidden, err := fields.FilterFor(r.Context(), *viewer, filter)
	if err != nil {
		conds, _ := devicefields.ParseGroupFilter(filter)
		return "", list, len(conds)
	}
	for _, c := range visible {
		list = append(list, c.String())
	}
	return devicefields.GroupFilterText(visible), list, hidden
}

// fieldFilterRefusal is a refused field filter as the panel routes answer
// it: {error, code: device_field_<code>, key?}.
func fieldFilterRefusal(w http.ResponseWriter, err error) {
	ref := devicefields.IsRefusal(err)
	if ref == nil {
		writeInternalError(w, err, "device fields")
		return
	}
	body := map[string]any{"error": ref.English, "code": "device_field_" + ref.Code}
	if ref.Key != "" {
		body["key"] = ref.Key
	}
	writeJSON(w, ref.Status, body)
}

// checkFieldGroupFilter decides the filter a saved field group stores.
// submitted is the body's field_filter, else its tag_filter; existing is
// the stored group, nil for a new one. A stored filter that names a field
// the caller doesn't see stays and may not change: the body must send it
// as the caller sees it, or the stored text itself (which the console
// does). An unchanged filter is kept without a check, so a group whose
// field changed since can still be renamed.
func (s *Server) checkFieldGroupFilter(r *http.Request, submitted any, existing *db.DeviceGroup) (string, error) {
	conds, ok, err := devicefields.GroupFilterInput(submitted)
	if !ok {
		return "", &devicefields.Refusal{Status: http.StatusBadRequest, Code: "bad_filter", English: "field_filter must be a list of conditions"}
	}
	if err != nil {
		return "", err
	}
	text := devicefields.GroupFilterText(conds)
	fields := s.fields()
	if existing != nil && existing.SourceType == devicefields.GroupSource && existing.TagFilter != "" {
		if text == existing.TagFilter {
			return text, nil
		}
		if fields != nil {
			var viewer *devicefields.Viewer
			if _, _, hidden := s.fieldFilterView(r, &viewer, existing.TagFilter); hidden > 0 {
				visible, _, _ := fields.FilterFor(r.Context(), viewer, existing.TagFilter)
				if devicefields.SameFilter(conds, visible) {
					return existing.TagFilter, nil
				}
				return "", devicefields.FilterLocked()
			}
		}
	}
	if fields == nil {
		return "", &devicefields.Refusal{Status: http.StatusBadRequest, Code: "group_filter_required", English: "Device fields are not available"}
	}
	return fields.CheckGroupFilter(r.Context(), s.fieldViewer(r), conds)
}

// lockedFieldGroup reports whether a stored group is a field group whose
// filter names a field the caller doesn't see, so its kind and filter
// stay.
func (s *Server) lockedFieldGroup(r *http.Request, existing *db.DeviceGroup) bool {
	if existing == nil || existing.SourceType != devicefields.GroupSource || existing.TagFilter == "" {
		return false
	}
	var viewer *devicefields.Viewer
	_, _, hidden := s.fieldFilterView(r, &viewer, existing.TagFilter)
	return hidden > 0
}
