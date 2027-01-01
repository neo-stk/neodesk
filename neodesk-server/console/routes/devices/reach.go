package devices

import (
	"encoding/json"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// reachAnswer is why a session to the device can or cannot start.
type reachAnswer struct {
	Success bool `json:"success"`
	// Reason is the server's: online, device_offline, device_paused,
	// device_unknown, device_revoked, device_blocked, device_banned,
	// device_removed or key_changed
	Reason     string     `json:"reason"`
	LastOnline httpx.Time `json:"last_online"`
	// CanUnblock: this account may unblock a revoked or blocked ID
	CanUnblock bool `json:"can_unblock"`
}

// refused answers a call the API server refused or did not answer: 403 stays
// 403, anything else is a 502.
func (h *handlers) refused(w http.ResponseWriter, r *http.Request, what string, a apiAnswer, err error) {
	if err == nil && a.status == http.StatusForbidden {
		kit.FailKey(w, r, http.StatusForbidden, "errors.forbidden")
		return
	}
	h.log.Warn(what, a.status, a.code(), err)
	kit.FailKey(w, r, http.StatusBadGateway, "errors.server_error")
}

// reach answers GET /api/devices/{id}/reach: the server's reason, which the
// viewer turns into what happened and what to do. The API server decides by
// the account's device scope: for an ID no device has, an account that
// doesn't see every device reads only that there is none.
func (h *handlers) reach(w http.ResponseWriter, r *http.Request) {
	result, err := h.askAsAccount(r, http.MethodGet, "/peers/"+goapi.EncodeURIComponent(r.PathValue("id"))+"/reach", nil)
	if err != nil || result.status != http.StatusOK {
		h.refused(w, r, "Device reach:", result, err)
		return
	}
	var data struct {
		Reason     string `json:"reason"`
		LastOnline string `json:"last_online"`
	}
	if err := json.Unmarshal(result.body, &data); err != nil {
		h.refused(w, r, "Device reach:", result, err)
		return
	}
	answer(w, r, http.StatusOK, reachAnswer{
		Success: true, Reason: data.Reason, LastOnline: httpx.StoredTime(data.LastOnline),
		CanUnblock: kit.Access(r).HasPermission("device.delete"),
	})
}

// unblock answers POST /api/devices/{id}/unblock: the device's ID leaves the
// server's blocklist (a revoke put it there), so the computer can register
// and join again. 404 when it was not blocked, and for an ID no device has
// when the account doesn't see every device.
func (h *handlers) unblock(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	result, err := h.askAsAccount(r, http.MethodPost, "/peers/"+goapi.EncodeURIComponent(id)+"/unblock", nil)
	if err == nil && result.code() == "not_blocked" {
		kit.FailKey(w, r, http.StatusNotFound, "devices.unblock_not_blocked")
		return
	}
	if err != nil || result.status != http.StatusOK {
		h.refused(w, r, "Unblock device:", result, err)
		return
	}
	if err := h.d.LogAction(kit.ForDevice(r, id), "device_unblocked", "Device "+id+" unblocked"); err != nil {
		kit.ServerError(w, r, h.log, "Unblock device error:", err)
		return
	}
	answer(w, r, http.StatusOK, done{Success: true})
}
