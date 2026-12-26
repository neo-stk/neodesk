package devicefields

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicegroups"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// Tag conversion: tags of the form name:value become fields of the whole
// server, one text field per name, with each device's value taken from its
// tag. The preview shows what would happen; the conversion creates the
// fields the admin chose and sets the values. The tags stay as they are.
//
//	GET  /api/device-fields/tag-conversion   the tag groups with proposed fields, devices, values and conflicts
//	POST /api/device-fields/tag-conversion   {fields: [{name, key, label}]} create the fields and set the values
//
// Both need a server-level role with device.fields_edit.

// tagGroups reads the tags of the devices the account sees and groups
// them, with the fields that exist.
func (h *handlers) tagGroups(r *http.Request) ([]*devicefields.TagGroup, []*devicefields.Field, error) {
	byID, ids, err := h.visibleDevices(r)
	if err != nil {
		return nil, nil, err
	}
	devices := make([]devicefields.TagDevice, 0, len(ids))
	for _, id := range ids {
		d := byID[id]
		name := d.Str("display_name")
		if name == "" {
			name = d.Str("hostname")
		}
		devices = append(devices, devicefields.TagDevice{ID: id, Name: name, Tags: devicegroups.NormalizeTags(d.Get("tags"))})
	}
	fields, err := h.fields.Fields(r.Context())
	if err != nil {
		return nil, nil, err
	}
	return devicefields.TagGroups(devices, fields), fields, nil
}

// serverFieldCount is how many fields the server has of its own.
func serverFieldCount(fields []*devicefields.Field) int {
	n := 0
	for _, f := range fields {
		if f.OrgID == "" {
			n++
		}
	}
	return n
}

// mayConvert answers 403 unless the account defines the server's fields.
func (h *handlers) mayConvert(w http.ResponseWriter, r *http.Request) bool {
	if ViewerOf(h.d, r).Manages("") {
		return true
	}
	kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "api_errors.device_field_forbidden", nil), "device_field_forbidden")
	return false
}

type tagPreview struct {
	Groups     []*devicefields.TagGroup `json:"groups"`
	FieldCount int                      `json:"field_count"`
	MaxFields  int                      `json:"max_fields"`
	MaxText    int                      `json:"max_text"`
}

// tagPreview answers GET /api/device-fields/tag-conversion.
func (h *handlers) tagPreview(w http.ResponseWriter, r *http.Request) {
	if !h.mayConvert(w, r) {
		return
	}
	groups, fields, err := h.tagGroups(r)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	kit.OK(w, r, tagPreview{Groups: groups, FieldCount: serverFieldCount(fields), MaxFields: devicefields.MaxFields, MaxText: devicefields.MaxText})
}

type tagChoice struct {
	Name  string `json:"name"`
	Key   string `json:"key"`
	Label string `json:"label"`
}

type tagConvertBody struct {
	Fields []tagChoice `json:"fields"`
}

