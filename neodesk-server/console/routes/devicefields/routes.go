// Package devicefields holds the routes of device fields: the definitions
// an admin keeps under Settings, and each device's values
// (console/devicefields).
//
//	GET    /api/device-fields              the fields the account sees, and what it may do
//	POST   /api/device-fields              a new field
//	PUT    /api/device-fields/order        the order of the server's or an organization's fields
//	GET    /api/device-fields/values       values of devices: a selection, or a filter
//	POST   /api/device-fields/bulk         set or clear one field on many devices
//	GET    /api/device-fields/tag-conversion  tags name:value as fields: a preview (tags.go)
//	POST   /api/device-fields/tag-conversion  create the chosen fields from tags
//	GET    /api/device-fields/export       the values as a CSV file (csv.go)
//	POST   /api/device-fields/import       a CSV file of values: a dry run, or the import (csv.go)
//	GET    /api/device-fields/{id}         one field, with how many devices have a value
//	PATCH  /api/device-fields/{id}         change a field
//	DELETE /api/device-fields/{id}         delete a field and its values (?confirm=true when devices have one)
//	GET    /api/devices/{id}/fields        a device's fields and values
//	PUT    /api/devices/{id}/fields        set and clear a device's values
//
// Reading needs device.view, setting values device.fields_edit. Defining
// fields, the server's and every organization's, needs device.fields_edit
// together with an admin role or server.config, as Settings › Device
// options › Device fields asks. The owners and admins of an organization
// define that organization's fields with device.fields_edit alone
// (devicefields.Viewer.Manages). Restricted fields are left out for accounts without device.fields_restricted, and an
// organization's fields for accounts outside it, everywhere: a filter by
// such a field is refused like one by a key that doesn't exist.
package devicefields

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
)

type handlers struct {
	d      *kit.Deps
	fields *devicefields.Service
}

// Register adds the group's routes.
func Register(d *kit.Deps) {
	if d.DeviceFields == nil {
		return
	}
	h := &handlers{d: d, fields: d.DeviceFields}
	r := d.Router
	view, edit := d.RequirePermission("device.view"), d.RequirePermission(devicefields.PermEdit)

	r.Get("/api/device-fields", h.list, d.RequireAuth, view)
	r.Post("/api/device-fields", h.create, d.RequireAuth, edit)
	r.Put("/api/device-fields/order", h.reorder, d.RequireAuth, edit)
	r.Get("/api/device-fields/values", h.values, d.RequireAuth, view)
	r.Get("/api/device-fields/tag-conversion", h.tagPreview, d.RequireAuth, edit)
	r.Post("/api/device-fields/tag-conversion", h.tagConvert, d.RequireAuth, edit)
	r.Post("/api/device-fields/bulk", h.bulk, d.RequireAuth, edit)
	r.Get("/api/device-fields/export", h.export, d.RequireAuth, view)
	r.Post("/api/device-fields/import", h.importValues, d.RequireAuth, edit)
	r.Get("/api/device-fields/{id}", h.get, d.RequireAuth, view)
	r.Patch("/api/device-fields/{id}", h.update, d.RequireAuth, edit)
	r.Delete("/api/device-fields/{id}", h.remove, d.RequireAuth, edit)
	r.Get("/api/devices/{id}/fields", h.device, d.RequireAuth, view)
	r.Put("/api/devices/{id}/fields", h.setDevice, d.RequireAuth, edit)
}

// ViewerOf is what the request's account may see and do with fields.
func ViewerOf(d *kit.Deps, r *http.Request) *devicefields.Viewer {
	v := &devicefields.Viewer{UserID: kit.UserID(r)}
	fillViewer(r.Context(), d, v, kit.User(r), func(p string) bool { return kit.HasPermission(r, p) }, kit.RoleTrusted(r))
	return v
}

// ViewerOfUser is what a stored account may see and do with fields, for
// work done on its behalf without a request of it, like a scheduled
// report: its permissions from its role as the database has it now (the
// role's overrides and custom roles included, as kit.HasPermission reads
// them), its organizations, and every organization for a server-level
// role. nil sees no restricted field and no organization's.
func ViewerOfUser(ctx context.Context, d *kit.Deps, user *session.User) *devicefields.Viewer {
	v := &devicefields.Viewer{}
	if user == nil {
		return v
	}
	v.UserID = user.ID
	has := func(p string) bool { return access.RoleHasPermission(user.Role, p) }
	if d.Access != nil {
		c := d.Access.Load(ctx, access.Session{UserID: user.ID, HasUser: true, Role: user.Role})
		has = c.HasPermission
	}
	fillViewer(ctx, d, v, user, has, true)
	return v
}

