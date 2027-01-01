package meshcentral

import (
	"net/http"
	"slices"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsjson"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/qs"
)

// desktop answers POST /api/mesh/devices/{id}/desktop, which opens a
// desktop tunnel to a mesh agent. Two kinds of callers use it:
//
//   - Someone with a guest link, signed in or not: ?guest=<token> or
//     ?t=<token>. The API server says whether the token is good for this
//     device, and the request goes on with the token and the flags of the
//     tunnel (linkParameters), each one text: a list or an object among
//     them is 400. The token goes on as guest, without t, so the API
//     server checks the link again and writes the tunnel to the link's
//     creator; a link that only allows watching sets view_only=1,
//     whatever the query says.
//   - Someone signed in with device.connect. Of the query only the
//     tunnel's flags record and relay_base go on (sessionParameters),
//     each one text: a list or an object among them is 400. An account
//     that may not use remote control gets a view-only tunnel
//     (view_only=1).
//
// A token that cannot be turned into text is refused with 400, as the
// guest routes refuse it, and so is a device id "." or "..".
func (h *handlers) desktop(w http.ResponseWriter, r *http.Request) {
	if !validDevice(w, r) {
		return
	}
	id := r.PathValue("id")
	query := qs.Of(r)
	guest, guestIsText := trimmedText(query.Get("guest").Or(query.Get("t")))
	if !guestIsText {
		kit.JSON(w, r, http.StatusBadRequest, apiFailure{Error: "Invalid guest token"})
		return
	}
	if guest == "" {
		h.desktopForSession.ServeHTTP(w, r)
		return
	}
	if _, bad := only(query, linkParameters...); bad != "" {
		badParameter(w, r, bad)
		return
	}

	const badGuest = "Invalid or expired guest link"
	resp, err := h.api.Get(r.Context(), "/guest/access-links/validate", goapi.Query("token", guest), goapi.Query("peer_id", id))
	if err != nil {
		kit.JSON(w, r, http.StatusForbidden, apiFailure{Error: badGuest})
		return
	}
	grant := resp.Data()
	if !goapi.Truthy(goapi.Dig(grant, "valid")) {
		kit.JSON(w, r, http.StatusForbidden, apiFailure{Error: badGuest})
		return
	}
	query = query.With("guest", jsjson.OfText(guest))
	if goapi.Truthy(goapi.Dig(grant, "view_only")) {
		query = query.With("view_only", jsjson.OfText("1"))
	}
	search, _ := only(query, linkParameters...)
	h.pass(w, r, http.MethodPost, withSearch(devicePath(id, "desktop"), search))
}

// linkParameters are the parameters of a desktop request with a link that
// the API server reads: the link's token and the flags of the tunnel.
var linkParameters = []string{"guest", "view_only", "record", "relay_base"}

// sessionParameters are the parameters of a signed-in account's desktop
// request that the API server reads: server recording and the address
// the relay is reached at.
var sessionParameters = []string{"record", "relay_base"}

// desktopTunnel opens the tunnel for a signed-in account, view only when
// the account may not use remote control.
func (h *handlers) desktopTunnel(w http.ResponseWriter, r *http.Request) {
	query := qs.Of(r)
	search, bad := only(query, sessionParameters...)
	if bad != "" {
		badParameter(w, r, bad)
		return
	}
	if slices.Contains(h.featuresOff(r), "remote_control") {
		query = query.With("view_only", jsjson.OfText("1"))
		search, _ = only(query, append(sessionParameters, "view_only")...)
	}
	h.pass(w, r, http.MethodPost, withSearch(devicePath(r.PathValue("id"), "desktop"), search))
}

// trimmedText is the value as text without the white space around it,
// and "" for a missing or empty value. ok is false when the value
// cannot be turned into text.
func trimmedText(v jsjson.Value) (text string, ok bool) {
	if !v.Truthy() {
		return "", true
	}
	text, err := v.Text()
	return httpx.TrimJS(text), err == nil
}
