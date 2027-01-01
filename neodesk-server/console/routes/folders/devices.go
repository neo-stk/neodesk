package folders

import (
	"github.com/neodeskapp/neodesk/neodesk-server/renamed"
	"net/http"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicegroups"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
)

// notFoundDevice is the answer for a device of a list that does not
// exist: {"success":false,"error":...,"id":...}.
type notFoundDevice struct {
	Success bool   `json:"success"`
	Error   string `json:"error"`
	ID      string `json:"id"`
}

// moved is {"success":true,"data":{"count":n}}.
type moved struct {
	Success bool       `json:"success"`
	Data    movedCount `json:"data"`
}

type movedCount struct {
	Count int `json:"count"`
}

// assignDevices answers POST /api/folders/{id}/devices with {device_ids}:
// the devices go into the folder, or out of their folder for the id 0.
// Every device has to exist and be one the account may see, and the
// folder has to be open to the account, as the ones the devices are in now.
// The id of the device that was found is stored, as text, whatever JSON type
// the body gave it as.
func (h *handlers) assignDevices(w http.ResponseWriter, r *http.Request) {
	if refused := renamed.Refusal(renamed.Device, kit.Body(r).Has); refused != "" {
		kit.Fail(w, r, http.StatusBadRequest, refused)
		return
	}
	ctx := r.Context()
	id, ok := folderID(w, r)
	if !ok {
		return
	}
	list, isList := kit.Body(r).Get("device_ids").Array()
	if !isList || len(list) == 0 {
		kit.FailKey(w, r, http.StatusBadRequest, "folders.no_devices_selected")
		return
	}
	unassign := id.ToNumber() == 0
	folderName := ""
	if !unassign {
		folder, err := h.groups.FolderByID(ctx, id)
		if err != nil {
			kit.ServerError(w, r, h.log, "Assign devices error:", err)
			return
		}
		if folder == nil {
			kit.FailKey(w, r, http.StatusNotFound, "folders.not_found")
			return
		}
		if !h.mayFill(w, r, id, "Assign devices error:") {
			return
		}
		folderName = folderNameOf(folder)
	}
	ids := make([]jsbind.Value, len(list))
	devices := make([]*goapi.Object, 0, len(list))
	for i, item := range list {
		text := jsbind.Of(item).ToString()
		device := h.backend.GetDeviceByID(ctx, text, false)
		if device == nil {
			answer(w, r, http.StatusNotFound, notFoundDevice{Error: kit.T(r, "devices.not_found", nil), ID: text})
			return
		}
		ids[i] = jsbind.String(jsreq.String(plainOf(device.Get("id"))))
		devices = append(devices, device)
	}
	scope, err := h.groups.DeviceScopeForUser(ctx, kit.User(r), devices)
	if err != nil {
		kit.ServerError(w, r, h.log, "Assign devices error:", err)
		return
	}
	if scope != nil {
		for _, device := range devices {
			if !scope.Has(jsreq.String(plainOf(device.Get("id")))) {
				kit.FailKey(w, r, http.StatusForbidden, "errors.forbidden")
				return
			}
		}
	}
	names := make([]string, len(devices))
	for i, device := range devices {
		names[i] = jsreq.String(plainOf(device.Get("id")))
	}
	if !h.mayTakeOut(w, r, "Assign devices error:", names...) {
		return
	}
	target := id
	if unassign {
		target = jsbind.Null
	}
	if err := h.groups.AssignDevicesToFolder(ctx, ids, target); err != nil {
		kit.ServerError(w, r, h.log, "Assign devices error:", err)
		return
	}
	details := movedDetails("devices", folderName, unassign) + "; devices=" + strconv.Itoa(len(list))
	if err := h.d.LogAction(r, "devices_moved", details); err != nil {
		kit.ServerError(w, r, h.log, "Assign devices error:", err)
		return
	}
	answer(w, r, http.StatusOK, moved{Success: true, Data: movedCount{Count: len(list)}})
}