// fillViewer sets what an account may do with fields: has tells its
// permissions, trusted whether its role may be trusted for the
// server-level rights (kit.RoleTrusted).
func fillViewer(ctx context.Context, d *kit.Deps, v *devicefields.Viewer, user *session.User, has func(string) bool, trusted bool) {
	v.Restricted, v.Edit = has(devicefields.PermRestricted), has(devicefields.PermEdit)
	if user == nil {
		return
	}
	admin := access.IsAdminRole(user.Role) && trusted
	// Defining fields widens what an account defines, not whose values it
	// sees: every organization's fields for the admin roles only
	v.ManageServer = v.Edit && (admin || has(auth.PermServerConfig))
	v.AllOrgs = admin
	var managed map[string]bool
	v.Orgs, managed = devicefields.Memberships(ctx, d.Store, user.ID, user.Username)
	// An API token with fewer permissions than its account defines no
	// fields, as for the admin roles
	if trusted {
		v.ManagedOrgs = managed
	}
}

// refuse answers an error (Refuse).
func (h *handlers) refuse(w http.ResponseWriter, r *http.Request, err error) {
	Refuse(h.d, w, r, err)
}

// Refuse answers an error of the package as the device field routes do:
// a refusal with its code (device_field_<code>) and the text of
// customfields.err_<code> in the request's language, any other error as
// a server error. Other route groups that check device fields use it.
func Refuse(d *kit.Deps, w http.ResponseWriter, r *http.Request, err error) {
	if ref := devicefields.IsRefusal(err); ref != nil {
		key := "customfields.err_" + ref.Code
		text := kit.T(r, key, kit.Vars("count", ref.Count, "key", ref.Key, "max", devicefields.MaxFields,
			"size", humanize.System(time.UTC).Bytes(devicefields.MaxImportBytes)))
		if text == key || text == "" {
			text = ref.English
		}
		body := map[string]any{"success": false, "error": text, "code": "device_field_" + ref.Code}
		if ref.Count > 0 {
			body["count"] = ref.Count
		}
		if ref.Key != "" {
			body["key"] = ref.Key
		}
		kit.JSON(w, r, ref.Status, body)
		return
	}
	d.Log.Error("Device fields error:", err.Error())
	kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "errors.server_error", nil))
}

func refusal(status int, code, english string) error {
	return &devicefields.Refusal{Status: status, Code: code, English: english}
}

// fieldAnswer is a definition as the routes give it, with whether the
// account may change it.
type fieldAnswer struct {
	*devicefields.Field
	CanManage  bool `json:"can_manage"`
	ValueCount *int `json:"value_count,omitempty"`
}

type listAnswer struct {
	Fields []fieldAnswer `json:"fields"`
	// CanEdit sets values; CanManageServer defines the server's fields and
	// every organization's; ManagedOrgs are the organizations whose fields
	// the account defines as their owner or admin.
	CanEdit         bool     `json:"can_edit"`
	CanManageServer bool     `json:"can_manage_server"`
	ManagedOrgs     []string `json:"managed_orgs"`
	SeesRestricted  bool     `json:"sees_restricted"`
	Limits          limits   `json:"limits"`
	Types           []string `json:"types"`
}

type limits struct {
	Fields    int `json:"fields"`
	Key       int `json:"key"`
	Label     int `json:"label"`
	Help      int `json:"help"`
	Text      int `json:"text"`
	Value     int `json:"value"`
	Choices   int `json:"choices"`
	Condition int `json:"conditions"`
}

// shown are the fields an account lists: those it sees, and those of
// scopes it manages (a manager without device.fields_restricted sees a
// restricted field's definition, never its values).
func shown(fields []*devicefields.Field, v *devicefields.Viewer) []*devicefields.Field {
	out := []*devicefields.Field{}
	for _, f := range fields {
		if v.Sees(f) || v.Manages(f.OrgID) {
			out = append(out, f)
		}
	}
	return out
}

