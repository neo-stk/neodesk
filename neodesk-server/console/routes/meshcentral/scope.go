package meshcentral

import (
	"fmt"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/meshcentral"
)

// maySeeRecording reports whether the account may see a recording: an
// admin role sees every one, any other account those of a known device in
// its scope.
func (h *handlers) maySeeRecording(r *http.Request, name string) (bool, error) {
	user := kit.User(r)
	if user == nil || kit.SeesEveryDevice(user.Role) {
		return true, nil
	}
	id := meshcentral.RecordingDevice(name)
	if id == "" {
		return false, nil
	}
	device := h.deps.Backend.GetDeviceByID(r.Context(), id, true)
	if device == nil {
		return false, nil
	}
	allowed, err := h.deps.DeviceGroups.UserCanAccessDevice(r.Context(), user, device)
	if err != nil {
		return false, fmt.Errorf("check the scope of device %s: %w", id, err)
	}
	return allowed, nil
}

// keepRecordings takes out of a recording list the recordings the account
// may not see. An answer of another shape is left as it is.
func (h *handlers) keepRecordings(r *http.Request, data any) error {
	answer, isObject := data.(*goapi.Object)
	if !isObject {
		return nil
	}
	list, isList := answer.Get("recordings").([]any)
	if !isList {
		return nil
	}
	kept := make([]any, 0, len(list))
	for _, entry := range list {
		var id string
		if o, isObject := entry.(*goapi.Object); isObject {
			id, _ = o.Get("id").(string)
		}
		seen, err := h.maySeeRecording(r, id)
		if err != nil {
			return err
		}
		if seen {
			kept = append(kept, entry)
		}
	}
	if len(kept) != len(list) {
		answer.Set("recordings", kept)
	}
	return nil
}

// scopeFailed answers a failed scope check as kit.RequireDeviceInScope
// does.
func (h *handlers) scopeFailed(w http.ResponseWriter, r *http.Request, err error) {
	h.deps.Log.Error("Device scope guard error:", err.Error())
	kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "errors.server_error", nil))
}
