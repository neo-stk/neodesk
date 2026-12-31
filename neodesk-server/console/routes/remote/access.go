package remote

import (
	"context"
	"net/http"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/guestaccess"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// grants are what the access check of the viewer found besides a session:
// a guest link (req.guestGrant, req.guestToken).
type grants struct {
	guest      *guestaccess.Grant
	guestToken string
	// session says the account's session let the request through, so the
	// account's device scope decides too.
	session bool
	// target is the remote target the request is for, nil for a device.
	target *goapi.Object
}

type grantsKey struct{}

// grantsOf is what requireRemoteAccess found for the request.
func grantsOf(r *http.Request) *grants {
	if g, ok := r.Context().Value(grantsKey{}).(*grants); ok {
		return g
	}
	return &grants{}
}

// abort ends a request where the old console's process stopped (an
// object with a member toString where it needed text, BUGS.md MC1): the
// connection is closed without an answer.
func abort() {
	panic(http.ErrAbortHandler)
}

// tokenFailure is the answer to a guest or share token that cannot be
// turned into text: 400, as the guest and MeshCentral routes answer it.
type tokenFailure struct {
	Error string `json:"error"`
}

var (
	badGuestToken = tokenFailure{Error: "Invalid guest token"}
)

// guestDenied is the answer to an explicit guest link that does not
// reach the device.
type guestDenied struct {
	Success bool   `json:"success"`
	Code    string `json:"code"`
	Error   string `json:"error"`
}

// requireRemoteAccess lets a request for the viewer through when one of
// these allows it, in this order:
//
//   - a session whose account has device.connect (remote_target.connect
//     for a remote target): the remote client's guard decides;
//   - for a remote target nothing else: the guard decides;
//   - a guest link (?guest=, ?t= or the guest cookie) good for this
//     device; it is stored in the guest cookie. A link from the query
//     that is not good answers 403 guest_denied, one from the cookie only
//     is ignored;
//   - else the remote client's guard with device.connect.
//
// An id that starts with rt_ is a remote target when the API server has
// a target of that id, else a device: the signal server takes such ids
// for devices too. A guest token (query or cookie) that cannot be turned
// into text is refused with 400. Where a session lets
// the request through, the viewer checks the account's device scope as
// well.
func (h *handlers) requireRemoteAccess(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deviceID := r.PathValue("deviceId")
		g := &grants{}
		if strings.HasPrefix(deviceID, "rt_") {
			g.target = h.d.Backend.GetRemoteTarget(r.Context(), deviceID)
		}
		target := g.target != nil
		permission := "device.connect"
		if target {
			permission = "remote_target.connect"
		} else if kit.UserID(r) != 0 && !kit.HasPermission(r, permission) && kit.HasPermission(r, "device.shell") {
			// An account with only Open a shell on devices gets the viewer
			// for terminal sessions; the browser bridge lets it open no
			// other kind (A281)
			permission = "device.shell"
		}
		r = r.WithContext(context.WithValue(r.Context(), grantsKey{}, g))
		if (kit.UserID(r) != 0 && kit.HasPermission(r, permission)) || target {
			g.session = true
			h.d.RequireViewerAuth(permission)(next).ServeHTTP(w, r)
			return
		}

		guests := h.d.GuestAccess
		queryToken, err := guests.TokenFromQuery(r)
		if err != nil {
			kit.JSON(w, r, http.StatusBadRequest, badGuestToken)
			return
		}
		guestToken, err := guests.Token(r)
		if err != nil {
			kit.JSON(w, r, http.StatusBadRequest, badGuestToken)
			return
		}
		if guestToken != "" && deviceID != "" {
			grant, err := guests.AttachGrant(r.Context(), r, deviceID)
			if err != nil {
				kit.JSON(w, r, http.StatusBadRequest, badGuestToken)
				return
			}
			if grant != nil {
				g.guest, g.guestToken = grant, grant.Token
				if guestaccess.PeerAllowed(grant.Data, deviceID) {
					guests.SetCookie(w, guestToken, goapi.Dig(grant.Data, "expires_at"))
					next.ServeHTTP(w, r)
					return
				}
			}
			if queryToken != "" {
				h.log.Info("Guest remote deny (explicit query, invalid/expired/not allowed):", deviceID)
				kit.JSON(w, r, http.StatusForbidden, guestDenied{
					Code:  "guest_denied",
					Error: kit.T(r, "guest_access.device_denied", nil),
				})
				return
			}
			h.log.Debug("Stale guest cookie ignored; falling through to console sign-in")
		}

		g.session = true
		h.d.RequireViewerAuth("device.connect")(next).ServeHTTP(w, r)
	})
}