// list answers GET /api/device-fields: the fields the account sees, the
// server's first, then each organization's, in their order.
func (h *handlers) list(w http.ResponseWriter, r *http.Request) {
	v := ViewerOf(h.d, r)
	all, err := h.fields.Fields(r.Context())
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	devicefields.SortFields(all)
	out := listAnswer{
		Fields: []fieldAnswer{}, CanEdit: v.Edit, CanManageServer: v.Manages(""), ManagedOrgs: []string{},
		SeesRestricted: v.Restricted, Types: devicefields.Types,
		Limits: limits{devicefields.MaxFields, devicefields.MaxKey, devicefields.MaxLabel, devicefields.MaxHelp,
			devicefields.MaxText, devicefields.MaxValue, devicefields.MaxChoices, devicefields.MaxConditions},
	}
	for _, org := range slices.Sorted(maps.Keys(v.ManagedOrgs)) {
		if v.Manages(org) {
			out.ManagedOrgs = append(out.ManagedOrgs, org)
		}
	}
	for _, f := range shown(all, v) {
		out.Fields = append(out.Fields, fieldAnswer{Field: f, CanManage: v.Manages(f.OrgID)})
	}
	kit.OK(w, r, out)
}

// fieldOfPath reads the field of the path that the account may see or
// manage; any other is not_found.
func (h *handlers) fieldOfPath(r *http.Request, v *devicefields.Viewer) (*devicefields.Field, error) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		return nil, refusal(http.StatusNotFound, "not_found", "No such device field")
	}
	f, err := h.fields.Field(r.Context(), id)
	if err != nil {
		return nil, err
	}
	if !v.Sees(f) && !v.Manages(f.OrgID) {
		return nil, refusal(http.StatusNotFound, "not_found", "No such device field")
	}
	return f, nil
}

// get answers GET /api/device-fields/{id}, with how many devices have a
// stored value for an account that manages it.
func (h *handlers) get(w http.ResponseWriter, r *http.Request) {
	v := ViewerOf(h.d, r)
	f, err := h.fieldOfPath(r, v)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	out := fieldAnswer{Field: f, CanManage: v.Manages(f.OrgID)}
	if out.CanManage {
		n, err := h.fields.CountValues(r.Context(), f.ID)
		if err != nil {
			h.refuse(w, r, err)
			return
		}
		out.ValueCount = &n
	}
	kit.OK(w, r, map[string]any{"field": out})
}

// fieldBody is a definition as a request gives it.
type fieldBody struct {
	devicefields.Input
	Default any `json:"default"`
}

// readField reads a definition from the body; a body that names default
// (null included) sets the default.
func readField(r *http.Request) (devicefields.Input, error) {
	var b fieldBody
	if err := kit.Bind(r, &b); err != nil {
		return devicefields.Input{}, refusal(http.StatusBadRequest, "bad_body", "The body must be a JSON object with the field")
	}
	in := b.Input
	if kit.Body(r).Has("default") {
		in.Default, in.HasDefault = b.Default, true
	}
	return in, nil
}

// create answers POST /api/device-fields. Audit entry
// device_field_created.
func (h *handlers) create(w http.ResponseWriter, r *http.Request) {
	v := ViewerOf(h.d, r)
	in, err := readField(r)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	org := ""
	if in.OrgID != nil {
		org = strings.TrimSpace(*in.OrgID)
	}
	if !v.Manages(org) {
		kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "api_errors.device_field_forbidden", nil), "device_field_forbidden")
		return
	}
	if org != "" && !h.orgExists(r.Context(), org) {
		h.refuse(w, r, refusal(http.StatusBadRequest, "unknown_org", "No such organization"))
		return
	}
	f, err := h.fields.Create(r.Context(), in)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	_ = h.d.LogAction(r, "device_field_created", fmt.Sprintf("Device field %q (%s, %s) created%s", f.Key, f.Label, f.Type, orgNote(f.OrgID)))
	kit.JSON(w, r, http.StatusCreated, map[string]any{"success": true, "data": map[string]any{"field": fieldAnswer{Field: f, CanManage: true}}})
}

func orgNote(org string) string {
	if org == "" {
		return ""
	}
	return " for organization " + org
}