// assignDevice answers PATCH /api/devices/{id}/folder with {folder_id}: the
// device goes into the folder, or out of its folder for null or no
// folder_id. A folder_id that is no whole number (as a number or in
// digits) is refused with 400, a folder closed to the account with 403,
// also when it is the one the device is in now.
// The move goes into the audit log as devices_moved.
func (h *handlers) assignDevice(w http.ResponseWriter, r *http.Request) {
	if refused := renamed.Refusal(renamed.Device, kit.Body(r).Has); refused != "" {
		kit.Fail(w, r, http.StatusBadRequest, refused)
		return
	}
	ctx := r.Context()
	deviceID := r.PathValue("id")
	folder := jsbind.Of(kit.Body(r).Get("folder_id"))
	device := h.backend.GetDeviceByID(ctx, deviceID, false)
	if device == nil {
		kit.FailKey(w, r, http.StatusNotFound, "devices.not_found")
		return
	}
	allowed, err := h.groups.UserCanAccessDevice(ctx, kit.User(r), device)
	if err != nil {
		kit.ServerError(w, r, h.log, "Assign device folder error:", err)
		return
	}
	if !allowed {
		kit.FailKey(w, r, http.StatusForbidden, "errors.forbidden")
		return
	}
	var row *goapi.Object
	if !folder.IsNull() && !folder.IsUndefined() {
		id, ok := bodyFolderID(kit.Body(r).Get("folder_id"))
		if !ok {
			kit.Fail(w, r, http.StatusBadRequest, invalidFolderID)
			return
		}
		folder = id
		row, err = h.groups.FolderByID(ctx, folder)
		if err != nil {
			kit.ServerError(w, r, h.log, "Assign device folder error:", err)
			return
		}
		if row == nil {
			kit.FailKey(w, r, http.StatusNotFound, "folders.not_found")
			return
		}
		if !h.mayFill(w, r, folder, "Assign device folder error:") {
			return
		}
	}
	if !h.mayTakeOut(w, r, "Assign device folder error:", deviceID) {
		return
	}
	if err := h.groups.AssignDeviceToFolder(ctx, jsbind.String(deviceID), folder); err != nil {
		kit.ServerError(w, r, h.log, "Assign device folder error:", err)
		return
	}
	out := folder.IsNull() || folder.IsUndefined()
	name := ""
	if !out {
		name = folderNameOf(row)
	}
	if err := h.d.LogAction(kit.ForDevice(r, deviceID), "devices_moved", movedDetails("device "+deviceID, name, out)); err != nil {
		kit.ServerError(w, r, h.log, "Assign device folder error:", err)
		return
	}
	answer(w, r, http.StatusOK, done{Success: true})
}

// mayFill reports whether the account may put devices into the folder:
// one open to it (access.GroupRightsForUser). It answers a refusal or a
// failure itself.
func (h *handlers) mayFill(w http.ResponseWriter, r *http.Request, id jsbind.Value, what string) bool {
	_, rights, err := h.folderRights(r.Context(), r, id)
	if err != nil {
		kit.ServerError(w, r, h.log, what, err)
		return false
	}
	if !rights.Change {
		kit.FailKey(w, r, http.StatusForbidden, "errors.no_permission")
	}
	return rights.Change
}

// mayTakeOut reports whether the account may take the devices out of the
// folders they are in now (devicegroups.MayTakeFromFolder). It answers a
// refusal or a failure itself.
func (h *handlers) mayTakeOut(w http.ResponseWriter, r *http.Request, what string, deviceIDs ...string) bool {
	may, err := h.groups.MayTakeFromFolder(r.Context(), kit.User(r), deviceIDs...)
	if err != nil {
		kit.ServerError(w, r, h.log, what, err)
		return false
	}
	if !may {
		kit.FailKey(w, r, http.StatusForbidden, "errors.no_permission")
	}
	return may
}

// movedDetails is the audit detail of a move into a folder by its name,
// or out of the folder (#635): "Moved device 900100031 to folder Office",
// "Moved devices out of their folder". The console shows them in its
// language (audit.detail_device_moved and the others).
func movedDetails(what, folder string, out bool) string {
	switch {
	case out && what == "devices":
		return "Moved devices out of their folder"
	case out:
		return "Moved " + what + " out of its folder"
	}
	return "Moved " + what + " to folder " + folder
}

// folderNameOf is a folder row's name on one line.
func folderNameOf(row *goapi.Object) string {
	name, _ := devicegroups.Plain(row.Get("name")).(string)
	return strings.Join(strings.Fields(name), " ")
}
