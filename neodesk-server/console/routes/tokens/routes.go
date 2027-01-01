// Package tokens passes the enrollment token routes and the enrollment
// mode on to the API server. A call that worked is answered 200 with what
// the client (console/goapi) returned: {success:true, data}, or
// {success:false, error} when the API server named an error in its
// answer. A call the API server refused is answered with its status and
// {success:false, error} with its reason, one that got no answer with 502,
// and an id that is no plain word with 400 before any call.
package tokens

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	fieldroutes "github.com/neodeskapp/neodesk/neodesk-server/console/routes/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
)

type handlers struct {
	api *goapi.Client
	d   *kit.Deps
}

// Register adds the group's routes.
func Register(d *kit.Deps) {
	h := &handlers{api: d.GoAPI, d: d}
	r := d.Router
	manage := d.RequirePermission("enrollment.manage")
	r.Get("/api/panel/tokens", h.list, d.RequireAuth, manage)
	r.Post("/api/panel/tokens", h.create, d.RequireAuth, manage)
	r.Post("/api/panel/tokens/generate-bulk", h.generateBulk, d.RequireAuth, manage)
	r.Put("/api/panel/tokens/{id}", h.update, d.RequireAuth, manage)
	r.Delete("/api/panel/tokens/{id}", h.revoke, d.RequireAuth, manage)
	r.Post("/api/panel/tokens/{id}/bind", h.bind, d.RequireAuth, manage)
	r.Get("/api/panel/tokens/{id}/field-presets", h.presets, d.RequireAuth, manage)
	r.Get("/api/panel/enrollment/mode", h.mode, d.RequireAuth, manage)
	r.Put("/api/panel/enrollment/mode", h.setMode, d.RequireAuth, manage)
}

// answer sends what the client returned: the API server's status and
// reason for a refused call, 200 and the result otherwise.
func answer(w http.ResponseWriter, r *http.Request, result *goapi.Object) {
	if status, reason, refused := jsreq.Refusal(result); refused {
		kit.JSON(w, r, status, goapi.NewObject("success", false, "error", reason))
		return
	}
	kit.JSON(w, r, http.StatusOK, result)
}

// worked reports whether the API server did what was asked: no refusal,
// and no error named in its answer.
func worked(result *goapi.Object) bool {
	_, _, refused := jsreq.Refusal(result)
	return !refused && result.Bool("success")
}

// safeID reads an id of the path or body as the client checks it: trimmed,
// one plain word. It answers 400 "Invalid <label>" and reports false for
// anything else.
func safeID(w http.ResponseWriter, r *http.Request, value, label string) (string, bool) {
	safe, err := access.SafeAPIID(value, label)
	if err != nil {
		kit.Fail(w, r, http.StatusBadRequest, err.Error())
		return "", false
	}
	return safe, true
}

// list answers GET /api/panel/tokens. Revoked tokens are in the list only
// for ?include_revoked=true, written once.
// The list leaves out the tokens closed to the account (scope.go).
func (h *handlers) list(w http.ResponseWriter, r *http.Request) {
	includeRevoked := jsreq.Query(r, "include_revoked") == "true"
	result := h.api.ListDeviceTokens(r.Context(), includeRevoked)
	if worked(result) {
		if err := h.onlyOpen(r, result); err != nil {
			kit.ServerError(w, r, h.d.Log, "List enrollment tokens:", err)
			return
		}
	}
	answer(w, r, result)
}

// create answers POST /api/panel/tokens. The body goes to the API server
// as it is: name, max_uses, expires_in_seconds, note, folder_id, org_id, kind.
// The folder and the organization have to be open to the account (scope.go).
// field_presets are checked before and stored after (presets.go).
func (h *handlers) create(w http.ResponseWriter, r *http.Request) {
	body := placedBody(r)
	if !h.mayPlace(w, r, body) {
		return
	}
	org := strings.TrimSpace(jsreq.StringOr(jsreq.Prop(body, "org_id"), ""))
	values, given, err := h.presetsOf(r)
	if err != nil {
		fieldroutes.Refuse(h.d, w, r, err)
		return
	}
	var checked map[*devicefields.Field]devicefields.Parsed
	if given {
		var ok bool
		if checked, ok = h.checkPresets(w, r, org, values); !ok {
			return
		}
	}
	result := h.api.CreateDeviceToken(r.Context(), body)
	if worked(result) && given {
		if id := tokenIDOf(result); id > 0 {
			h.storePresets(r, id, org, checked)
		}
	}
	answer(w, r, result)
}