// orgExists reports whether the organization is stored.
func (h *handlers) orgExists(ctx context.Context, org string) bool {
	var n int
	if err := h.d.Store.QueryRow(ctx, `SELECT COUNT(*) FROM organizations WHERE id = ?`, org).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

// update answers PATCH /api/device-fields/{id}. Audit entry
// device_field_changed with what changed.
func (h *handlers) update(w http.ResponseWriter, r *http.Request) {
	v := ViewerOf(h.d, r)
	f, err := h.fieldOfPath(r, v)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	if !v.Manages(f.OrgID) {
		kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "api_errors.device_field_forbidden", nil), "device_field_forbidden")
		return
	}
	in, err := readField(r)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	in.Unseen = !v.Restricted
	change, err := h.fields.Update(r.Context(), f.ID, in)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	if what := describeChange(change); what != "" {
		_ = h.d.LogAction(r, "device_field_changed", fmt.Sprintf("Device field %q changed: %s", f.Key, what))
	}
	kit.OK(w, r, map[string]any{"field": fieldAnswer{Field: change.After, CanManage: true}, "converted": change.Converted})
}

// describeChange names what a change changed, for the audit log. A
// restricted field's default value is not named.
func describeChange(c *devicefields.Change) string {
	a, b := c.Before, c.After
	var parts []string
	if a.Label != b.Label {
		parts = append(parts, fmt.Sprintf("label %q to %q", a.Label, b.Label))
	}
	if a.Type != b.Type {
		parts = append(parts, fmt.Sprintf("type %s to %s (%d values converted)", a.Type, b.Type, c.Converted))
	}
	if a.Help != b.Help {
		parts = append(parts, "help text")
	}
	if a.DefaultStored() != b.DefaultStored() {
		if a.Restricted || b.Restricted {
			parts = append(parts, "default value")
		} else {
			parts = append(parts, fmt.Sprintf("default value %q to %q", a.Text(a.DefaultStored()), b.Text(b.DefaultStored())))
		}
	}
	flag := func(name string, was, is bool) {
		if was != is {
			parts = append(parts, fmt.Sprintf("%s %t to %t", name, was, is))
		}
	}
	flag("required", a.Required, b.Required)
	flag("restricted", a.Restricted, b.Restricted)
	flag("personal data", a.Personal, b.Personal)
	flag("several values", a.Multiple, b.Multiple)
	if choiceLabels(a) != choiceLabels(b) {
		parts = append(parts, fmt.Sprintf("list %s to %s", choiceLabels(a), choiceLabels(b)))
	}
	return strings.Join(parts, ", ")
}

func choiceLabels(f *devicefields.Field) string {
	labels := make([]string, len(f.Choices))
	for i, c := range f.Choices {
		labels[i] = c.Label
	}
	return "[" + strings.Join(labels, devicefields.ChoiceSeparator+" ") + "]"
}

// remove answers DELETE /api/device-fields/{id}. When devices have a
// value of the field it needs ?confirm=true, else 409
// device_field_has_values with the count. Audit entry
// device_field_deleted with the count.
func (h *handlers) remove(w http.ResponseWriter, r *http.Request) {
	v := ViewerOf(h.d, r)
	f, err := h.fieldOfPath(r, v)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	if !v.Manages(f.OrgID) {
		kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "api_errors.device_field_forbidden", nil), "device_field_forbidden")
		return
	}
	// A field an integration keeps is refused before its values are
	// counted: confirming wouldn't help
	if h.fields.Kept(r.Context(), h.d.Store, f) {
		_, _, err := h.fields.Delete(r.Context(), f.ID)
		h.refuse(w, r, err)
		return
	}
	if r.URL.Query().Get("confirm") != "true" {
		n, err := h.fields.CountValues(r.Context(), f.ID)
		if err != nil {
			h.refuse(w, r, err)
			return
		}
		if n > 0 {
			h.refuse(w, r, &devicefields.Refusal{Status: http.StatusConflict, Code: "has_values", Count: n,
				English: fmt.Sprintf("%d devices have a value of this field; delete with confirm=true to delete them too", n)})
			return
		}
	}
	_, n, err := h.fields.Delete(r.Context(), f.ID)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	_ = h.d.LogAction(r, "device_field_deleted", fmt.Sprintf("Device field %q (%s) deleted with the values of %d device(s)%s", f.Key, f.Label, n, orgNote(f.OrgID)))
	kit.OK(w, r, map[string]any{"deleted": f.ID, "values": n})
}

type orderBody struct {
	OrgID string  `json:"org_id"`
	IDs   []int64 `json:"ids"`
}

