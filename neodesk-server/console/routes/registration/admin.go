package registration

import (
	"fmt"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/admintoken"
	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicegroups"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/qs"
	"github.com/neodeskapp/neodesk/neodesk-server/console/registrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
)

// The registration list for people with enrollment.approve.

// serverError is the 500 of the people's routes, in the request's
// language.
func (h *handlers) serverError(w http.ResponseWriter, r *http.Request, what string, err error) {
	h.log.Error(what, err)
	kit.JSON(w, r, http.StatusInternalServerError, goapi.NewObject("success", false, "error", kit.T(r, "errors.server_error", nil)))
}

// failure is the group's error answer: {"success":false,"error":message}.
func failure(w http.ResponseWriter, r *http.Request, status int, message any) {
	kit.JSON(w, r, status, goapi.NewObject("success", false, "error", message))
}

// registrationID is parseInt(req.params.id, 10). ok is false when that is
// no id a row can have: no number, below 1, or above the largest integer
// the column holds. Such an id finds no registration on either database.
func registrationID(r *http.Request) (id jsbind.Value, ok bool) {
	n, ok := jsreq.ParseInt(r.PathValue("id"))
	if !ok || n < 1 || n > math.MaxInt32 {
		return jsbind.Value{}, false
	}
	return jsbind.Number(n), true
}

// audit writes an entry as these routes did: the account of the session
// (0 without one, BUGS AL7), the address getClientIp found, and errors
// ignored.
func (h *handlers) audit(r *http.Request, action, details string) {
	var id int64
	if user := kit.User(r); user != nil {
		id = user.ID
	}
	ip := kit.KnownIP(r)
	if err := h.d.Audit.WriteEntry(r.Context(), auditlog.Entry{UserID: &id, Action: action, Details: &details, IP: &ip}); err != nil {
		h.log.Debug("Audit entry not written:", err.Error())
	}
}

// listPageSize is the most registrations one page of the list holds, and
// the page size when the request names none.
const listPageSize = 500

