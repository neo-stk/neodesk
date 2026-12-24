package recordings

import (
	"fmt"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/recordings"
)

// PermHold sets and lifts legal holds on recordings.
const PermHold = auth.PermRecordingHold

type holdBody struct {
	Reason string `json:"reason"`
}

// hold answers PUT /api/recordings/{id}/hold {reason}: the recording is
// put on legal hold, or a held recording gets the new reason. Audit entry
// "recording_hold_set", or "recording_hold_changed" for a held one.
//
//	no reason, or one over 500 characters  400 recording_hold_reason
//	no such recording, or out of scope     404 recording_not_found
func (h *handlers) hold(w http.ResponseWriter, r *http.Request) {
	rec, ok := h.visible(w, r)
	if !ok {
		return
	}
	var body holdBody
	_ = kit.Bind(r, &body)
	by := recordings.HoldBy{ID: kit.UserID(r)}
	if user := kit.User(r); user != nil {
		by.Name = user.Username
	}
	now, was, err := h.rec.Hold(r.Context(), rec, body.Reason, by)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	if was {
		_ = h.d.LogAction(kit.ForDevice(r, now.DeviceID), "recording_hold_changed", fmt.Sprintf("Legal hold of recording %s of device %s changed, reason: %s", now.ID, now.DeviceID, now.HoldReason))
	} else {
		_ = h.d.LogAction(kit.ForDevice(r, now.DeviceID), "recording_hold_set", fmt.Sprintf("Recording %s of device %s put on legal hold, reason: %s", now.ID, now.DeviceID, now.HoldReason))
	}
	kit.OK(w, r, map[string]any{"recording": now})
}

// release answers DELETE /api/recordings/{id}/hold: the legal hold is
// lifted, and the retention and Delete apply again. Audit entry
// "recording_hold_lifted" with the reason the hold had.
//
//	no hold  409 recording_not_held
func (h *handlers) release(w http.ResponseWriter, r *http.Request) {
	rec, ok := h.visible(w, r)
	if !ok {
		return
	}
	before, err := h.rec.Release(r.Context(), rec)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	_ = h.d.LogAction(kit.ForDevice(r, before.DeviceID), "recording_hold_lifted", fmt.Sprintf("Legal hold of recording %s of device %s lifted, its reason was: %s", before.ID, before.DeviceID, before.HoldReason))
	now, err := h.rec.Get(r.Context(), rec.ID)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	kit.OK(w, r, map[string]any{"recording": now})
}
