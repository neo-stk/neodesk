package auth

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
	"github.com/neodeskapp/neodesk/neodesk-server/console/webui"
)

// logout answers POST /api/auth/logout: it ends the session, signed in or
// not, and makes the browser forget the session cookie.
func (h *handlers) logout(w http.ResponseWriter, r *http.Request) {
	h.signOut(r)
	kit.Session(r).ClearCookies(w)
	kit.OK(w, r, nil)
}

// logoutGetMessage is what GET /logout tells a signed-in browser.
const logoutGetMessage = "Signing out changed to a POST request for CSRF protection. Use the sign-out button in the console."

// logoutPage answers GET /logout. It signs nobody out: a link or an image
// on another site could send it. A signed-in browser gets 405 with "Allow:
// POST" and the console's error page (plain text without a build) and
// keeps its session; any other goes to the sign-in page.
func (h *handlers) logoutPage(w http.ResponseWriter, r *http.Request) {
	var userID json.RawMessage
	if kit.Session(r).Get("userId", &userID); !jsonTruthy(userID) {
		kit.Redirect(w, r, "/login")
		return
	}
	w.Header().Set("Allow", http.MethodPost)
	options := webui.ErrorOptions{Status: http.StatusMethodNotAllowed, Title: "Logout requires POST", Message: logoutGetMessage}
	if h.d.WebUI != nil && h.d.WebUI.ErrorPage(w, r, http.StatusInternalServerError, options) {
		return
	}
	httpx.WriteBody(w, r, http.StatusMethodNotAllowed, "text/plain; charset=utf-8", []byte(logoutGetMessage))
}

// logoutForm answers POST /logout, which passed the CSRF check: it ends
// the session the way POST /api/auth/logout does and sends the browser to
// the sign-in page.
func (h *handlers) logoutForm(w http.ResponseWriter, r *http.Request) {
	h.signOut(r)
	kit.Session(r).ClearCookies(w)
	kit.Redirect(w, r, "/login")
}

// signOut writes the audit entry of a signed-in account, ends the
// session's row with the reason "logout" and destroys the session. Neither
// a failed entry nor a failed write to the session table stops a sign-out.
func (h *handlers) signOut(r *http.Request) {
	sess := kit.Session(r)
	if userID := sess.UserID(); userID != 0 {
		if err := h.audit(r, userID, "logout", "User logged out"); err != nil {
			h.log.Warn("Sign-out audit entry failed:", err)
		}
	}
	sess.End(session.ReasonLogout)
	if err := sess.Destroy(); err != nil {
		h.log.Error("Session destroy error:", err)
	}
}

// verified is the answer of GET /api/auth/verify.
type verified struct {
	Success bool `json:"success"`
	// User is the session's user as it is stored, left out when the
	// session has none.
	User    json.RawMessage `json:"user,omitempty"`
	Session verifiedSession `json:"session"`
}

type verifiedSession struct {
	CreatedAt         httpx.Time      `json:"created_at"`
	LastActivityAt    httpx.Time      `json:"last_activity_at"`
	LoginIP           json.RawMessage `json:"login_ip"`
	IdleTimeoutMs     int64           `json:"idle_timeout_ms"`
	MaxAgeMs          int64           `json:"max_age_ms"`
	WarnBeforeMs      int64           `json:"warn_before_ms"`
	IdleExpiresAt     httpx.Time      `json:"idle_expires_at"`
	AbsoluteExpiresAt httpx.Time      `json:"absolute_expires_at"`
	ServerNow         httpx.Time      `json:"server_now"`
}

// verify answers GET /api/auth/verify: the session's user and when the
// session ends, for the web app's idle warning. Without X-ND-Background it
// is the web app's activity ping: the request counts as activity and is
// stored, even within a minute of the last one (Session.RecordActivity).
func (h *handlers) verify(w http.ResponseWriter, r *http.Request) {
	sess := kit.Session(r)
	sess.RecordActivity()
	policy := sess.Policy()
	answer := verified{Success: true, Session: verifiedSession{
		IdleTimeoutMs: policy.IdleTimeoutMs,
		MaxAgeMs:      policy.MaxAgeMs,
		WarnBeforeMs:  policy.WarnBeforeMs,
		ServerNow:     httpx.TimeOf(h.now()),
	}}
	created, lastActivity := sessionTime(sess, "createdAt"), sessionTime(sess, "lastActivityAt")
	sess.Get("user", &answer.User)
	if sess.Get("loginIp", &answer.Session.LoginIP); !jsonTruthy(answer.Session.LoginIP) {
		answer.Session.LoginIP = nil
	}
	if at := lastActivity; at != nil {
		answer.Session.LastActivityAt = msTime(*at)
		answer.Session.IdleExpiresAt = msTime(*at + float64(policy.IdleTimeoutMs))
	}
	if at := created; at != nil {
		answer.Session.CreatedAt = msTime(*at)
		answer.Session.AbsoluteExpiresAt = msTime(*at + float64(policy.MaxAgeMs))
	}
	kit.JSON(w, r, http.StatusOK, answer)
}

// msTime is a session time in milliseconds as an API time.
func msTime(ms float64) httpx.Time {
	return httpx.UnixMilliTime(int64(ms))
}

// sessionTime is Number(session[key]) || null: a time of the session in
// milliseconds, nil when the field is missing, zero or no number.
func sessionTime(sess *session.Session, key string) *float64 {
	var raw json.RawMessage
	if !sess.Get(key, &raw) {
		return nil
	}
	text := strings.TrimSpace(string(raw))
	if text == "true" {
		text = "1"
	}
	if strings.HasPrefix(text, `"`) {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return nil
		}
		text = httpx.TrimJS(s)
	}
	n, err := strconv.ParseFloat(text, 64)
	if err != nil || n == 0 || math.IsNaN(n) || math.IsInf(n, 0) {
		return nil
	}
	return &n
}

type sessionListAnswer struct {
	Success bool            `json:"success"`
	Data    sessionListData `json:"data"`
}

type sessionListData struct {
	Sessions []session.Info `json:"sessions"`
	Policy   session.Policy `json:"policy"`
}

// sessionList answers GET /api/auth/sessions: the account's own sessions,
// ended ones included, and the session policy.
func (h *handlers) sessionList(w http.ResponseWriter, r *http.Request) {
	sess := kit.Session(r)
	list, err := h.sessions.List(r.Context(), sess.UserID(), sess.ID())
	if err != nil {
		kit.ServerError(w, r, h.log, "List sessions error:", err)
		return
	}
	kit.JSON(w, r, http.StatusOK, sessionListAnswer{Success: true, Data: sessionListData{Sessions: list, Policy: h.sessions.Policy()}})
}
