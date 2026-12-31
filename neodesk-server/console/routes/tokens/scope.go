package tokens

import (
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapipath"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/jsreq"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/placement"
)

// What an account may do with enrollment tokens: a token names a folder the
// account may put devices into (placement.Folder, the rule of invites) and an
// organization it is a member of, and the account sees, changes, revokes and
// binds the tokens it could make.

// notMember is the refusal of an organization the account is not in, as the
// fleet page says it.
const notMember = "Not a member of this organization"

// outsideScope is the refusal of a device, as the fleet page says it.
const outsideScope = "Device is outside your device scope"

func (h *handlers) serverError(w http.ResponseWriter, r *http.Request, what string, err error) {
	h.d.Log.Error(what, err)
	kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "errors.server_error", nil))
}

// opens says whether the folder (0 for none) and the organization ("" for
// none) are open to the account. A folder that is gone holds nobody back.
func (h *handlers) opens(r *http.Request, folder int64, org string) (folderOpen, orgOpen bool, err error) {
	folderOpen = true
	if folder > 0 && h.d.DeviceGroups != nil && h.d.Access != nil {
		exists, open, err := placement.Folder(r.Context(), h.d, kit.User(r), folder)
		if err != nil {
			return false, false, err
		}
		folderOpen = !exists || open
	}
	return folderOpen, org == "" || placement.Organization(r.Context(), h.d, kit.User(r), org), nil
}

// placedBody is the body of a request that names a folder or an
// organization, as it goes to the API server: both under exactly these
// names, the ones mayPlace reads.
func placedBody(r *http.Request) any {
	return goapipath.ExactNames(jsreq.Body(r), "folder_id", "org_id")
}

// placeOf is the folder and the organization of a token or of a body that
// names them.
func placeOf(v any) (folder int64, org string) {
	n, _ := jsreq.Prop(v, "folder_id").(float64)
	return int64(n), strings.TrimSpace(jsreq.StringOr(jsreq.Prop(v, "org_id"), ""))
}

// mayPlace checks the folder and the organization a body names. It answers
// the refusal and reports false.
func (h *handlers) mayPlace(w http.ResponseWriter, r *http.Request, body any) bool {
	if placement.Everywhere(kit.User(r)) {
		return true
	}
	folder, org := placeOf(body)
	folderOpen, orgOpen, err := h.opens(r, folder, org)
	switch {
	case err != nil:
		h.serverError(w, r, "Folder of an enrollment token:", err)
	case !folderOpen:
		kit.Fail(w, r, http.StatusForbidden, kit.T(r, "onboard.errors.folder_forbidden", nil))
	case !orgOpen:
		kit.Fail(w, r, http.StatusForbidden, notMember)
	default:
		return true
	}
	return false
}

// tokenOpen lets a route of one token on when the token's folder and
// organization are open to the account. Else it answers as for a token that
// is not there.
func (h *handlers) tokenOpen(w http.ResponseWriter, r *http.Request, id string) bool {
	if placement.Everywhere(kit.User(r)) {
		return true
	}
	token := h.api.GetDeviceToken(r.Context(), id)
	if !worked(token) {
		answer(w, r, token)
		return false
	}
	folder, org := placeOf(token.Get("data"))
	folderOpen, orgOpen, err := h.opens(r, folder, org)
	if err != nil {
		h.serverError(w, r, "Folder of an enrollment token:", err)
		return false
	}
	if !folderOpen || !orgOpen {
		kit.JSON(w, r, http.StatusNotFound, goapi.NewObject("success", false, "error", "Token not found"))
		return false
	}
	return true
}

// deviceOpen lets a token be bound to a device in the account's device
// scope, or to an ID no device has yet.
func (h *handlers) deviceOpen(w http.ResponseWriter, r *http.Request, id string) bool {
	if h.d.DeviceGroups == nil || h.d.Backend == nil {
		return true
	}
	open, err := h.d.MayReachDevice(r, id)
	if err != nil {
		h.serverError(w, r, "Device of an enrollment token:", err)
		return false
	}
	if !open {
		kit.Fail(w, r, http.StatusForbidden, outsideScope)
	}
	return open
}

// onlyOpen takes the tokens closed to the account out of a list.
func (h *handlers) onlyOpen(r *http.Request, result *goapi.Object) error {
	data := result.Object("data")
	if data == nil || placement.Everywhere(kit.User(r)) {
		return nil
	}
	tokens, _ := data.Get("tokens").([]any)
	if len(tokens) == 0 {
		return nil
	}
	type place struct {
		folder int64
		org    string
	}
	known := map[place]bool{}
	kept := make([]any, 0, len(tokens))
	for _, token := range tokens {
		var p place
		p.folder, p.org = placeOf(token)
		open, seen := known[p]
		if !seen {
			folderOpen, orgOpen, err := h.opens(r, p.folder, p.org)
			if err != nil {
				return err
			}
			open = folderOpen && orgOpen
			known[p] = open
		}
		if open {
			kept = append(kept, token)
		}
	}
	if len(kept) != len(tokens) {
		data.Set("tokens", kept)
		data.Set("count", float64(len(kept)))
	}
	return nil
}
