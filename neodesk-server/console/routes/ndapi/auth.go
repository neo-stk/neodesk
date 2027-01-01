package ndapi

import (
	"context"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// The route file's own checks of a request. They read the Authorization
// header more loosely than the device guards of package kit: it has to
// start with "Bearer ", and the rest is the token after trimming.

type callerKey struct{}

// caller is what the route file's checks put on a request: the token's
// row (req.deviceToken), its account (req.deviceUser, nil when the
// account is gone) and, for a registration, the device it speaks for
// (req.deviceId).
type caller struct {
	token    *authn.AccessToken
	user     *authn.Account
	deviceID string
	// byDeviceToken says that a device token named deviceID, the console's
	// or one in device_tokens.
	byDeviceToken bool
}

func callerOf(r *http.Request) *caller {
	c, _ := r.Context().Value(callerKey{}).(*caller)
	if c == nil {
		return &caller{}
	}
	return c
}

func withCaller(r *http.Request, c *caller) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), callerKey{}, c))
}

// requireDeviceAuth lets a request through with any live access token,
// an account's or a device's, whoever it belongs to, and notes its use; a
// device token in device_tokens counts as well, as the device it is bound
// to (caller.deviceID). A session does not count: the browser takes a
// token from POST /api/auth/access-token first. A lookup that fails is a
// refusal.
//
//	401 {"error":"Missing or invalid Bearer access token"}
func (h *handlers) requireDeviceAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if token, ok := bearerToken(r); ok {
			row, err := h.d.Authn.LookupAccessToken(r.Context(), token)
			if err == nil && row != nil {
				var user *authn.Account
				user, err = h.d.Authn.UserByID(r.Context(), row.UserID.V)
				if err == nil {
					err = h.d.Authn.TouchAccessToken(r.Context(), token)
				}
				if err == nil {
					next.ServeHTTP(w, withCaller(r, &caller{token: row, user: user}))
					return
				}
			}
			if err == nil && row == nil {
				var bound string
				if bound, err = h.d.Authn.ServerDeviceToken(r.Context(), token); err == nil && authn.IsDeviceID(bound) {
					next.ServeHTTP(w, withCaller(r, &caller{deviceID: bound, byDeviceToken: true}))
					return
				}
			}
			if err != nil {
				h.log.Error("Token auth error:", err)
			}
		}
		present := "[absent]"
		if r.Header.Get("Authorization") != "" {
			present = "[present-invalid]"
		}
		h.log.Warn("Auth FAILED " + r.Method + " " + r.URL.EscapedPath() + " — Bearer=" + present + " ip=" + kit.KnownIP(r))
		kit.FailText(w, r, http.StatusUnauthorized, "Missing or invalid Bearer access token")
	})
}

// requireOperatorRole lets the accounts with the role admin or operator
// through, behind requireDeviceAuth. A device token is no account's
// sign-in, whichever account it was issued by.
//
//	403 {"error":"Insufficient permissions"}
func requireOperatorRole(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c := callerOf(r); c.token.IsDeviceToken() || !isOperator(c.user) {
			kit.FailText(w, r, http.StatusForbidden, "Insufficient permissions")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isOperator(user *authn.Account) bool {
	return user != nil && user.Role.Valid && (user.Role.String == "admin" || user.Role.String == "operator")
}

// identifyDevice names the device of a registration, the one route a
// device may call before it has a token: a live device token bound to a
// well-formed device id (the console's, or one in device_tokens), else the
// header X-Device-Id when it is one. The header proves nothing, and an
// account's token names no device. A console token's use is noted; when
// that or the lookup fails the header still counts.
//
//	401 {"error":"Missing device identification"}
func (h *handlers) identifyDevice(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := &caller{}
		if token, ok := bearerToken(r); ok {
			row, err := h.d.Authn.LookupAccessToken(r.Context(), token)
			if err == nil && row != nil {
				if bound := row.ClientID.String; row.IsDeviceToken() && authn.IsDeviceID(bound) {
					c.deviceID, c.byDeviceToken = bound, true
				}
				c.token = row
				if h.d.Authn.TouchAccessToken(r.Context(), token) == nil && c.deviceID != "" {
					next.ServeHTTP(w, withCaller(r, c))
					return
				}
			}
			if err == nil && row == nil {
				if bound, err := h.d.Authn.ServerDeviceToken(r.Context(), token); err == nil && authn.IsDeviceID(bound) {
					c.deviceID, c.byDeviceToken = bound, true
					next.ServeHTTP(w, withCaller(r, c))
					return
				}
			}
			c.byDeviceToken = false
		}
		if header := headerText(r, "X-Device-Id"); header != "" && authn.IsDeviceID(header) {
			c.deviceID = header
			next.ServeHTTP(w, withCaller(r, c))
			return
		}
		kit.FailText(w, r, http.StatusUnauthorized, "Missing device identification")
	})
}
