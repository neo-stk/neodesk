package devices

import (
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// The device's response actions (docs/device-response.md): the console
// checks the action's own permission (device.respond, device.isolate) for
// the account and, for a request with an API token, the token, then passes
// the action to the API server as the signed-in account, which checks the
// account's permission again, keeps the device scope and writes the audit
// entries, refusals included.
//
//	GET  /api/devices/{id}/response                    what the device can do, its block and isolation, its actions
//	POST /api/devices/{id}/response                    take one action
//	POST /api/devices/{id}/response/{actionId}/cancel  withdraw an open one

// response answers GET /api/devices/{id}/response.
func (h *handlers) response(w http.ResponseWriter, r *http.Request) {
	a, err := h.askAsAccount(r, http.MethodGet, "/peers/"+url.PathEscape(r.PathValue("id"))+"/response", nil)
	h.passResponse(w, r, a, err)
}

// takeResponse answers POST /api/devices/{id}/response with the action and
// its members (title, text, wait_seconds, duration_minutes,
// override_protected).
func (h *handlers) takeResponse(w http.ResponseWriter, r *http.Request) {
	body := goapipath.ExactNames(goapipath.RequestBody(r), "action")
	action := ""
	if o, ok := body.(*goapi.Object); ok && o != nil {
		action = o.Str("action")
	}
	if !h.mayRespond(w, r, action) {
		return
	}
	a, err := h.askAsAccount(r, http.MethodPost, "/peers/"+url.PathEscape(r.PathValue("id"))+"/response", body)
	h.passResponse(w, r, a, err)
}

// cancelResponse answers POST /api/devices/{id}/response/{actionId}/cancel.
func (h *handlers) cancelResponse(w http.ResponseWriter, r *http.Request) {
	// Withdrawing needs the permission of the action it withdraws
	device := "/peers/" + url.PathEscape(r.PathValue("id")) + "/response"
	view, err := h.askAsAccount(r, http.MethodGet, device, nil)
	if err != nil || view.status != http.StatusOK {
		h.passResponse(w, r, view, err)
		return
	}
	var v struct {
		Actions []struct {
			ActionID string `json:"action_id"`
			Action   string `json:"action"`
		} `json:"actions"`
	}
	_ = json.Unmarshal(view.body, &v)
	for _, act := range v.Actions {
		if act.ActionID == r.PathValue("actionId") && !h.mayRespond(w, r, act.Action) {
			return
		}
	}
	a, err := h.askAsAccount(r, http.MethodPost, device+"/"+url.PathEscape(r.PathValue("actionId"))+"/cancel", nil)
	h.passResponse(w, r, a, err)
}

// responsePermission is the permission an action needs: device.isolate for
// isolate and release, device.respond for the others, "" for a name that is
// no action (the API server refuses it).
func responsePermission(action string) string {
	switch action {
	case "isolate", "release":
		return "device.isolate"
	case "end_sessions", "lock_screen", "message", "block_sessions", "allow_sessions":
		return "device.respond"
	}
	return ""
}

// mayRespond reports whether the request may take the action; when it may
// not, the refusal has been sent. A request with an API token needs the
// permission in the token as well as in the account.
func (h *handlers) mayRespond(w http.ResponseWriter, r *http.Request, action string) bool {
	perm := responsePermission(action)
	if perm == "" {
		return true
	}
	if decision := kit.Access(r).RequirePermission(perm, httpx.OriginalURL(r)); !decision.Passed() {
		h.d.Refuse(w, r, decision)
		return false
	}
	return true
}

// passResponse answers with the API server's status and body as they are:
// a refusal keeps its members (the capability that is missing, the reasons
// a host is protected), which the panel shows.
func (h *handlers) passResponse(w http.ResponseWriter, r *http.Request, a apiAnswer, err error) {
	if err != nil {
		kit.ServerError(w, r, h.log, "Response action error:", err)
		return
	}
	var data any
	if json.Unmarshal(a.body, &data) != nil {
		answer(w, r, http.StatusBadGateway, failure{Error: "bad_answer"})
		return
	}
	answer(w, r, a.status, data)
}
