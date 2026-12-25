package kit

import (
	"net/http"
	"strings"
	"unicode"
)

// RequireDeviceInScope is requireDeviceInScope of the device routes: the
// device scope check for every address below /api/devices/{id}. The device
// group adds it with Router.Use where the old console mounted it
// (router.use('/api/devices/:id', ...)), so it runs in front of every route
// added after it: the device routes, the routes that reach into an agent,
// and PATCH /api/devices/{id}/folder of the folder group, which comes later
// in the table. It runs for every method, before each route's own
// RequireAuth and permission check, and also for a path no route answers.
//
//	no session, or one without its account   goes on (RequireAuth answers)
//	super_admin, admin, global_admin,
//	server_admin                              goes on: they see every device
//	no such device, a deleted one included    goes on: the route decides
//	a device the account may not see          403 {"success":false,"error":"errors.forbidden"}
//	an id with white space around it, for
//	an account with a limited scope           403, as above
//	the scope check failed                    500 {"success":false,"error":<errors.server_error>}
//
// The refusal's text is the key itself: the language files have no
// errors.forbidden (BUGS FO1).
func (d *Deps) RequireDeviceInScope(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		user := User(r)
		if id == "" || UserID(r) == 0 || user == nil {
			next.ServeHTTP(w, r)
			return
		}
		allowed, err := d.MayReachDevice(r, id)
		if err != nil {
			d.Log.Error("Device scope guard error:", err.Error())
			Fail(w, r, http.StatusInternalServerError, T(r, "errors.server_error", nil))
			return
		}
		if !allowed {
			Fail(w, r, http.StatusForbidden, T(r, "errors.forbidden", nil))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// MayReachDevice reports whether the account of the request may act on the
// device with the id: every device without a limited scope, else one the
// account may see, or an id no device has, for the route to decide. An id
// with white space around it is no device id and is refused under a limited
// scope. A lookup that fails is an error, not an unknown device.
func (d *Deps) MayReachDevice(r *http.Request, id string) (bool, error) {
	ctx, user := r.Context(), User(r)
	if user != nil && SeesEveryDevice(user.Role) {
		return true, nil
	}
	device, failed := d.Backend.FindDevice(ctx, id)
	if device != nil && !spaceAround(id) {
		return d.DeviceGroups.UserCanAccessDevice(ctx, user, device)
	}
	if failed == nil && !spaceAround(id) {
		return true, nil
	}
	// Only an account that sees every device goes on without the answer
	scope, err := d.DeviceGroups.DeviceScopeForUser(ctx, user, nil)
	if err != nil || scope == nil {
		return err == nil, err
	}
	return false, failed
}

// spaceAround reports white space at either end of an id, by the rules of
// Go and of JavaScript.
func spaceAround(id string) bool {
	return strings.TrimFunc(id, func(r rune) bool { return unicode.IsSpace(r) || r == 0xFEFF }) != id
}

// SeesEveryDevice reports whether accounts of the role see every device,
// whatever the access lists of the device groups say.
func SeesEveryDevice(role string) bool {
	switch role {
	case "super_admin", "admin", "global_admin", "server_admin":
		return true
	}
	return false
}
