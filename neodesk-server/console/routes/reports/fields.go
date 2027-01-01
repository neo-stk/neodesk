package reports

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	engine "github.com/neodeskapp/neodesk/neodesk-server/console/reports"
	fieldroutes "github.com/neodeskapp/neodesk/neodesk-server/console/routes/devicefields"
)

// Device fields in reports: the device report and the security report
// (engine.TakesDeviceFields) show fields as extra columns of their device
// lists, picked by key (fields), and the device report groups its devices
// by a field (group_by). An account picks among the fields it sees; a key
// it doesn't see is refused like a key no field has
// (device_field_unknown_field). A scheduled report shows the fields its
// owner sees when it runs, and leaves out those it no longer sees.

// unknownField is the refusal of a key the account doesn't see.
func unknownField(key string) error {
	return &devicefields.Refusal{Status: http.StatusBadRequest, Code: "unknown_field", Key: key, English: "No device field has the key " + key}
}

// fieldKeys reads the keys of a body member: a list of keys, or keys
// separated by commas. Missing, null and "" are none; anything else that
// is no key is refused as an unknown field.
func fieldKeys(v middleware.Value) ([]string, error) {
	var list []string
	switch v.Kind() {
	case middleware.KindUndefined, middleware.KindNull:
		return nil, nil
	case middleware.KindString:
		s, _ := v.Str()
		list = strings.Split(s, ",")
	case middleware.KindArray:
		items, _ := v.Array()
		for _, item := range items {
			s, ok := item.Str()
			if !ok {
				return nil, unknownField(string(item.Raw()))
			}
			list = append(list, s)
		}
	default:
		return nil, unknownField(string(v.Raw()))
	}
	return cleanKeys(list), nil
}

// cleanKeys are the keys trimmed, each once, without empty ones.
func cleanKeys(list []string) []string {
	var out []string
	for _, key := range list {
		if key = strings.TrimSpace(key); key != "" && !slices.Contains(out, key) {
			out = append(out, key)
		}
	}
	return out
}

// groupKey reads group_by of a body: a key, or none for missing, null and
// "".
func groupKey(v middleware.Value) (string, error) {
	switch v.Kind() {
	case middleware.KindUndefined, middleware.KindNull:
		return "", nil
	case middleware.KindString:
		s, _ := v.Str()
		return strings.TrimSpace(s), nil
	}
	return "", unknownField(string(v.Raw()))
}

// pickFields are the device fields a report of the type shows for a
// viewer: nil for a type that lists no devices or when none is picked.
// strict refuses a key the viewer doesn't see and more columns than
// engine.MaxFieldColumns; otherwise such keys are left out, as a
// scheduled report does for an owner that no longer sees them.
func (h *handlers) pickFields(ctx context.Context, v *devicefields.Viewer, typ string, columns []string, group string, strict bool) (*engine.DeviceFields, error) {
	if !engine.TakesDeviceFields(typ) || (len(columns) == 0 && group == "") {
		return nil, nil
	}
	if strict && len(columns) > engine.MaxFieldColumns {
		return nil, &devicefields.Refusal{Status: http.StatusBadRequest, Code: "too_many_columns", Count: engine.MaxFieldColumns,
			English: fmt.Sprintf("A report shows up to %d field columns", engine.MaxFieldColumns)}
	}
	var visible []*devicefields.Field
	if h.d.DeviceFields != nil {
		all, err := h.d.DeviceFields.Fields(ctx)
		if err != nil {
			return nil, err
		}
		devicefields.SortFields(all)
		visible = devicefields.Visible(all, v)
	}
	out := &engine.DeviceFields{Service: h.d.DeviceFields}
	seen := map[int64]bool{}
	take := func(key string) bool {
		found := false
		for _, f := range visible {
			if f.Key == key {
				found = true
				if !seen[f.ID] {
					seen[f.ID] = true
					out.Fields = append(out.Fields, f)
				}
			}
		}
		return found
	}
	for _, key := range columns {
		if take(key) {
			if len(out.Columns) < engine.MaxFieldColumns {
				out.Columns = append(out.Columns, key)
			}
		} else if strict {
			return nil, unknownField(key)
		}
	}
	if group != "" {
		if take(group) {
			out.GroupBy = group
		} else if strict {
			return nil, unknownField(group)
		}
	}
	if len(out.Columns) == 0 && out.GroupBy == "" {
		return nil, nil
	}
	return out, nil
}

// fieldsOfBody are the device fields the body of a report asks for
// (fields, group_by), checked against what the request's account sees.
func (h *handlers) fieldsOfBody(r *http.Request, typ string, body middleware.JSONObject) (*engine.DeviceFields, error) {
	columns, err := fieldKeys(body.Get("fields"))
	if err != nil {
		return nil, err
	}
	group, err := groupKey(body.Get("group_by"))
	if err != nil {
		return nil, err
	}
	return h.pickFields(r.Context(), fieldroutes.ViewerOf(h.d, r), typ, columns, group, true)
}

// reportField is a field a report can show.
type reportField struct {
	Key        string `json:"key"`
	Label      string `json:"label"`
	Type       string `json:"type"`
	OrgID      string `json:"org_id"`
	Restricted bool   `json:"restricted"`
}

// reportFields is the answer of GET /api/reports/device-fields.
type reportFields struct {
	Fields []reportField `json:"fields"`
	// Types are the report types that show device fields.
	Types      []string `json:"types"`
	MaxColumns int      `json:"max_columns"`
}

// deviceFields answers GET /api/reports/device-fields: the fields the
// account sees, which it may pick as columns and to group by, the
// server's first, then each organization's, in their order. Fields of
// different organizations can share a key.
func (h *handlers) deviceFields(w http.ResponseWriter, r *http.Request) {
	out := reportFields{Fields: []reportField{}, MaxColumns: engine.MaxFieldColumns}
	for _, entry := range engine.ListTypes() {
		if engine.TakesDeviceFields(entry.Type) {
			out.Types = append(out.Types, entry.Type)
		}
	}
	if h.d.DeviceFields != nil {
		all, err := h.d.DeviceFields.Fields(r.Context())
		if err != nil {
			h.log.Error("device fields error:", err)
			kit.FailText(w, r, http.StatusInternalServerError, "Failed to read the device fields")
			return
		}
		devicefields.SortFields(all)
		for _, f := range devicefields.Visible(all, fieldroutes.ViewerOf(h.d, r)) {
			out.Fields = append(out.Fields, reportField{Key: f.Key, Label: f.Label, Type: f.Type, OrgID: f.OrgID, Restricted: f.Restricted})
		}
	}
	kit.JSON(w, r, http.StatusOK, out)
}
