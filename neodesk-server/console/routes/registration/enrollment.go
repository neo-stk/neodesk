package registration

import (
	"errors"
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicegroups"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/qs"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
)

// The API server's enrollment queue, passed on with the console's own
// steps around an approval: the folder, the device groups, the audit log.

// enrollmentPending answers GET /api/enrollment/pending with what the
// API client returned.
func (h *handlers) enrollmentPending(w http.ResponseWriter, r *http.Request) {
	pending := h.d.GoAPI.GetEnrollmentPending(r.Context())
	// The API answered as the bridge, so it put the date on every former ID.
	// An account that may not hand an ID on sees only that an administrator has
	// to approve the request, never the date.
	if !access.UnlimitedFormerID(kit.Access(r).Role) {
		if list, ok := pending.Get("data").([]any); ok {
			for _, it := range list {
				switch m := it.(type) {
				case *goapi.Object:
					if v, _ := m.Get("former_until").(string); v != "" {
						m.Delete("former_until")
						m.Set("former_needs_admin", true)
					}
				case map[string]any:
					if v, _ := m["former_until"].(string); v != "" {
						delete(m, "former_until")
						m["former_needs_admin"] = true
					}
				}
			}
		}
	}
	kit.JSON(w, r, http.StatusOK, pending)
}

// enrollmentHistory answers GET /api/enrollment/history?status=. A status
// that is no text (a list, an object) asks for every decision.
func (h *handlers) enrollmentHistory(w http.ResponseWriter, r *http.Request) {
	status, _, _ := qs.Text(qs.Of(r), "status")
	kit.JSON(w, r, http.StatusOK, h.d.GoAPI.GetEnrollmentHistory(r.Context(), status))
}

// enrollmentApprove answers POST /api/enrollment/approve/{id} with the
// body {display_name, sync_mode, tags, folder_id, group_guids, service_key}: the API
// server approves, and when it says it did, the device goes into the
// folder and the device groups and the approval is audited. The answer is
// the API client's, or 500 {success: false, error, data} when the folder
// or the device groups could not be assigned. A sync_mode that is no
// text, and group_guids that are no list of text or name more than one
// manual group, answer 400 before the API server is asked.
func (h *handlers) enrollmentApprove(w http.ResponseWriter, r *http.Request) {
	deviceID := r.PathValue("id")
	body := jsreq.Body(r)
	field := func(name string) any { return jsreq.Prop(body, name) }
	syncMode, groupGUIDs := field("sync_mode"), field("group_guids")
	mode, guids, problem := approvalFields(syncMode, groupGUIDs)
	if problem != "" {
		failure(w, r, http.StatusBadRequest, problem)
		return
	}
	if !h.oneGroup(w, r, groupGUIDs) {
		return
	}
	if !h.folderOpen(w, r, deviceID, field("folder_id")) {
		return
	}
	tags := tagList(field("tags"))
	text, _ := tags.(string)
	if user := kit.User(r); text != "" && user != nil && !access.IsAdminRole(user.Role) {
		device, err := h.d.Backend.FindDevice(r.Context(), deviceID)
		if err != nil {
			h.serverError(w, r, "Approve enrollment error:", err)
			return
		}
		if !h.tagsOpen(w, r, device, text) {
			return
		}
	}
	// The fingerprint of its background service's key, approved with it
	serviceKey, _ := field("service_key").(string)
	// Handing on an ID another device had is only for an account that isn't
	// limited, and only on a deliberate confirm, the same way change-id does it
	// (the console calls the API with the bridge identity, so the check is here
	// on the signed-in account). Without allow_former_id in the body the approve
	// of a former ID comes back former_id: a limited account is told an
	// administrator must approve it, an unlimited one is shown the date and the
	// dialog re-approves with allow_former_id. So approving several never carries
	// a former ID along unseen.
	allowFormer := goapi.Truthy(field("allow_former_id"))
	unlimited := access.UnlimitedFormerID(kit.Access(r).Role)
	result := h.d.GoAPI.ApproveEnrollmentWith(r.Context(), deviceID, field("display_name"), syncMode, tags, strings.TrimSpace(serviceKey), allowFormer && unlimited)
	if !result.Bool("success") {
		if code, _ := result.Get("code").(string); code == "former_id" {
			if !unlimited {
				failure(w, r, http.StatusForbidden, kit.T(r, "registrations.former_needs_admin", nil))
				return
			}
			givenUp, _ := result.Get("given_up_at").(string)
			kit.JSON(w, r, http.StatusConflict, goapi.NewObject(
				"success", false, "code", "former_id",
				"given_up_at", givenUp,
				"error", kit.T(r, "devices.id_former", nil)))
			return
		}
	}
	var unassigned []string
	if result.Bool("success") {
		if err := h.assignFolder(r, deviceID, field("folder_id")); err != nil {
			h.log.Error("Assign device to folder error:", err)
			unassigned = append(unassigned, "folder")
		}
		if err := h.applyGroups(r, deviceID, groupGUIDs); err != nil {
			h.log.Error("Assign device groups on enrollment approve:", err)
			unassigned = append(unassigned, "device groups")
		}
		h.audit(kit.ForDevice(r, deviceID), "enrollment_approved", enrollmentApprovalDetails(deviceID, mode, guids))
	}
	if len(unassigned) > 0 {
		kit.JSON(w, r, http.StatusInternalServerError, goapi.NewObject("success", false, "error", unassignedMessage(unassigned), "data", result.Get("data")))
		return
	}
	kit.JSON(w, r, http.StatusOK, result)
}