// tagConvert answers POST /api/device-fields/tag-conversion {fields:
// [{name, key, label}]}: a text field of the server per chosen tag name
// (key and label as given, else as proposed), with each device's value.
// Everything is checked first: a name no device has (tag_not_found), a
// group with a device that has two values or a value too long
// (tag_conflict), a key that is not one or taken (bad_key, key_taken), more
// fields than the server may have (too_many_fields). Audit entries
// device_field_created per field and device_field_value_changed per value.
func (h *handlers) tagConvert(w http.ResponseWriter, r *http.Request) {
	if !h.mayConvert(w, r) {
		return
	}
	var b tagConvertBody
	if err := kit.Bind(r, &b); err != nil || len(b.Fields) == 0 {
		h.refuse(w, r, refusal(http.StatusBadRequest, "bad_body", "The body must be {\"fields\": [{\"name\": tag name, \"key\": key, \"label\": label}]}"))
		return
	}
	groups, fields, err := h.tagGroups(r)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	byName := map[string]*devicefields.TagGroup{}
	for _, g := range groups {
		byName[strings.ToLower(g.Name)] = g
	}
	taken := map[string]bool{}
	for _, f := range fields {
		taken[f.Key] = true
	}
	type plan struct {
		group *devicefields.TagGroup
		in    devicefields.Input
	}
	var plans []plan
	chosen := map[*devicefields.TagGroup]bool{}
	for _, c := range b.Fields {
		g := byName[strings.ToLower(strings.TrimSpace(c.Name))]
		if g == nil {
			h.refuse(w, r, &devicefields.Refusal{Status: http.StatusBadRequest, Code: "tag_not_found", Key: c.Name, English: "No device has a tag " + c.Name + ":value"})
			return
		}
		if chosen[g] {
			continue
		}
		chosen[g] = true
		if !g.Convertible() {
			n := len(g.Conflicts) + len(g.TooLong)
			h.refuse(w, r, &devicefields.Refusal{Status: http.StatusConflict, Code: "tag_conflict", Key: g.Name, Count: n,
				English: fmt.Sprintf("%d devices have more than one value of %s or one too long; change their tags first", n, g.Name)})
			return
		}
		key, label := strings.TrimSpace(c.Key), strings.TrimSpace(c.Label)
		if key == "" {
			key = g.Key
		}
		if label == "" {
			label = g.Label
		}
		if !devicefields.ValidKey(key) {
			h.refuse(w, r, &devicefields.Refusal{Status: http.StatusBadRequest, Code: "bad_key", Key: key,
				English: fmt.Sprintf("A key is a lowercase letter, then lowercase letters, digits and underscores, at most %d long", devicefields.MaxKey)})
			return
		}
		if taken[key] {
			h.refuse(w, r, &devicefields.Refusal{Status: http.StatusConflict, Code: "key_taken", Key: key, English: "Another field has the key " + key})
			return
		}
		taken[key] = true
		typ := devicefields.TypeText
		plans = append(plans, plan{group: g, in: devicefields.Input{Key: &key, Label: &label, Type: &typ}})
	}
	if serverFieldCount(fields)+len(plans) > devicefields.MaxFields {
		h.refuse(w, r, &devicefields.Refusal{Status: http.StatusConflict, Code: "too_many_fields",
			English: fmt.Sprintf("There can be at most %d fields", devicefields.MaxFields)})
		return
	}

	ctx := r.Context()
	var created []*devicefields.Field
	undo := func() {
		// Also when the caller hung up, which ended ctx
		for _, f := range created {
			if _, _, err := h.fields.Delete(context.WithoutCancel(ctx), f.ID); err != nil {
				h.d.Log.Error("Device fields error:", err.Error())
			}
		}
	}
	var sets []devicefields.Set
	for _, p := range plans {
		f, err := h.fields.Create(ctx, p.in)
		if err != nil {
			undo()
			h.refuse(w, r, err)
			return
		}
		created = append(created, f)
		for _, d := range p.group.Devices {
			parsed, err := f.Parse(d.Values[0])
			if err != nil {
				undo()
				h.refuse(w, r, err)
				return
			}
			sets = append(sets, devicefields.Set{Field: f, DeviceID: d.DeviceID, Value: parsed})
		}
	}
	changed, err := h.fields.Write(ctx, sets, kit.UserID(r))
	if err != nil {
		undo()
		h.refuse(w, r, err)
		return
	}
	out := make([]fieldAnswer, 0, len(created))
	for i, f := range created {
		_ = h.d.LogAction(r, "device_field_created", fmt.Sprintf("Device field %q (%s, %s) created from the tags %s:value of %d device(s)",
			f.Key, f.Label, f.Type, plans[i].group.Name, len(plans[i].group.Devices)))
		out = append(out, fieldAnswer{Field: f, CanManage: true})
	}
	h.auditValues(r, changed)
	kit.OK(w, r, map[string]any{"fields": out, "values": len(changed)})
}