// list answers GET /api/registrations?status=&search=&limit=&offset=: one
// page of the registrations the filters keep, newest first, at most
// listPageSize of them, after offset skipped ones; total counts the
// registrations of every page.
func (h *handlers) list(w http.ResponseWriter, r *http.Request) {
	query := qs.Of(r)
	filters := registrations.Filters{Limit: listPageSize}
	for _, filter := range []struct {
		name string
		into *string
	}{{"status", &filters.Status}, {"search", &filters.Search}} {
		text, _, err := qs.Text(query, filter.name)
		if err != nil {
			kit.FailText(w, r, http.StatusBadRequest, "Invalid "+filter.name)
			return
		}
		*filter.into = text
	}
	if n, ok := jsreq.ParseInt(jsreq.Query(r, "limit")); ok && n >= 1 && n < listPageSize {
		filters.Limit = int(n)
	}
	if n, ok := jsreq.ParseInt(jsreq.Query(r, "offset")); ok && n >= 1 && n <= math.MaxInt32 {
		filters.Offset = int(n)
	}
	rows, total, err := h.regs.List(r.Context(), filters)
	if err != nil {
		h.serverError(w, r, "Get registrations error:", err)
		return
	}
	if err := h.markExisting(r, rows); err != nil {
		h.serverError(w, r, "Get registrations error:", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, goapi.NewObject("success", true, "data", rows, "total", total))
}

// markExisting gives each waiting registration whose device id is already
// a device of the server, also a deleted one, the field existing_device
// (existingDevice). Approving such a registration moves and renames that
// device, so the page marks it and asks again. The devices are read once,
// and only when a waiting registration names a device id.
func (h *handlers) markExisting(r *http.Request, rows []*goapi.Object) error {
	waiting := false
	for _, row := range rows {
		if row != nil && row.Get("status") == "pending" && goapi.Truthy(row.Get("device_id")) {
			waiting = true
			break
		}
	}
	if !waiting {
		return nil
	}
	ctx := r.Context()
	devices := h.d.Backend.GetAllDevices(ctx, goapi.DeviceFilters{IncludeDeleted: true})
	byID := make(map[string]*goapi.Object, len(devices))
	for _, device := range devices {
		if device != nil {
			byID[jsreq.String(device.Get("id"))] = device
		}
	}
	scope, err := h.d.DeviceGroups.LimitedScope(ctx, kit.User(r), func() []*goapi.Object { return devices })
	if err != nil {
		return fmt.Errorf("device scope: %w", err)
	}
	for _, row := range rows {
		if row == nil || row.Get("status") != "pending" || !goapi.Truthy(row.Get("device_id")) {
			continue
		}
		id := jsreq.String(row.Get("device_id"))
		if device := byID[id]; device != nil {
			row.Set("existing_device", existingDevice(device, scope.Has(id)))
		}
	}
	return nil
}

// existingDevice is what the registration routes say about the device a
// registration's id already names: its id, its name (display name, else
// host name, else note), whether it is deleted, and whether the approver
// may see it. For a device outside the approver's scope only the id is
// told, with in_scope false.
func existingDevice(device *goapi.Object, inScope bool) *goapi.Object {
	id := jsreq.String(device.Get("id"))
	if !inScope {
		return goapi.NewObject("id", id, "name", "", "deleted", false, "in_scope", false)
	}
	name := ""
	for _, field := range []string{"display_name", "hostname", "note"} {
		if name = jsbind.Trim(device.Str(field)); name != "" {
			break
		}
	}
	return goapi.NewObject("id", id, "name", name, "deleted", device.Bool("soft_deleted"), "in_scope", true)
}

// count answers GET /api/registrations/count: the pending LAN
// registrations plus the count the API server gives for its enrollment
// queue, read as a number (Number(count) || 0). A source that fails
// counts 0.
func (h *handlers) count(w http.ResponseWriter, r *http.Request) {
	lan, err := h.regs.PendingCount(r.Context())
	if err != nil {
		lan = 0
	}
	pending := h.d.GoAPI.GetEnrollmentPending(r.Context())
	kit.JSON(w, r, http.StatusOK, goapi.NewObject("success", true, "count", lan+countOf(pending.Get("count"))))
}

const (
	settingRichApprove = "enrollment_rich_approve"
	settingTagPicker   = "enrollment_tag_picker"
)

// enrollmentUI answers GET /api/registrations/enrollment-ui: the API
// server's enrollment mode ("open" when it does not say) and the two
// approval settings, on unless they say otherwise.
func (h *handlers) enrollmentUI(w http.ResponseWriter, r *http.Request) {
	result := h.d.GoAPI.GetEnrollmentMode(r.Context())
	var mode any = "open"
	if data, ok := result.Get("data").(*goapi.Object); ok && result.Bool("success") && goapi.Truthy(data.Get("mode")) {
		mode = data.Get("mode")
	}
	rich, err := getSetting(r.Context(), h.d.Store, settingRichApprove)
	if err != nil {
		h.serverError(w, r, "Get enrollment UI settings error:", err)
		return
	}
	tags, err := getSetting(r.Context(), h.d.Store, settingTagPicker)
	if err != nil {
		h.serverError(w, r, "Get enrollment UI settings error:", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, goapi.NewObject("success", true, "data", goapi.NewObject(
		"mode", mode,
		"rich_approve", boolSetting(rich, true),
		"tag_picker", boolSetting(tags, true),
	)))
}

// boolSetting is parseBoolSetting: the default for a setting that is
// missing or empty, else whether its text in lower case is 1, true or
// yes.
func boolSetting(v jsbind.Value, fallback bool) bool {
	if v.IsUndefined() || v.IsNull() || (v.IsString() && v.Str() == "") {
		return fallback
	}
	switch jsbind.ToLower(v.ToString()) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// one answers GET /api/registrations/{id}.
func (h *handlers) one(w http.ResponseWriter, r *http.Request) {
	id, ok := registrationID(r)
	if !ok {
		failure(w, r, http.StatusNotFound, "Registration not found")
		return
	}
	reg, err := h.regs.ByID(r.Context(), id)
	if err != nil {
		h.serverError(w, r, "Get registration error:", err)
		return
	}
	if reg == nil {
		failure(w, r, http.StatusNotFound, "Registration not found")
		return
	}
	kit.JSON(w, r, http.StatusOK, goapi.NewObject("success", true, "data", reg))
}

// approve answers PUT /api/registrations/{id}/approve with the body
// {folder_id, group_guids, display_name, tags}. The pending registration
// becomes approved with the server configuration its device polls for
// (serverConfig). Then the device goes into the folder and the device groups, and
// gets the display name and the tags; those of a device the API server
// doesn't have yet are kept until it appears (ApplyKept). A display name
// or tags that are truthy but no text, and group_guids that are no list or
// name more than one manual group, answer 400 before anything is stored, so an
// approval always has its event and its audit entry. A registration whose device id is already a device, also a
// deleted one, needs confirm_existing_device true in the body: without it
// the route answers 409 with code existing_device and the device
// (existingDevice) before anything is stored.
func (h *handlers) approve(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := registrationID(r)
	if !ok {
		failure(w, r, http.StatusNotFound, "Registration not found")
		return
	}
	reg, err := h.regs.ByID(ctx, id)
	if err != nil {
		h.serverError(w, r, "Approve registration error:", err)
		return
	}
	if reg == nil {
		failure(w, r, http.StatusNotFound, "Registration not found")
		return
	}
	if status := reg.Get("status"); status != "pending" {
		failure(w, r, http.StatusBadRequest, "Cannot approve: status is "+jsreq.String(status))
		return
	}
	body := jsreq.Body(r)
	displayName, err := textOr(jsreq.Prop(body, "display_name"))
	if err != nil {
		failure(w, r, http.StatusBadRequest, "Invalid display_name")
		return
	}
	tags, err := textOr(jsreq.Prop(body, "tags"))
	if err != nil {
		failure(w, r, http.StatusBadRequest, "Invalid tags")
		return
	}
	groupGUIDs := jsreq.Prop(body, "group_guids")
	if !h.oneGroup(w, r, groupGUIDs) {
		return
	}
	device, allowed, err := h.knownDevice(r, reg.Get("device_id"))
	if err != nil {
		h.serverError(w, r, "Approve registration error:", err)
		return
	}
	if !allowed {
		failure(w, r, http.StatusForbidden, kit.T(r, "errors.forbidden", nil))
		return
	}
	if !h.folderOpen(w, r, reg.Get("device_id"), jsreq.Prop(body, "folder_id")) {
		return
	}
	if !h.tagsOpen(w, r, device, tags) {
		return
	}
	if device != nil && jsreq.Prop(body, "confirm_existing_device") != true {
		kit.JSON(w, r, http.StatusConflict, goapi.NewObject(
			"success", false,
			"error", kit.T(r, "registrations.approve_existing_refused", nil),
			"code", "existing_device",
			"existing_device", existingDevice(device, true),
		))
		return
	}
	cfg := h.serverConfig(r)
	approvedBy := "admin"
	if user := kit.User(r); user != nil && user.Username != "" {
		approvedBy = user.Username
	}
	updated, changed, err := h.regs.Approve(ctx, id, approvedBy, cfg)
	if err != nil {
		h.serverError(w, r, "Approve registration error:", err)
		return
	}
	if !changed {
		h.lostRace(w, r, updated, "Cannot approve: status is ")
		return
	}

	var unassigned []string
	if deviceID := reg.Get("device_id"); goapi.Truthy(deviceID) {
		known, device := device, jsreq.String(deviceID)
		// Approved with an API token: its revoke dialog lists the computer
		if use := admintoken.FromRequest(r); use != nil && h.d.AdminTokens != nil {
			if err := h.d.AdminTokens.NoteAdmission(ctx, use.Token.ID, device, admintoken.AdmittedByApproval); err != nil {
				h.log.Error("Note the approval with an API token:", err)
			}
		}
		if err := h.assignFolder(r, device, jsreq.Prop(body, "folder_id")); err != nil {
			h.log.Error("Assign folder on LAN approve:", err)
			unassigned = append(unassigned, "folder")
		}
		if err := h.applyGroups(r, device, groupGUIDs); err != nil {
			h.log.Error("Assign groups on LAN approve:", err)
			unassigned = append(unassigned, "device groups")
		}
		unassigned = append(unassigned, h.giveFields(r, known, device, jsbind.Trim(displayName), tags)...)
	}

	h.publish(goapi.NewObject(
		"type", "registration_changed",
		"registration", goapi.NewObject(
			"source", "lan",
			"id", id.ToNumber(),
			"device_id", reg.Get("device_id"),
			"hostname", reg.Get("hostname"),
			"platform", reg.Get("platform"),
			"status", "approved",
		),
		"timestamp", httpx.ISOTime(h.now()),
	))
	h.audit(kit.ForDevice(r, jsreq.String(reg.Get("device_id"))), "registration_approved", "Approved registration for device "+jsreq.String(reg.Get("device_id"))+" ("+jsreq.String(reg.Get("hostname"))+")")
	if len(unassigned) > 0 {
		kit.JSON(w, r, http.StatusInternalServerError, goapi.NewObject("success", false, "error", unassignedMessage(unassigned), "data", nullable(updated)))
		return
	}
	kit.JSON(w, r, http.StatusOK, goapi.NewObject("success", true, "data", nullable(updated)))
}

// unassignedMessage is the answer to an approval that was stored while
// the folder, the device groups, the name or the tags (parts) could not
// be assigned.
func unassignedMessage(parts []string) string {
	return "Approved, but the " + strings.Join(parts, " and ") + " could not be assigned"
}

// knownDevice returns the device the server already has under the device
// id, also a deleted one (nil for a new machine), and whether the
// approver may approve a registration for the id: always for a new
// machine, and for a device only when it is in the approver's device
// scope. An approval puts that device into a folder and device groups and
// gives it a name and tags, so an approver must not reach a device
// outside its scope this way, and must confirm that it means a device in
// it (confirm_existing_device).
func (h *handlers) knownDevice(r *http.Request, deviceID any) (*goapi.Object, bool, error) {
	if !goapi.Truthy(deviceID) {
		return nil, true, nil
	}
	device, err := h.d.Backend.FindDevice(r.Context(), jsreq.String(deviceID))
	if err != nil {
		return nil, false, err
	}
	if device == nil {
		return nil, true, nil
	}
	allowed, err := h.d.DeviceGroups.UserCanAccessDevice(r.Context(), kit.User(r), device)
	return device, allowed, err
}

// nullable is a row for JSON: null when there is none.
func nullable(row *goapi.Object) any {
	if row == nil {
		return nil
	}
	return row
}

// serverConfig is the configuration an approved device polls for: the
// console's address and the signal server's (approvalAddresses) and the
// server's key. Its device token is issued when the device polls
// (deviceToken).
func (h *handlers) serverConfig(r *http.Request) registrations.ServerConfig {
	protocol := "http"
	port := 0
	if h.d.Config != nil {
		if h.d.Config.HTTPS {
			protocol = "https"
		}
		port = h.d.Config.Port
	}
	var key, publicID string
	if h.d.ServerInfo != nil {
		key = string(h.d.ServerInfo.ResolvePublicKey(r.Context()))
		publicID = h.d.ServerInfo.ReadPublicEndpointEnv().PublicServerID
	}
	consoleURL, serverAddress := approvalAddresses(protocol, port, r.Host, publicID)
	return registrations.ServerConfig{
		ConsoleURL:    consoleURL,
		ServerAddress: serverAddress,
		ServerKey:     key,
	}
}

// approvalAddresses are the console's address and the signal server's an
// approved device is given. The host is the public ID server setting's
// when there is one, else the one of the Host header the approver's
// request had, else localhost; an IPv6 address keeps its brackets. The
// console's address has the console's port; the signal server's has the
// setting's port, else 21116.
func approvalAddresses(protocol string, port int, requestHost, publicID string) (consoleURL, serverAddress string) {
	host, signalPort := splitHost(publicID)
	if host == "" {
		host, _ = splitHost(requestHost)
		signalPort = ""
	}
	if host == "" {
		host = "localhost"
	}
	if signalPort == "" {
		signalPort = "21116"
	}
	return protocol + "://" + net.JoinHostPort(host, strconv.Itoa(port)), net.JoinHostPort(host, signalPort)
}

// splitHost takes "host:port", "[v6]:port", "[v6]" or "host" apart.
func splitHost(s string) (host, port string) {
	s = jsbind.Trim(s)
	if h, p, err := net.SplitHostPort(s); err == nil {
		return h, p
	}
	return strings.TrimSuffix(strings.TrimPrefix(s, "["), "]"), ""
}

// folderOpen reports whether an approval may put the device into the
// folder of the body: no folder (what assignFolder leaves alone), or one
// that is there and open to the approver for putting devices into it
// (access.GroupRightsForUser), as an invite and a move ask. A device that
// is in a folder already has to be one the approver may take out of it.
// folderOpen answers 404 for a folder that is not there, 403 for a closed
// one, and then returns false.
func (h *handlers) folderOpen(w http.ResponseWriter, r *http.Request, deviceID, folderID any) bool {
	n, ok := jsreq.ParseInt(folderID)
	if !ok || !(n > 0) {
		return true
	}
	ctx := r.Context()
	var folder *goapi.Object
	var err error
	if n <= math.MaxInt32 {
		folder, err = h.d.DeviceGroups.FolderByID(ctx, jsbind.Number(n))
	}
	if err != nil {
		h.serverError(w, r, "Approve registration error:", err)
		return false
	}
	if folder == nil {
		failure(w, r, http.StatusNotFound, kit.T(r, "folders.not_found", nil))
		return false
	}
	group, err := h.d.Access.DeviceGroupByGUID(ctx, access.FolderGroupGUID(int64(n)))
	var rights access.GroupRights
	if err == nil {
		rights, err = h.d.Access.GroupRightsForUser(ctx, devicegroups.ScopeUser(kit.User(r)), group)
	}
	may := rights.Change
	if err == nil && may && goapi.Truthy(deviceID) {
		may, err = h.d.DeviceGroups.MayTakeFromFolder(ctx, kit.User(r), jsreq.String(deviceID))
	}
	if err != nil {
		h.serverError(w, r, "Approve registration error:", err)
		return false
	}
	if !may {
		failure(w, r, http.StatusForbidden, kit.T(r, "errors.no_permission", nil))
		return false
	}
	return true
}

// assignFolder puts the device into the folder parseInt(folderID, 10)
// names when that is a number above 0, and returns why it could not.
func (h *handlers) assignFolder(r *http.Request, deviceID string, folderID any) error {
	n, ok := jsreq.ParseInt(folderID)
	if !ok || !(n > 0) {
		return nil
	}
	return h.d.DeviceGroups.AssignDeviceToFolder(r.Context(), jsbind.String(deviceID), jsbind.Number(n))
}

// tagsOpen reports whether an approval may give the device it has already
// (nil for none) the tags, a text split at commas: not when it leaves a tag
// group closed to the approver with them (devicegroups.MayRetag). No tags
// change nothing. It answers a refusal or a failure itself.
func (h *handlers) tagsOpen(w http.ResponseWriter, r *http.Request, device *goapi.Object, tags string) bool {
	if device == nil || strings.Trim(tags, ", ") == "" {
		return true
	}
	mayRetag, err := h.d.DeviceGroups.MayRetag(r.Context(), kit.User(r))
	may := false
	if err == nil {
		may, err = mayRetag(device, strings.Split(tags, ","))
	}
	if err != nil {
		h.serverError(w, r, "Approve registration error:", err)
		return false
	}
	if !may {
		failure(w, r, http.StatusForbidden, kit.T(r, "errors.no_permission", nil))
	}
	return may
}

// giveFields gives the approved device the display name and the tags of a
// text list split at commas: at once when the API server has the device
// (known), else when it appears (ApplyKept). It returns the names of the
// parts that could not be saved.
func (h *handlers) giveFields(r *http.Request, known *goapi.Object, deviceID, displayName, tags string) []string {
	ctx := r.Context()
	f := registrations.Fields{DisplayName: displayName, Replace: known != nil}
	for _, tag := range strings.Split(tags, ",") {
		if tag = jsbind.Trim(tag); tag != "" {
			f.Tags = append(f.Tags, tag)
		}
	}
	var parts []string
	if f.DisplayName != "" {
		parts = append(parts, "name")
	}
	if len(f.Tags) > 0 {
		parts = append(parts, "tags")
	}
	if len(parts) == 0 {
		return nil
	}
	if known != nil && !known.Bool("soft_deleted") {
		return applyFields(ctx, h.d, known, deviceID, f)
	}
	if err := h.regs.KeepFields(ctx, deviceID, f); err != nil {
		h.log.Error("Keep the name and tags on LAN approve:", err)
		return parts
	}
	return nil
}

// reject answers PUT /api/registrations/{id}/reject with the body
// {reason}, cut to 500 UTF-16 units. A reason that is truthy but no text
// is the 500 of a TypeError, before the registration is looked up.
func (h *handlers) reject(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	reason, err := textOr(jsreq.Prop(jsreq.Body(r), "reason"))
	if err != nil {
		h.serverError(w, r, "Reject registration error:", err)
		return
	}
	reason = cut(reason, 500)
	id, ok := registrationID(r)
	if !ok {
		failure(w, r, http.StatusNotFound, "Registration not found")
		return
	}
	reg, err := h.regs.ByID(ctx, id)
	if err != nil {
		h.serverError(w, r, "Reject registration error:", err)
		return
	}
	if reg == nil {
		failure(w, r, http.StatusNotFound, "Registration not found")
		return
	}
	if status := reg.Get("status"); status != "pending" {
		failure(w, r, http.StatusBadRequest, "Cannot reject: status is "+jsreq.String(status))
		return
	}
	updated, changed, err := h.regs.Reject(ctx, id, reason)
	if err != nil {
		h.serverError(w, r, "Reject registration error:", err)
		return
	}
	if !changed {
		h.lostRace(w, r, updated, "Cannot reject: status is ")
		return
	}
	h.audit(kit.ForDevice(r, jsreq.String(reg.Get("device_id"))), "registration_rejected", "Rejected registration for device "+jsreq.String(reg.Get("device_id"))+" ("+jsreq.String(reg.Get("hostname"))+"): "+reason)
	kit.JSON(w, r, http.StatusOK, goapi.NewObject("success", true, "data", nullable(updated)))
}

// lostRace answers an approval or a rejection whose registration stopped
// being pending after the route read it (another approver was first) as
// one that was not pending: 400 with its status now, 404 when it is gone.
func (h *handlers) lostRace(w http.ResponseWriter, r *http.Request, row *goapi.Object, message string) {
	if row == nil {
		failure(w, r, http.StatusNotFound, "Registration not found")
		return
	}
	failure(w, r, http.StatusBadRequest, message+jsreq.String(row.Get("status")))
}

// remove answers DELETE /api/registrations/{id}.
func (h *handlers) remove(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, ok := registrationID(r)
	if !ok {
		failure(w, r, http.StatusNotFound, "Registration not found")
		return
	}
	reg, err := h.regs.ByID(ctx, id)
	if err != nil {
		h.serverError(w, r, "Delete registration error:", err)
		return
	}
	if reg == nil {
		failure(w, r, http.StatusNotFound, "Registration not found")
		return
	}
	if _, err := h.regs.Delete(ctx, id); err != nil {
		h.serverError(w, r, "Delete registration error:", err)
		return
	}
	if err := h.regs.ForgetFields(ctx, jsreq.String(reg.Get("device_id"))); err != nil {
		h.log.Error("Forget the name and tags of a deleted registration:", err)
	}
	kit.JSON(w, r, http.StatusOK, goapi.NewObject("success", true))
}
