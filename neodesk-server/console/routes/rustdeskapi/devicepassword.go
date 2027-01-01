package rustdeskapi

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/api"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// POST /api/device-password/answer {id, salt, challenge}: a desktop app
// signed in on the console's port asks for the answer to a device's
// password question from the password the console set, so it connects
// without holding the password. The server's API decides by the account's
// role (Connect to devices and Use device passwords) and device scope,
// and writes the audit entry; on the API port the same path reaches the
// API directly.
func (h *handlers) devicePasswordAnswer(w http.ResponseWriter, r *http.Request) {
	u := authUser(r)
	if u == nil || h.d.GoAPI == nil {
		kit.FailText(w, r, http.StatusUnauthorized, msgAuthRequired)
		return
	}
	var body struct {
		ID        string `json:"id"`
		Salt      string `json:"salt"`
		Challenge string `json:"challenge"`
	}
	if err := kit.Bind(r, &body); err != nil {
		kit.FailText(w, r, http.StatusBadRequest, "invalid_json")
		return
	}
	id := strings.TrimSpace(body.ID)
	if !isValidDeviceID(id) {
		kit.FailText(w, r, http.StatusBadRequest, "invalid_id")
		return
	}
	who := api.Identity{Username: u.Username, Role: u.role(), Actor: u.Username}
	resp, err := h.d.GoAPI.Request(r.Context(), http.MethodPost, "/peers/"+url.PathEscape(id)+"/device-password/answer",
		goapi.As(who), goapi.ValidateStatus(func(int) bool { return true }),
		goapi.Body(map[string]string{"salt": body.Salt, "challenge": body.Challenge}))
	if err != nil {
		h.log.Warn("Device password answer error:", err)
		kit.FailText(w, r, http.StatusInternalServerError, "Server error")
		return
	}
	var out any
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		kit.FailText(w, r, http.StatusBadGateway, "bad_answer")
		return
	}
	if resp.Status == http.StatusOK {
		w.Header().Set("Cache-Control", "no-store")
	}
	kit.JSON(w, r, resp.Status, out)
}