// reorder answers PUT /api/device-fields/order {org_id, ids}. Audit entry
// device_fields_reordered.
func (h *handlers) reorder(w http.ResponseWriter, r *http.Request) {
	v := ViewerOf(h.d, r)
	var b orderBody
	if err := kit.Bind(r, &b); err != nil {
		h.refuse(w, r, refusal(http.StatusBadRequest, "bad_order", "The order must name every field of the scope once"))
		return
	}
	b.OrgID = strings.TrimSpace(b.OrgID)
	if !v.Manages(b.OrgID) {
		kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "api_errors.device_field_forbidden", nil), "device_field_forbidden")
		return
	}
	if err := h.fields.Reorder(r.Context(), b.OrgID, b.IDs); err != nil {
		h.refuse(w, r, err)
		return
	}
	_ = h.d.LogAction(r, "device_fields_reordered", "Device fields reordered"+orgNote(b.OrgID))
	h.list(w, r)
}

// visibleDevices is every device the account may see, by id.
func (h *handlers) visibleDevices(r *http.Request) (map[string]*goapi.Object, []string, error) {
	devices := h.d.Backend.GetAllDevices(r.Context(), goapi.DeviceFilters{})
	scope, err := h.d.DeviceGroups.DeviceScopeForUser(r.Context(), kit.User(r), devices)
	if err != nil {
		return nil, nil, err
	}
	devices = access.FilterByScope(devices, scope, func(o *goapi.Object) string { return o.Str("id") })
	byID := make(map[string]*goapi.Object, len(devices))
	ids := make([]string, 0, len(devices))
	for _, d := range devices {
		id := d.Str("id")
		if id == "" || strings.HasPrefix(id, "rt_") {
			continue
		}
		byID[id] = d
		ids = append(ids, id)
	}
	return byID, ids, nil
}

// deviceOfPath is the device of the path, if the account sees it: 404
// device_not_found for one that doesn't exist and one out of scope.
func (h *handlers) deviceOfPath(r *http.Request) (string, error) {
	id := r.PathValue("id")
	device := h.d.Backend.GetDeviceByID(r.Context(), id, false)
	if device == nil || strings.HasPrefix(id, "rt_") {
		return "", refusal(http.StatusNotFound, "device_not_found", "No such device")
	}
	ok, err := h.d.DeviceGroups.UserCanAccessDevice(r.Context(), kit.User(r), device)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", refusal(http.StatusNotFound, "device_not_found", "No such device")
	}
	return id, nil
}

// deviceField is a field of a device's card: the definition, the stored
// value, and the value the device has (the stored one, else the default).
type deviceField struct {
	*devicefields.Field
	Value    any             `json:"value"`
	Stored   bool            `json:"stored"`
	Updated  httpx.MilliTime `json:"updated_at,omitempty"`
	CanEdit  bool            `json:"can_edit"`
	Personal bool            `json:"personal"`
}

// deviceFields are the fields of one device the viewer sees, in order.
func (h *handlers) deviceFields(ctx context.Context, v *devicefields.Viewer, id string) ([]deviceField, error) {
	all, err := h.fields.Fields(ctx)
	if err != nil {
		return nil, err
	}
	devicefields.SortFields(all)
	orgs := devicefields.DeviceOrgs(ctx, h.d.Store, []string{id})[id]
	var fields []*devicefields.Field
	for _, f := range devicefields.Visible(all, v) {
		if f.OrgID == "" || orgs[f.OrgID] {
			fields = append(fields, f)
		}
	}
	stored, err := h.fields.StoredValues(ctx, fields, []string{id})
	if err != nil {
		return nil, err
	}
	out := []deviceField{}
	for _, f := range fields {
		df := deviceField{Field: f, Value: f.Value(f.DefaultStored()), CanEdit: v.Edit, Personal: f.Personal}
		if s, ok := stored[id][f.ID]; ok {
			df.Value, df.Stored, df.Updated = f.Value(s.Value), true, httpx.MilliTime(s.UpdatedMS)
		}
		out = append(out, df)
	}
	return out, nil
}

// device answers GET /api/devices/{id}/fields.
func (h *handlers) device(w http.ResponseWriter, r *http.Request) {
	id, err := h.deviceOfPath(r)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	fields, err := h.deviceFields(r.Context(), ViewerOf(h.d, r), id)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	kit.OK(w, r, map[string]any{"device_id": id, "fields": fields})
}