// generateBulk answers POST /api/panel/tokens/generate-bulk with the body
// count, name_prefix, max_uses, expires_in_seconds, folder_id, org_id.
func (h *handlers) generateBulk(w http.ResponseWriter, r *http.Request) {
	body := placedBody(r)
	if !h.mayPlace(w, r, body) {
		return
	}
	answer(w, r, h.api.BulkGenerateTokens(r.Context(), body))
}

// update answers PUT /api/panel/tokens/{id} with the body name, max_uses,
// note, folder_id, org_id. field_presets are checked before against the
// token's organization (the body's org_id, else the token's) and stored
// after; a token that moves to another organization loses the presets of
// the old one's fields (presets.go).
func (h *handlers) update(w http.ResponseWriter, r *http.Request) {
	id, ok := safeID(w, r, r.PathValue("id"), "tokenId")
	if !ok {
		return
	}
	body := placedBody(r)
	if !h.tokenOpen(w, r, id) || !h.mayPlace(w, r, body) {
		return
	}
	values, given, err := h.presetsOf(r)
	if err != nil {
		fieldroutes.Refuse(h.d, w, r, err)
		return
	}
	orgValue := jsreq.Prop(body, "org_id")
	moves := orgValue != nil && h.d.DeviceFields != nil
	org := strings.TrimSpace(jsreq.StringOr(orgValue, ""))
	var checked map[*devicefields.Field]devicefields.Parsed
	if given {
		if orgValue == nil {
			current := h.api.GetDeviceToken(r.Context(), id)
			if _, _, refused := jsreq.Refusal(current); refused {
				answer(w, r, current)
				return
			}
			if data := current.Object("data"); data != nil {
				org = strings.TrimSpace(data.Str("org_id"))
			}
		}
		if checked, ok = h.checkPresets(w, r, org, values); !ok {
			return
		}
	}
	result := h.api.UpdateDeviceToken(r.Context(), id, body)
	if worked(result) {
		n, _ := strconv.ParseInt(id, 10, 64)
		switch {
		case n <= 0:
		case given:
			h.storePresets(r, n, org, checked)
		case moves:
			changes, err := h.d.DeviceFields.PrunePresets(r.Context(), n, org)
			if err != nil {
				h.d.Log.Error("Device field presets of token", id+":", err.Error())
			}
			h.auditPresets(r, n, changes)
		}
	}
	answer(w, r, result)
}

// revoke answers DELETE /api/panel/tokens/{id}.
func (h *handlers) revoke(w http.ResponseWriter, r *http.Request) {
	id, ok := safeID(w, r, r.PathValue("id"), "tokenId")
	if !ok || !h.tokenOpen(w, r, id) {
		return
	}
	answer(w, r, h.api.RevokeDeviceToken(r.Context(), id))
}

// bind answers POST /api/panel/tokens/{id}/bind with the body {peer_id}.
// The peer id is read as text, whatever JSON type it came as.
func (h *handlers) bind(w http.ResponseWriter, r *http.Request) {
	id, ok := safeID(w, r, r.PathValue("id"), "tokenId")
	if !ok {
		return
	}
	peerID, ok := safeID(w, r, jsreq.StringOr(jsreq.Prop(jsreq.Body(r), "peer_id"), ""), "peerId")
	if !ok || !h.tokenOpen(w, r, id) || !h.deviceOpen(w, r, peerID) {
		return
	}
	answer(w, r, h.api.BindTokenToPeer(r.Context(), id, peerID))
}

// mode answers GET /api/panel/enrollment/mode.
func (h *handlers) mode(w http.ResponseWriter, r *http.Request) {
	answer(w, r, h.api.GetEnrollmentMode(r.Context()))
}

// setMode answers PUT /api/panel/enrollment/mode with the body {mode}.
// A mode the server's environment forces is refused with 409, said in the
// console's language.
func (h *handlers) setMode(w http.ResponseWriter, r *http.Request) {
	result := h.api.SetEnrollmentMode(r.Context(), jsreq.Prop(jsreq.Body(r), "mode"))
	if status, _, refused := jsreq.Refusal(result); refused && status == http.StatusConflict {
		kit.Fail(w, r, http.StatusConflict, kit.T(r, "tokens.mode_env_locked", nil))
		return
	}
	answer(w, r, result)
}