// approvalFields reads the mode ("standard" when none is given) and the
// device groups of an enrollment approval; problem is the error to
// answer when either is of a type the web app never sends.
func approvalFields(syncMode, groupGUIDs any) (mode string, guids []string, problem string) {
	mode = "standard"
	if goapi.Truthy(syncMode) {
		s, ok := syncMode.(string)
		if !ok {
			return "", nil, "Invalid sync_mode"
		}
		mode = s
	}
	if goapi.Truthy(groupGUIDs) {
		list, ok := groupGUIDs.([]any)
		if !ok {
			return "", nil, "Invalid group_guids"
		}
		for _, item := range list {
			s, ok := item.(string)
			if !ok {
				return "", nil, "Invalid group_guids"
			}
			guids = append(guids, s)
		}
	}
	return mode, guids, ""
}

// enrollmentApprovalDetails is the audit text of an enrollment approval:
// the mode and the device groups as the body named them.
func enrollmentApprovalDetails(deviceID, mode string, guids []string) string {
	note := ""
	if len(guids) > 0 {
		note = ", groups: [" + strings.Join(guids, ", ") + "]"
	}
	return "Approved enrollment for device " + deviceID + " (mode: " + mode + note + ")"
}

// enrollmentReject answers POST /api/enrollment/reject/{id} with the body
// {ban}, which counts when it is truthy. A ban also revokes the device
// tokens the console issued for the device.
func (h *handlers) enrollmentReject(w http.ResponseWriter, r *http.Request) {
	deviceID := r.PathValue("id")
	ban := goapi.Truthy(jsreq.Prop(jsreq.Body(r), "ban"))
	result := h.d.GoAPI.RejectEnrollment(r.Context(), deviceID, ban)
	if result.Bool("success") {
		details := "Rejected enrollment for device " + deviceID
		if ban {
			details += " (banned)"
			if err := h.d.Authn.RevokeDeviceTokens(r.Context(), deviceID); err != nil {
				h.log.Error("Revoke the device tokens of a banned device:", err)
			}
		}
		h.audit(kit.ForDevice(r, deviceID), "enrollment_rejected", details)
	}
	kit.JSON(w, r, http.StatusOK, result)
}

// enrollmentClearRejection answers POST
// /api/enrollment/clear-rejection/{id}. An account that doesn't see the
// device clears only the rejection of a computer that waited, also when a ban
// made a row for it.
func (h *handlers) enrollmentClearRejection(w http.ResponseWriter, r *http.Request) {
	deviceID := r.PathValue("id")
	allowed := true
	if user := kit.User(r); user != nil && !kit.SeesEveryDevice(user.Role) {
		var err error
		if _, allowed, err = h.knownDevice(r, deviceID); err != nil {
			h.serverError(w, r, "Clear enrollment rejection error:", err)
			return
		}
	}
	clearRejection := h.d.GoAPI.ClearEnrollmentRejection
	if !allowed {
		clearRejection = h.d.GoAPI.ClearRejectionOfWaiting
	}
	result := clearRejection(r.Context(), deviceID)
	if !allowed && !result.Bool("success") {
		failure(w, r, http.StatusForbidden, kit.T(r, "errors.forbidden", nil))
		return
	}
	if result.Bool("success") {
		details := "Cleared enrollment rejection for device " + deviceID
		if goapi.Truthy(goapi.Dig(result.Get("data"), "unbanned")) {
			details += " (unbanned)"
		}
		h.audit(kit.ForDevice(r, deviceID), "enrollment_rejection_cleared", details)
	}
	kit.JSON(w, r, http.StatusOK, result)
}

// maxApprovalGroups is the most device groups an approval names.
const maxApprovalGroups = 100

var errGroupGUIDs = errors.New("Invalid group_guids")

