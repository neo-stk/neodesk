package stepup

import (
	"net/http"
	"strconv"

	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
)

// RefusalOf is the status and the language key of the text a check of the
// account that did not pass is answered with: 400 for a missing or wrong
// password or code (the person is still signed in, so not 401), 429 for a
// locked account and for one with too many wrong codes. The answer's code
// is res.Reason. The text's {time} is again: when codes are checked again,
// as the person reads a time.
func RefusalOf(r *http.Request, svc *authn.Service, a *authn.Account, res Result) (status int, key, again string) {
	switch res.Reason {
	case PasswordRequired:
		return http.StatusBadRequest, "auth.password_required", ""
	case WrongPassword:
		return http.StatusBadRequest, "auth.current_password_wrong", ""
	case Locked:
		return http.StatusTooManyRequests, "auth.too_many_attempts", ""
	case TooManyCodes:
		// A new password ends the wait, but this account has none here
		if key = "auth.too_many_codes"; authn.IsExternalAccount(a) {
			key = "auth.too_many_codes_external"
		}
		return http.StatusTooManyRequests, key, svc.TimeFor(r.Context(), a.ID.V, kit.Lang(r), r.Header.Get("Accept-Language"), res.Until)
	default:
		return http.StatusBadRequest, "auth.passkey_not_accepted", ""
	}
}

// Refuse answers a check of the account that did not pass (RefusalOf),
// with Retry-After where there is a time to wait.
func Refuse(w http.ResponseWriter, r *http.Request, svc *authn.Service, a *authn.Account, res Result) {
	status, key, again := RefusalOf(r, svc, a, res)
	if res.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.FormatInt(res.RetryAfter, 10))
	}
	kit.FailCode(w, r, status, kit.T(r, key, kit.Vars("time", again)), res.Reason)
}

// Reconfirmed runs Reconfirm with the "password" and "code" of the
// request's body and answers when they don't fit (Refuse). It reports
// whether the change may go on; on a server error it answers nothing and
// returns the error.
func Reconfirmed(w http.ResponseWriter, r *http.Request, svc *authn.Service, a *authn.Account) (bool, error) {
	res, err := ReconfirmRequest(r, svc, a)
	if err != nil || res.OK {
		return res.OK, err
	}
	Refuse(w, r, svc, a, res)
	return false, nil
}

// ReconfirmRequest is Reconfirm with the "password" and "code" of the
// request's body.
func ReconfirmRequest(r *http.Request, svc *authn.Service, a *authn.Account) (Result, error) {
	body := kit.Body(r)
	password, _ := body.Get("password").Str()
	code, _ := body.Get("code").Str()
	return Reconfirm(r.Context(), svc, a, kit.ClientIP(r), password, code)
}
