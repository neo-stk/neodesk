package auth

import (
	"errors"
	"net/http"

	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
)

// The console network restriction (package allowfrom): a sign-in from an
// address outside the list is refused before any password, directory,
// passkey or identity provider is asked, with an audit entry. The answer
// says nothing about the account.
const (
	// networkRefused is the code of the refusal, in JSON and in the
	// sign-in page's ?error= after a single sign-on.
	networkRefused = "network_not_allowed"
	// networkRefusedPage is where a single sign-on goes when it is
	// refused.
	networkRefusedPage = "/login?error=" + networkRefused
)

// errOutsideNetwork refuses to establish a session for a request from
// outside the console network restriction. The sign-in routes refuse
// such a request first; establish checks again.
var errOutsideNetwork = errors.New("the request comes from outside the console network restriction")

// The ways the refusal answers.
const (
	answerJSON = false
	answerPage = true
)

// allowedNetwork lets the request of a sign-in step on when its address
// is inside the console network restriction, and refuses it otherwise:
// 403 with the code network_not_allowed, or for a step the browser
// navigates to (page) the sign-in page with ?error=network_not_allowed.
// method names the step in the audit entry.
func (h *handlers) allowedNetwork(method string, page bool) kit.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if h.refuseOutside(w, r, method, page) {
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// refuseOutside answers a sign-in step from outside the console network
// restriction and reports whether it did.
func (h *handlers) refuseOutside(w http.ResponseWriter, r *http.Request, method string, page bool) bool {
	inside, err := h.inNetwork(r)
	if err == nil && inside {
		return false
	}
	h.answerOutside(w, r, method, page, err)
	return true
}

// answerOutside answers a sign-in step that inNetwork did not let in:
// err is its error, nil for an address outside the list.
func (h *handlers) answerOutside(w http.ResponseWriter, r *http.Request, method string, page bool, err error) {
	if err != nil {
		h.log.Error("Console network restriction error:", err)
		if page {
			kit.Redirect(w, r, oidcFailed)
		} else {
			kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "errors.server_error", nil))
		}
		return
	}
	ip := kit.ClientIP(r)
	details := "Sign-in from outside the console network restriction; method=" + method + "; ip=" + ip
	if err := h.audit(r, 0, "login_network_refused", details); err != nil {
		h.log.Warn("Audit entry of a refused sign-in failed:", err)
	}
	if page {
		kit.Redirect(w, r, networkRefusedPage)
		return
	}
	kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "auth.network_not_allowed", nil), networkRefused)
}

// inNetwork reports whether the request's address (kit.ClientIP, as the
// sign-in limits count it) is inside the console network restriction.
func (h *handlers) inNetwork(r *http.Request) (bool, error) {
	if h.d.Network == nil {
		return true, nil
	}
	rule, err := h.d.Network.Rule(r.Context())
	if err != nil {
		return false, err
	}
	return rule.Allows(kit.ClientIP(r)), nil
}