// groupGUIDList reads the device groups of an approval: the guids of the
// right form, each once. A guid that is not text is read as String() made
// it. It fails with errGroupGUIDs for a value that is no list, for an
// entry String() throws on and for more than maxApprovalGroups guids.
func groupGUIDList(groupGUIDs any) ([]string, error) {
	if !goapi.Truthy(groupGUIDs) {
		return nil, nil
	}
	list, ok := groupGUIDs.([]any)
	if !ok {
		return nil, errGroupGUIDs
	}
	var guids []string
	seen := map[string]bool{}
	for _, item := range list {
		s, err := text(item)
		if err != nil {
			return nil, errGroupGUIDs
		}
		if !devicegroups.ValidGUID(s) || seen[s] {
			continue
		}
		seen[s] = true
		guids = append(guids, s)
	}
	if len(guids) > maxApprovalGroups {
		return nil, errGroupGUIDs
	}
	return guids, nil
}

// errDeviceHidden refuses device groups for a device the account may not
// see.
var errDeviceHidden = errors.New("the account may not see the device")

// manualGroups are the guids of the manual device groups the account may
// see, and those of them that guids names.
func (h *handlers) manualGroups(r *http.Request, guids []string) (manual []string, selected map[string]bool, err error) {
	ctx := r.Context()
	groups, err := h.d.DeviceGroups.AllDeviceGroups(ctx)
	if err != nil {
		return nil, nil, err
	}
	accessUser := h.d.DeviceGroups.UserAccessContext(ctx, kit.User(r))
	inManual := map[string]bool{}
	for _, group := range groups {
		if _, isFolder := devicegroups.FolderIDFromGroupGUID(group.Get("guid")); isFolder {
			continue
		}
		if !devicegroups.GroupAllowedForUser(group, accessUser) {
			continue
		}
		if kind := goapi.Or(devicegroups.Plain(group.Get("source_type")), "manual"); kind == "tag" || kind == devicefields.GroupSource {
			continue
		}
		guid := jsreq.String(devicegroups.Plain(group.Get("guid")))
		manual = append(manual, guid)
		inManual[guid] = true
	}
	selected = map[string]bool{}
	for _, guid := range guids {
		if inManual[guid] {
			selected[guid] = true
		}
	}
	return manual, selected, nil
}

// oneGroup checks the device groups of an approval before anything is
// approved: 400 for a value groupGUIDList refuses, and for more than one
// manual group, as a device is in one at most. It returns false when it
// answered.
func (h *handlers) oneGroup(w http.ResponseWriter, r *http.Request, groupGUIDs any) bool {
	guids, err := groupGUIDList(groupGUIDs)
	if err != nil {
		failure(w, r, http.StatusBadRequest, err.Error())
		return false
	}
	if len(guids) < 2 {
		return true
	}
	_, selected, err := h.manualGroups(r, guids)
	if err != nil {
		h.serverError(w, r, "Read the device groups of an approval error:", err)
		return false
	}
	if len(selected) > 1 {
		const key = "devices.group_one_only"
		message := kit.T(r, key, nil)
		if message == "" || message == key {
			message = "A device can belong to only one group"
		}
		failure(w, r, http.StatusBadRequest, message)
		return false
	}
	return true
}

// applyGroups is applyDeviceGroupMemberships: for a list of device group
// guids (oneGroup), the device becomes a stored member of the manual group
// the account may see that the list names, and stops being one of the
// others. A device the API server does not have yet is a
// member from its first connection on. It fails for a device the account
// may not see and for one that can't be read.
func (h *handlers) applyGroups(r *http.Request, deviceID string, groupGUIDs any) error {
	if list, _ := groupGUIDs.([]any); len(list) == 0 {
		return nil
	}
	guids, err := groupGUIDList(groupGUIDs)
	if err != nil {
		return err
	}
	ctx := r.Context()
	user := kit.User(r)
	device, err := h.d.Backend.FindDevice(ctx, deviceID)
	if err != nil {
		return err
	}
	if device != nil {
		all := h.d.Backend.GetAllDevices(ctx, goapi.DeviceFilters{})
		scoped := devicegroups.ScopeDevices([]*goapi.Object{device})
		allowed, err := h.d.Access.UserCanAccessDevice(ctx, devicegroups.ScopeUser(user), &scoped[0], devicegroups.ScopeDevices(all))
		if err != nil {
			return err
		}
		if !allowed {
			return errDeviceHidden
		}
	}
	manual, selected, err := h.manualGroups(r, guids)
	if err != nil {
		return err
	}
	for _, guid := range manual {
		if selected[guid] {
			err = h.d.DeviceGroups.AddDeviceToGroup(ctx, guid, deviceID)
		} else {
			err = h.d.DeviceGroups.RemoveDeviceFromGroup(ctx, guid, deviceID)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