type setBody struct {
	Values map[string]any `json:"values"`
}

// setDevice answers PUT /api/devices/{id}/fields {values: {key: value}}:
// each named field is set, or cleared by null or "". Every value is
// checked first; one that doesn't fit refuses the whole request. A
// required field can't be cleared. One audit entry per changed value.
func (h *handlers) setDevice(w http.ResponseWriter, r *http.Request) {
	id, err := h.deviceOfPath(r)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	var b setBody
	if err := kit.Bind(r, &b); err != nil || b.Values == nil {
		h.refuse(w, r, refusal(http.StatusBadRequest, "bad_body", "The body must be {\"values\": {key: value}}"))
		return
	}
	v := ViewerOf(h.d, r)
	all, err := h.fields.Fields(r.Context())
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	visible := devicefields.Visible(all, v)
	orgs := devicefields.DeviceOrgs(r.Context(), h.d.Store, []string{id})[id]
	var sets []devicefields.Set
	for _, key := range sortedKeys(b.Values) {
		f := devicefields.ForDevice(visible, key, orgs)
		if f == nil {
			h.refuse(w, r, unknownKey(key))
			return
		}
		p, err := f.Parse(b.Values[key])
		if err != nil {
			h.refuse(w, r, err)
			return
		}
		if p.Empty && f.Required {
			h.refuse(w, r, required(f))
			return
		}
		sets = append(sets, devicefields.Set{Field: f, DeviceID: id, Value: p})
	}
	if !h.maySet(w, r, sets) {
		return
	}
	changed, err := h.fields.Write(r.Context(), sets, kit.UserID(r))
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	h.auditValues(r, changed)
	fields, err := h.deviceFields(r.Context(), v, id)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	kit.OK(w, r, map[string]any{"device_id": id, "fields": fields, "changed": len(changed)})
}

// maySet reports whether the account may set the values: not when a device
// leaves a field group closed to the account with them
// (devicegroups.MaySetFields). It answers a refusal or a failure itself.
func (h *handlers) maySet(w http.ResponseWriter, r *http.Request, sets []devicefields.Set) bool {
	may, err := h.d.DeviceGroups.MaySetFields(r.Context(), kit.User(r), sets)
	if err != nil {
		h.refuse(w, r, err)
		return false
	}
	if !may {
		kit.Fail(w, r, http.StatusForbidden, kit.T(r, "errors.no_permission", nil))
	}
	return may
}

func unknownKey(key string) error {
	return &devicefields.Refusal{Status: http.StatusBadRequest, Code: "unknown_field", Key: key, English: "No device field has the key " + key}
}

func required(f *devicefields.Field) error {
	return &devicefields.Refusal{Status: http.StatusBadRequest, Code: "required", Key: f.Key, English: f.Label + " is required and can't be cleared"}
}

// auditValues writes one audit entry per changed value, with the old and
// the new value; a restricted field's entry says only that it changed.
func (h *handlers) auditValues(r *http.Request, changed []devicefields.Changed) {
	for _, c := range changed {
		f := c.Field
		var details string
		if f.Restricted {
			details = fmt.Sprintf("Device field %q of device %s changed (restricted field, values not logged)", f.Key, c.DeviceID)
		} else {
			details = fmt.Sprintf("Device field %q of device %s: %q to %q", f.Key, c.DeviceID, f.Text(c.Old), f.Text(c.New))
		}
		_ = h.d.LogAction(kit.ForDevice(r, c.DeviceID), "device_field_value_changed", details)
	}
}

type bulkBody struct {
	Devices []string `json:"devices"`
	Key     string   `json:"key"`
	Value   any      `json:"value"`
	Clear   bool     `json:"clear"`
}

// MaxBulk is the most devices one bulk change names.
const MaxBulk = 10000

