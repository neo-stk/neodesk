package tokens

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/neo-stk/neodesk/neodesk-server/console/devicefields"
	"github.com/neo-stk/neodesk/neodesk-server/console/goapi"
	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
	fieldroutes "github.com/neo-stk/neodesk/neodesk-server/console/routes/devicefields"
	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/jsreq"
)

// Device field presets of a token (devicefields.Service.SetPresets): a
// computer that joins with the token gets them. POST and PUT
// /api/panel/tokens take them as field_presets {key: value}; a value of
// null or "" takes a preset away, a key the body leaves out keeps its
// preset. They are checked before the token is made or changed: each key
// must be a field the account sees, a field of an organization only on a
// token of that organization, each value must fit the field, and setting
// them needs device.fields_edit. A token that moves to another
// organization loses the presets of the old organization's fields.
//
//	GET /api/panel/tokens/{id}/field-presets   the presets the account sees, by key
//
// Audit entry device_field_presets_changed per token whose presets
// changed; a restricted field's value is not in it.

// presetsOf reads field_presets of the body: nil when the body has none
// or the server keeps no fields.
func (h *handlers) presetsOf(r *http.Request) (map[string]any, bool, error) {
	raw := jsreq.Prop(jsreq.Body(r), "field_presets")
	if raw == nil || h.d.DeviceFields == nil {
		return nil, false, nil
	}
	obj, ok := raw.(*goapi.Object)
	if !ok {
		return nil, false, &devicefields.Refusal{Status: http.StatusBadRequest, Code: "bad_body", English: "field_presets must be an object of key: value"}
	}
	out := map[string]any{}
	for _, key := range obj.Keys() {
		out[key] = plain(obj.Get(key))
	}
	return out, true, nil
}

// plain is a value of goapi.Parse as encoding/json gives it, which
// Field.Parse reads. An object fits no field, so its members don't matter.
func plain(v any) any {
	switch t := v.(type) {
	case *goapi.Object:
		return map[string]any{}
	case []any:
		out := make([]any, len(t))
		for i, el := range t {
			out[i] = plain(el)
		}
		return out
	}
	return v
}

// checkPresets checks the presets of a token of the organization org. It
// answers a refusal itself and reports false.
func (h *handlers) checkPresets(w http.ResponseWriter, r *http.Request, org string, values map[string]any) (map[*devicefields.Field]devicefields.Parsed, bool) {
	v := fieldroutes.ViewerOf(h.d, r)
	if !v.Edit {
		kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "api_errors.device_field_values_forbidden", nil), "device_field_forbidden")
		return nil, false
	}
	checked, err := h.d.DeviceFields.CheckPresets(r.Context(), v, org, values)
	if err != nil {
		fieldroutes.Refuse(h.d, w, r, err)
		return nil, false
	}
	return checked, true
}

// storePresets stores checked presets of a token and writes the audit
// entry. A failure is logged: the token is made or changed already.
func (h *handlers) storePresets(r *http.Request, tokenID int64, org string, checked map[*devicefields.Field]devicefields.Parsed) {
	changes, err := h.d.DeviceFields.SetPresets(r.Context(), tokenID, org, checked)
	if err != nil {
		h.d.Log.Error("Device field presets of token", strconv.FormatInt(tokenID, 10)+":", err.Error())
	}
	h.auditPresets(r, tokenID, changes)
}

// auditPresets writes the audit entry of changed presets.
func (h *handlers) auditPresets(r *http.Request, tokenID int64, changes []devicefields.PresetChange) {
	if len(changes) == 0 {
		return
	}
	parts := make([]string, 0, len(changes))
	for _, c := range changes {
		f := c.Field
		switch {
		case f.Restricted:
			parts = append(parts, fmt.Sprintf("%q changed (restricted field, values not logged)", f.Key))
		default:
			parts = append(parts, fmt.Sprintf("%q %q to %q", f.Key, f.Text(c.Old), f.Text(c.New)))
		}
	}
	_ = h.d.LogAction(r, "device_field_presets_changed", fmt.Sprintf("Device field presets of enrollment token %d: %s", tokenID, strings.Join(parts, ", ")))
}

// tokenIDOf is the id of the token in an answer of the API server
// (data.id), 0 for none.
func tokenIDOf(result *goapi.Object) int64 {
	data := result.Object("data")
	if data == nil {
		return 0
	}
	switch id := data.Get("id").(type) {
	case float64:
		return int64(id)
	case string:
		n, _ := strconv.ParseInt(id, 10, 64)
		return n
	}
	return 0
}

// presets answers GET /api/panel/tokens/{id}/field-presets: {token_id,
// field_presets: {key: value}} with the presets of fields the account
// sees.
func (h *handlers) presets(w http.ResponseWriter, r *http.Request) {
	id, ok := safeID(w, r, r.PathValue("id"), "tokenId")
	if !ok {
		return
	}
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n <= 0 {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.invalid_tokenid", nil))
		return
	}
	if !h.tokenOpen(w, r, id) {
		return
	}
	values := map[string]any{}
	if h.d.DeviceFields != nil {
		values, err = h.d.DeviceFields.PresetValues(r.Context(), fieldroutes.ViewerOf(h.d, r), n)
		if err != nil {
			fieldroutes.Refuse(h.d, w, r, err)
			return
		}
	}
	kit.OK(w, r, map[string]any{"token_id": n, "field_presets": values})
}
