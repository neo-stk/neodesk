package phase45

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/companionupdates"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

func (h *handlers) rollout(w http.ResponseWriter, r *http.Request) {
	if h.d.CompanionUpdates == nil {
		fail(w, r, http.StatusServiceUnavailable, "Companion update groups are unavailable.")
		return
	}
	state, err := h.d.CompanionUpdates.Rollout(r.Context())
	if err != nil {
		h.d.WebUI.ServerError(w, r, err, http.StatusInternalServerError)
		return
	}
	kit.JSON(w, r, http.StatusOK, state)
}

func (h *handlers) changeRollout(w http.ResponseWriter, r *http.Request) {
	updates := h.d.CompanionUpdates
	if updates == nil {
		fail(w, r, http.StatusServiceUnavailable, "Companion update groups are unavailable.")
		return
	}
	ctx := r.Context()
	action, _ := field(r, "action").(string)
	group, groupOK := field(r, "group").(string)
	tag, tagOK := field(r, "tag").(string)
	expected, expectedOK := field(r, "expected_tag").(string)
	var err error
	var details string
	switch action {
	case "assign":
		id, _ := field(r, "device_id").(string)
		if !groupOK || !reDeviceID.MatchString(id) {
			fail(w, r, http.StatusBadRequest, "Choose a Companion and a group.")
			return
		}
		err = updates.Assign(ctx, id, group)
		details = fmt.Sprintf("Set Companion %s update group to %q", id, group)
	case "pin", "rollback":
		if !groupOK || !tagOK || !expectedOK {
			fail(w, r, http.StatusBadRequest, "Supply the group, release tag, and current tag.")
			return
		}
		err = updates.SetPin(ctx, group, tag, expected, action == "rollback")
		if action == "rollback" {
			details = fmt.Sprintf("Authorized Companion %s rollback from %q to %q", group, expected, tag)
		} else {
			details = fmt.Sprintf("Pinned Companion %s to release %q", group, tag)
		}
	case "promote":
		if !tagOK || !expectedOK {
			fail(w, r, http.StatusBadRequest, "Supply the Pilot and current Production tags.")
			return
		}
		err = updates.Promote(ctx, tag, expected)
		details = fmt.Sprintf("Promoted Companion release %q from Pilot to Production", tag)
	case "approval":
		on, ok := field(r, "on").(bool)
		if !ok {
			fail(w, r, http.StatusBadRequest, "Set on to true or false.")
			return
		}
		err = updates.SetApproval(ctx, on)
		if on {
			details = "Turned on approval before Companions update"
		} else {
			details = "Turned off approval before Companions update"
		}
	default:
		fail(w, r, http.StatusBadRequest, "Unknown Companion rollout action.")
		return
	}
	if errors.Is(err, companionupdates.ErrRollout) {
		fail(w, r, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		h.d.WebUI.ServerError(w, r, err, http.StatusInternalServerError)
		return
	}
	_ = h.d.LogAction(r, "settings_update", details)
	h.rollout(w, r)
}