// bulk answers POST /api/device-fields/bulk {devices, key, value} (or
// clear: true): one field is set or cleared on every device of the list.
// Every device must be one the account sees (else 404
// device_field_device_not_found naming it); devices outside the field's
// organization are skipped and listed. A body with neither value nor
// clear: true is refused.
func (h *handlers) bulk(w http.ResponseWriter, r *http.Request) {
	var b bulkBody
	if err := kit.Bind(r, &b); err != nil || len(b.Devices) == 0 || b.Key == "" || (!b.Clear && !kit.Body(r).Has("value")) {
		h.refuse(w, r, refusal(http.StatusBadRequest, "bad_body", "The body must name devices, a key and a value (or clear: true)"))
		return
	}
	if len(b.Devices) > MaxBulk {
		h.refuse(w, r, refusal(http.StatusBadRequest, "too_many_devices", fmt.Sprintf("A bulk change names at most %d devices", MaxBulk)))
		return
	}
	v := ViewerOf(h.d, r)
	all, err := h.fields.Fields(r.Context())
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	// fields of several organizations can share the key: each device gets
	// the one of its organization
	key := strings.TrimSpace(b.Key)
	var fields []*devicefields.Field
	for _, f := range devicefields.Visible(all, v) {
		if f.Key == key {
			fields = append(fields, f)
		}
	}
	if len(fields) == 0 {
		h.refuse(w, r, unknownKey(b.Key))
		return
	}
	value := b.Value
	if b.Clear {
		value = nil
	}
	parsed := map[int64]devicefields.Parsed{}
	for _, f := range fields {
		p, err := f.Parse(value)
		if err != nil {
			h.refuse(w, r, err)
			return
		}
		if p.Empty && f.Required {
			h.refuse(w, r, required(f))
			return
		}
		parsed[f.ID] = p
	}
	byID, _, err := h.visibleDevices(r)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	ids := unique(b.Devices)
	for _, id := range ids {
		if byID[id] == nil {
			ref := &devicefields.Refusal{Status: http.StatusNotFound, Code: "device_not_found", Key: id, English: "No such device: " + id}
			h.refuse(w, r, ref)
			return
		}
	}
	var orgs map[string]map[string]bool
	if len(fields) > 1 || fields[0].OrgID != "" {
		orgs = devicefields.DeviceOrgs(r.Context(), h.d.Store, ids)
	}
	skipped := []string{}
	var sets []devicefields.Set
	for _, id := range ids {
		f := devicefields.ForDevice(fields, key, orgs[id])
		if f == nil {
			skipped = append(skipped, id)
			continue
		}
		sets = append(sets, devicefields.Set{Field: f, DeviceID: id, Value: parsed[f.ID]})
	}
	if !h.maySet(w, r, sets) {
		return
	}
	changed, err := h.fields.Write(r.Context(), sets, kit.UserID(r))
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	h.auditValues(r, changed)
	kit.OK(w, r, map[string]any{"key": key, "changed": len(changed), "unchanged": len(sets) - len(changed), "skipped": skipped})
}

func unique(list []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, s := range list {
		s = strings.TrimSpace(s)
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// valuesRow is one device's values.
type valuesRow struct {
	DeviceID string         `json:"device_id"`
	Values   map[string]any `json:"values"`
}

// values answers GET /api/device-fields/values: the values of the fields
// the account sees, for the devices it names (device, repeated, or
// devices, separated by commas) or every device it sees, kept to those
// that meet the filter (f, repeated: key:op:value). Devices without any
// value are listed with empty values.
func (h *handlers) values(w http.ResponseWriter, r *http.Request) {
	v := ViewerOf(h.d, r)
	q := r.URL.Query()
	conds, err := devicefields.ParseConditions(q["f"])
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	byID, ids, err := h.visibleDevices(r)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	var named []string
	for _, d := range q["device"] {
		named = append(named, d)
	}
	for _, list := range q["devices"] {
		named = append(named, strings.Split(list, ",")...)
	}
	if named = unique(named); len(named) > 0 {
		for _, id := range named {
			if byID[id] == nil {
				h.refuse(w, r, &devicefields.Refusal{Status: http.StatusNotFound, Code: "device_not_found", Key: id, English: "No such device: " + id})
				return
			}
		}
		ids = named
	}
	ids, err = h.fields.Match(r.Context(), v, conds, ids)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	values, fields, err := h.fields.Values(r.Context(), v, ids)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	keys := make([]string, 0, len(fields))
	for _, f := range fields {
		keys = append(keys, f.Key)
	}
	rows := make([]valuesRow, 0, len(ids))
	for _, id := range ids {
		m := values[id]
		if m == nil {
			m = map[string]any{}
		}
		rows = append(rows, valuesRow{DeviceID: id, Values: m})
	}
	kit.OK(w, r, map[string]any{"keys": keys, "devices": rows, "total": len(rows)})
}
