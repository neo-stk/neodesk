package api

import (
	"context"
	"net/http"

	"github.com/neodeskapp/neodesk/neodesk-server/metrics"
)

// loginNoteKey carries a loginNote through a sign-in handler.
type loginNoteKey struct{}

// loginNote is what a sign-in handler tells observeLogin beyond its
// status: the password was right and a second factor is still due.
type loginNote struct{ pending2FA bool }

// notePending2FA says that the sign-in waits for its second factor: the
// 200 is not a finished sign-in yet.
func notePending2FA(r *http.Request) {
	if n, ok := r.Context().Value(loginNoteKey{}).(*loginNote); ok {
		n.pending2FA = true
	}
}

// observeLogin counts the sign-ins h answers (neodesk_auth_logins_total):
// 200 is a success unless a second factor is due, 401 and 403 a failure,
// 429 a refusal for too many failures. Calls from inside the process (the
// console checking a password for its own sign-in) are left to the
// console, which counts its sign-ins itself.
func (s *Server) observeLogin(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rec := s.metrics.Auth()
		if rec == nil || arrivedInternally(r) {
			h(w, r)
			return
		}
		note := &loginNote{}
		sw := &statusRecorder{ResponseWriter: w}
		h(sw, r.WithContext(context.WithValue(r.Context(), loginNoteKey{}, note)))
		switch sw.status {
		case 0, http.StatusOK:
			if !note.pending2FA {
				rec.Login(metrics.LoginSuccess)
			}
		case http.StatusUnauthorized, http.StatusForbidden:
			rec.Login(metrics.LoginFailure)
		case http.StatusTooManyRequests:
			rec.Login(metrics.LoginLocked)
		}
	}
}

// twoFactorFailed counts a refused second-factor code, unless the call
// came from inside the process.
func (s *Server) twoFactorFailed(r *http.Request) {
	if r == nil || !arrivedInternally(r) {
		s.metrics.Auth().TwoFactorFailure()
	}
}
