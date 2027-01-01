package kit

import (
	"cmp"
	"context"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/csrf"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/i18n"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
	"github.com/neodeskapp/neodesk/neodesk-server/console/static"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

type requestKey struct{}

// requestInfo is what the pipeline has worked out for one request. The
// steps fill it in as the request moves on, so a handler sees what the
// steps before it left.
type requestInfo struct {
	trust  httpx.TrustProxy
	bundle *i18n.Bundle
	access *access.Context
	lang   string
}

func infoOf(r *http.Request) *requestInfo {
	info, _ := r.Context().Value(requestKey{}).(*requestInfo)
	return info
}

// Begin prepares a request for the accessors of this package. The
// pipeline calls it once, before its first step; tests of a route group
// call it to stand in for the pipeline.
//
// An X-Forwarded-Host that no trusted proxy sent is dropped here: what
// reads it (the client addresses, the config string, install scripts)
// would otherwise take any host a request names (BUGS L377).
func Begin(r *http.Request, trust httpx.TrustProxy, bundle *i18n.Bundle) *http.Request {
	if r.Header.Get("X-Forwarded-Host") != "" && !trust.TrustsSocket(r) {
		r.Header.Del("X-Forwarded-Host")
	}
	info := &requestInfo{trust: trust, bundle: bundle}
	return r.WithContext(context.WithValue(r.Context(), requestKey{}, info))
}

// SetAccess stores the permissions and panel access loaded for the
// request (step 10 of the pipeline).
func SetAccess(r *http.Request, c *access.Context) {
	if info := infoOf(r); info != nil {
		info.access = c
	}
}

// SetLanguage stores the request language (step 14 of the pipeline).
func SetLanguage(r *http.Request, lang string) {
	if info := infoOf(r); info != nil {
		info.lang = lang
	}
}

// Session is the request's session (req.session). It is never nil behind
// the pipeline; someone signed out has an empty one.
func Session(r *http.Request) *session.Session { return session.From(r) }

// User is the signed-in account as the session holds it
// (req.session.user), nil when nobody is signed in.
func User(r *http.Request) *session.User {
	if s := session.From(r); s != nil {
		return s.User()
	}
	return nil
}

// UserID is the id of the signed-in account (req.session.userId), 0 when
// nobody is signed in.
func UserID(r *http.Request) int64 {
	if s := session.From(r); s != nil {
		return s.UserID()
	}
	return 0
}

// ActorID is the account that acts in the request, for the audit log: the
// signed-in account (UserID), but the admin while an admin views the
// console as another account (impersonation).
func ActorID(r *http.Request) int64 {
	if s := session.From(r); s != nil {
		if imp := s.Impersonation(); imp != nil {
			return imp.AdminID
		}
		return s.UserID()
	}
	return 0
}

// Impersonation is what the request's session records about the admin who
// views the console as its account, nil when the request is no
// impersonation.
func Impersonation(r *http.Request) *session.Impersonation {
	if s := session.From(r); s != nil {
		return s.Impersonation()
	}
	return nil
}

// UserName is the name of the signed-in account, "" when nobody is signed
// in.
func UserName(r *http.Request) string {
	if u := User(r); u != nil {
		return u.Username
	}
	return ""
}

// UserRole is the role of the signed-in account, "" when nobody is signed
// in.
func UserRole(r *http.Request) string {
	if u := User(r); u != nil {
		return u.Role
	}
	return ""
}

// PathID is the {id} of the path as a positive whole number.
func PathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

// Access is the request's permission context: the role's effective
// permissions, the account's panel access and the section of the path.
// HasPermission on it is requestHasPermission(req, permission). Before
// step 10 of the pipeline it is an empty context, which decides by the
// built-in role map.
func Access(r *http.Request) *access.Context {
	if info := infoOf(r); info != nil && info.access != nil {
		return info.access
	}
	c := &access.Context{}
	if user := User(r); user != nil {
		c.UserID, c.HasUser, c.Role = user.ID, true, user.Role
	} else {
		c.UserID = UserID(r)
	}
	return c
}

// RoleTrusted reports whether a check by role may trust the account's
// role: always for a browser session, for an API token only when it
// is full (access.Context.CapFull).
// Handlers that decide by the role themselves ask it.
func RoleTrusted(r *http.Request) bool {
	c := Access(r)
	return !c.Token() || c.CapFull
}

// HasPermission reports whether the request's account has the permission.
func HasPermission(r *http.Request, permission string) bool {
	return Access(r).HasPermission(permission)
}

// Lang is the request language (req.lang). It is "" in the early stage,
// which runs before the language is picked.
func Lang(r *http.Request) string {
	if info := infoOf(r); info != nil {
		return info.lang
	}
	return ""
}

// builtInLanguages are the language files built into the server.
var builtInLanguages = sync.OnceValue(func() *i18n.Bundle {
	tree, err := static.Files()
	if err != nil {
		return nil
	}
	dir, err := fs.Sub(tree, "lang")
	if err != nil {
		return nil
	}
	b := i18n.New("lang", "en")
	b.FS = dir
	b.Logf = func(string, ...any) {}
	b.Load()
	return b
})

// T is req.t(key, vars): the text for key in the request language, with
// the default language and then the key itself as fallbacks. In the early
// stage it uses the default language. On a request without languages
// (tests that stand in for the pipeline) an API error text (api_errors.*)
// is the English one built into the server, every other key the key.
func T(r *http.Request, key string, vars i18n.Vars) string {
	info := infoOf(r)
	var bundle *i18n.Bundle
	lang := ""
	if info != nil {
		bundle, lang = info.bundle, info.lang
	}
	if bundle == nil {
		if !strings.HasPrefix(key, "api_errors.") {
			return key
		}
		if bundle = builtInLanguages(); bundle == nil {
			return key
		}
		lang = ""
	}
	if lang == "" {
		lang = bundle.DefaultLang
	}
	return bundle.Translate(lang, key, vars)
}

// Vars builds the placeholder values for T from name, value pairs:
// T(r, "devices.count", Vars("count", 3)).
func Vars(pairs ...any) i18n.Vars { return i18n.V(pairs...) }

// VarsOf is Vars from a map.
func VarsOf(vars map[string]any) i18n.Vars {
	pairs := make([]any, 0, 2*len(vars))
	for k, v := range vars {
		pairs = append(pairs, k, v)
	}
	return Vars(pairs...)
}

// ClientIP is the client's address under TRUST_PROXY (req.ip).
func ClientIP(r *http.Request) string {
	if info := infoOf(r); info != nil {
		return info.trust.ClientIP(r)
	}
	return httpx.SocketIP(r)
}

// KnownIP is ClientIP for a record, "unknown" without an address.
func KnownIP(r *http.Request) string { return cmp.Or(ClientIP(r), "unknown") }

// Secure reports whether the request came over HTTPS, counting a trusted
// proxy (req.secure).
func Secure(r *http.Request) bool {
	if info := infoOf(r); info != nil {
		return info.trust.Scheme(r) == "https"
	}
	return r.TLS != nil
}

// Origin is the address the request came to, scheme and host.
func Origin(r *http.Request) string {
	if Secure(r) {
		return "https://" + r.Host
	}
	return "http://" + r.Host
}

// OriginalURL is the request target as the client sent it, path and
// query (req.originalUrl).
func OriginalURL(r *http.Request) string { return httpx.OriginalURL(r) }

// CSRFToken is the token the web app sends back with its writes
// (res.locals.csrfToken). It is set on GET, HEAD and OPTIONS requests.
func CSRFToken(r *http.Request) string { return csrf.Token(r) }

// Body is req.body as an object: the members of a JSON object or the
// fields of a form, empty when the request had no body the console reads.
func Body(r *http.Request) middleware.JSONObject { return middleware.Body(r) }

// Bind decodes req.body into v, for bodies with a fixed shape.
func Bind(r *http.Request, v any) error { return middleware.Bind(r, v) }

// JSON answers with v as JSON (res.status(status).json(v)), with the
// ETag, 304 and compression rules of every JSON answer of the console.
func JSON(w http.ResponseWriter, r *http.Request, status int, v any) {
	httpx.WriteJSON(w, r, status, v)
}

type failure struct {
	Success bool   `json:"success"`
	Error   string `json:"error"`
	Code    string `json:"code,omitempty"`
}

// Fail answers {"success":false,"error":message} with the status.
func Fail(w http.ResponseWriter, r *http.Request, status int, message string) {
	httpx.WriteJSON(w, r, status, failure{Error: message})
}

// RefuseNothingToSave answers 400 for a body that is no object or has
// none of fields, which a route that saves settings would otherwise take
// as "set the defaults". It reports whether it answered.
func RefuseNothingToSave(w http.ResponseWriter, r *http.Request, body any, fields ...string) bool {
	if obj, ok := body.(*goapi.Object); ok {
		for _, field := range fields {
			if obj.Has(field) {
				return false
			}
		}
	}
	FailKey(w, r, http.StatusBadRequest, "api_errors.no_settings_save")
	return true
}

// NameDamagedTable makes the request's failures say which table is damaged
// when it used one the start found damaged (store.SkipDamaged).
func NameDamagedTable(r *http.Request, db *store.DB) *http.Request {
	if db == nil || !db.Damaged() {
		return r
	}
	ctx, used := store.WatchDamaged(r.Context())
	r = r.WithContext(ctx)
	return httpx.WithServerFailure(r, func() any {
		table := used()
		if table == "" {
			return nil
		}
		return failure{Error: T(r, "errors.table_damaged", Vars("table", table)), Code: "table_damaged"}
	})
}

// FailCode answers {"success":false,"error":message,"code":code}.
func FailCode(w http.ResponseWriter, r *http.Request, status int, message, code string) {
	httpx.WriteJSON(w, r, status, failure{Error: message, Code: code})
}

// FailKey is Fail with the text of a language key and its placeholders
// (name, value pairs).
func FailKey(w http.ResponseWriter, r *http.Request, status int, key string, vars ...any) {
	Fail(w, r, status, T(r, key, Vars(vars...)))
}

// FailKeyed is FailCode with the text of the language key prefix+code, the
// code itself where the files have none.
func FailKeyed(w http.ResponseWriter, r *http.Request, status int, prefix, code string) {
	text := T(r, prefix+code, nil)
	if text == "" || text == prefix+code {
		text = code
	}
	FailCode(w, r, status, text, code)
}

// ServerError logs what and err and answers 500 with the text for a server
// error.
func ServerError(w http.ResponseWriter, r *http.Request, log *Logger, what string, err error) {
	log.Error(what, err)
	FailKey(w, r, http.StatusInternalServerError, "errors.server_error")
}

type textFailure struct {
	Error string `json:"error"`
}

// FailText answers {"error":message} with the status, for the routes whose
// answers have no success.
func FailText(w http.ResponseWriter, r *http.Request, status int, message string) {
	httpx.WriteJSON(w, r, status, textFailure{Error: message})
}

// InternalError logs what and err and answers 500 {"error":"Internal
// server error"}.
func InternalError(w http.ResponseWriter, r *http.Request, log *Logger, what string, err error) {
	log.Error(what+":", err)
	FailText(w, r, http.StatusInternalServerError, "Internal server error")
}

type success struct {
	Success bool `json:"success"`
	Data    any  `json:"data,omitempty"`
}

// OK answers 200 {"success":true,"data":data}, and {"success":true}
// when data is nil.
func OK(w http.ResponseWriter, r *http.Request, data any) {
	httpx.WriteJSON(w, r, http.StatusOK, success{Success: true, Data: data})
}
