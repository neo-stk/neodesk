// Package apitokens answers the API token routes: a signed-in admin
// makes, lists and revokes the tokens that scripts, the command line
// (neodesk) and its MCP server use. Package admintoken has the rules.
//
//	GET    /api/panel/api-tokens              the caller's tokens (?all=true: every account's, super admins)
//	POST   /api/panel/api-tokens              make one: {name, full | permissions, read_only, expires_at | expires_in_days, allow_list, scope}; full makes a full token, scope "scim" a SCIM provisioning token
//	GET    /api/panel/api-tokens/permissions  what a new token may be given: the caller's permissions
//	GET    /api/panel/api-tokens/current      the token the request came with
//	DELETE /api/panel/api-tokens/{id}         revoke (one's own; super admins any)
//	GET    /api/users/{id}/api-tokens         an account's tokens (user.view), for the user's page
//	DELETE /api/users/{id}/api-tokens/{tokenId}  revoke one of them (user.security, an account the caller may change)
//	GET    /api/openapi.json                  the OpenAPI description of the API, for anyone
//
// Making a token needs a browser session: a token never makes another,
// so a stolen token cannot outlive its own revocation. What a token made
// that outlives a request ends with it (admintoken/ends.go): the list
// counts it for each token (ends_with_it), the revoke says what ended.
//
// A token made with every permission its account holds is full ("full":
// true): it follows its account, also permissions the account gains
// later. Any other token keeps to the permissions it was made with.
package apitokens

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/admintoken"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
)

type handlers struct {
	d      *kit.Deps
	tokens *admintoken.Service
	now    func() time.Time
}

// Register adds the group's routes.
func Register(d *kit.Deps) {
	h := &handlers{d: d, tokens: d.AdminTokens, now: time.Now}
	r := d.Router
	r.Get("/api/panel/api-tokens", h.list, d.RequireAuth, h.admin)
	r.Post("/api/panel/api-tokens", h.create, d.RequireAuth, h.admin)
	r.Get("/api/panel/api-tokens/permissions", h.permissions, d.RequireAuth, h.admin)
	r.Get("/api/panel/api-tokens/current", h.current, d.RequireAuth)
	r.Delete("/api/panel/api-tokens/{id}", h.revoke, d.RequireAuth, h.admin)
	// Another account's tokens on the user's page (account.go)
	r.Get("/api/users/{id}/api-tokens", h.accountTokens, d.RequireAuth, d.RequirePermission("user.view"))
	r.Delete("/api/users/{id}/api-tokens/{tokenId}", h.revokeAccountToken, d.RequireAuth, d.RequirePermission("user.security"))
	// The OpenAPI description of the API, for anyone (openapi.go)
	r.Get("/api/openapi.json", h.spec)
}

// admin lets the four admin roles through, by the account's role: a
// token of an admin may list and revoke tokens whatever its
// permissions, since neither gives it more.
func (h *handlers) admin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := kit.User(r)
		if user == nil || !access.IsAdminRole(user.Role) {
			kit.Fail(w, r, http.StatusForbidden, access.MsgAdminRequired)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// tokenJSON is a token as the routes answer it.
type tokenJSON struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Hint        string     `json:"hint"`
	UserID      int64      `json:"user_id"`
	Username    string     `json:"username"`
	Permissions []string   `json:"permissions"`
	ReadOnly    bool       `json:"read_only"`
	AllowList   []string   `json:"allow_list"`
	State       string     `json:"state"`
	CreatedAt   httpx.Time `json:"created_at"`
	ExpiresAt   httpx.Time `json:"expires_at"`
	LastUsedAt  httpx.Time `json:"last_used_at"`
	LastUsedIP  *string    `json:"last_used_ip"`
	RevokedAt   httpx.Time `json:"revoked_at"`
	RevokedBy   *string    `json:"revoked_by"`
	// Scope is "" for the console's API, "scim" for SCIM provisioning.
	Scope string `json:"scope"`
	// Full says the token is full: it may do whatever its account may do,
	// also what the account may do later. Permissions are then the ones
	// it was made with.
	Full bool `json:"full"`
	// EndsWithIt counts what the token made that is still open and ends
	// with it; only the list has it.
	EndsWithIt *admintoken.Made `json:"ends_with_it,omitempty"`
	// LetIn are the computers the token let in, which its end leaves in;
	// only the list has it.
	LetIn []admintoken.Admission `json:"let_in,omitempty"`
	// Accounts are the accounts the token created, which its end leaves;
	// the list has them, and the answer of a revoke.
	Accounts []admintoken.Account `json:"accounts,omitempty"`
}

func (h *handlers) toJSON(t *admintoken.Token) tokenJSON {
	return tokenJSON{
		ID: t.ID, Name: t.Name, Hint: t.Hint(), UserID: t.UserID, Username: t.Username,
		Permissions: t.Permissions, ReadOnly: t.ReadOnly, AllowList: t.AllowList, State: t.State(h.now()),
		CreatedAt: httpx.TimeOf(t.CreatedAt), ExpiresAt: httpx.TimeOf(t.ExpiresAt), LastUsedAt: httpx.TimeOf(t.LastUsedAt),
		LastUsedIP: httpx.TextPtr(t.LastUsedIP), RevokedAt: httpx.TimeOf(t.RevokedAt), RevokedBy: httpx.TextPtr(t.RevokedBy),
		Scope: t.Scope, Full: t.Full,
	}
}

type listData struct {
	Tokens []tokenJSON `json:"tokens"`
}

// list answers GET /api/panel/api-tokens: the caller's tokens, newest
// first; with ?all=true a super admin gets every account's (an API token
// only when it is full).
func (h *handlers) list(w http.ResponseWriter, r *http.Request) {
	user := kit.User(r)
	owner := user.ID
	if r.URL.Query().Get("all") == "true" {
		if !access.IsSuperAdminRole(user.Role) {
			kit.Fail(w, r, http.StatusForbidden, kit.T(r, "api_errors.only_super_admins_list_every_account", nil))
			return
		}
		if !kit.RoleTrusted(r) {
			kit.Fail(w, r, http.StatusForbidden, access.MsgTokenNotFull)
			return
		}
		owner = 0
	}
	tokens, err := h.tokens.List(r.Context(), owner)
	if err != nil {
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.failed_list_api_tokens", nil))
		return
	}
	ids := make([]string, 0, len(tokens))
	for _, t := range tokens {
		ids = append(ids, t.ID)
	}
	open, err := h.tokens.OpenMade(r.Context(), ids)
	if err != nil {
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.failed_list_api_tokens", nil))
		return
	}
	letIn, err := h.tokens.Admissions(r.Context(), ids)
	if err != nil {
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.failed_list_api_tokens", nil))
		return
	}
	accounts, err := h.tokens.Accounts(r.Context(), ids)
	if err != nil {
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.failed_list_api_tokens", nil))
		return
	}
	out := listData{Tokens: make([]tokenJSON, 0, len(tokens))}
	for _, t := range tokens {
		item := h.toJSON(t)
		made := open[t.ID]
		item.EndsWithIt = &made
		item.LetIn = letIn[t.ID]
		item.Accounts = accounts[t.ID]
		out.Tokens = append(out.Tokens, item)
	}
	kit.OK(w, r, out)
}

type createInput struct {
	Name string `json:"name"`
	// Full makes a full token: every permission the caller holds, also
	// the ones the account gains later. Permissions are then left out.
	Full          bool     `json:"full"`
	Permissions   []string `json:"permissions"`
	ReadOnly      *bool    `json:"read_only"`
	ExpiresAt     string   `json:"expires_at"`
	ExpiresInDays int      `json:"expires_in_days"`
	AllowList     []string `json:"allow_list"`
	// Scope "scim" makes a token for SCIM provisioning: it gets the
	// account permissions it needs and reaches /scim/v2 only.
	Scope string `json:"scope"`
}

type created struct {
	// Token is the whole token, shown this once.
	Token    string    `json:"token"`
	APIToken tokenJSON `json:"api_token"`
}

type fieldFailure struct {
	Success bool   `json:"success"`
	Error   string `json:"error"`
	Field   string `json:"field,omitempty"`
}

// create answers POST /api/panel/api-tokens. Only a browser session makes
// tokens. read_only is true unless the body says false. The expiry is a
// date (2027-01-31, the end of that day in UTC) or a time
// (RFC 3339), or a number of days from now.
func (h *handlers) create(w http.ResponseWriter, r *http.Request) {
	if admintoken.FromRequest(r) != nil {
		kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "api_errors.api_tokens_only_made_console_signed", nil), "token_not_allowed")
		return
	}
	var in createInput
	if err := middleware.Bind(r, &in); err != nil {
		kit.JSON(w, r, http.StatusBadRequest, fieldFailure{Error: "The body must be a JSON object with name, permissions and an expiry"})
		return
	}
	expires, err := h.expiry(in)
	if err != nil {
		kit.JSON(w, r, http.StatusBadRequest, fieldFailure{Error: err.Error(), Field: "expires_at"})
		return
	}
	readOnly := true
	if in.ReadOnly != nil {
		readOnly = *in.ReadOnly
	}
	user := kit.User(r)
	ctx := kit.Access(r)
	value, tok, err := h.tokens.Create(r.Context(), admintoken.Creator{ID: user.ID, Username: user.Username, Holds: ctx.HasPermission},
		admintoken.Input{Name: in.Name, Full: in.Full, Permissions: in.Permissions, ReadOnly: readOnly, ExpiresAt: expires, AllowList: in.AllowList, Scope: in.Scope},
		auth.AllPermissions)
	if err != nil {
		if bad, ok := err.(*admintoken.InputError); ok {
			kit.JSON(w, r, http.StatusBadRequest, fieldFailure{Error: bad.Message, Field: bad.Field})
			return
		}
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.failed_make_api_token", nil))
		return
	}
	access := "read and write"
	if tok.ReadOnly {
		access = "read only"
	}
	allow := "any address"
	if len(tok.AllowList) > 0 {
		allow = strings.Join(tok.AllowList, ", ")
	}
	if tok.Scope == admintoken.ScopeSCIM {
		access = "SCIM provisioning"
	}
	perms := strings.Join(tok.Permissions, " ")
	if tok.Full {
		perms = "full access (follows the account): " + perms
	}
	_ = h.d.LogAction(r, "api_token_created", "API token "+tok.Name+" ("+tok.Hint()+"): "+access+", "+
		perms+"; expires "+tok.ExpiresAt.Format("2006-01-02")+"; from "+allow)
	kit.JSON(w, r, http.StatusCreated, struct {
		Success bool    `json:"success"`
		Data    created `json:"data"`
	}{true, created{Token: value, APIToken: h.toJSON(tok)}})
}

type expiryError string

func (e expiryError) Error() string { return string(e) }

func (h *handlers) expiry(in createInput) (time.Time, error) {
	text := strings.TrimSpace(in.ExpiresAt)
	switch {
	case text != "" && in.ExpiresInDays != 0:
		return time.Time{}, expiryError("Give either expires_at or expires_in_days, not both.")
	case in.ExpiresInDays != 0:
		if in.ExpiresInDays < 1 || in.ExpiresInDays > 366 {
			return time.Time{}, expiryError("expires_in_days must be between 1 and 366.")
		}
		return h.now().Add(time.Duration(in.ExpiresInDays) * 24 * time.Hour), nil
	case text == "":
		return time.Time{}, nil
	}
	if day, err := time.Parse("2006-01-02", text); err == nil {
		return day.Add(24*time.Hour - time.Second), nil
	}
	if at, err := time.Parse(time.RFC3339, text); err == nil {
		return at, nil
	}
	return time.Time{}, expiryError("The expiry must be a date like 2027-01-31 or a time like 2027-01-31T18:00:00Z.")
}

type permissionsData struct {
	// Permissions are the ones the caller holds, which a new token may get.
	Permissions []string `json:"permissions"`
	// All are every permission there is.
	All []string `json:"all"`
}

// permissions answers GET /api/panel/api-tokens/permissions.
func (h *handlers) permissions(w http.ResponseWriter, r *http.Request) {
	ctx := kit.Access(r)
	held := []string{}
	for _, p := range auth.AllPermissions {
		if ctx.HasPermission(p) {
			held = append(held, p)
		}
	}
	all := append([]string(nil), auth.AllPermissions...)
	sort.Strings(all)
	kit.OK(w, r, permissionsData{Permissions: held, All: all})
}

type account struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Role     string `json:"role"`
}

type currentData struct {
	APIToken tokenJSON `json:"api_token"`
	Account  account   `json:"account"`
	// Permissions are what the token may do now: its own permissions that
	// the account still holds, for a full token every permission the
	// account holds.
	Permissions []string `json:"permissions"`
	// Full says the token is full and may do what its account may do.
	Full bool `json:"full"`
}

// current answers GET /api/panel/api-tokens/current: the token the
// request came with, the account it acts as and what it may do now. A
// browser session has no token: 404.
func (h *handlers) current(w http.ResponseWriter, r *http.Request) {
	use := admintoken.FromRequest(r)
	if use == nil {
		kit.FailCode(w, r, http.StatusNotFound, kit.T(r, "api_errors.request_did_not_come_api_token", nil), "no_token")
		return
	}
	ctx := kit.Access(r)
	now := []string{}
	given := use.Token.Permissions
	if use.Full {
		given = auth.AllPermissions
	}
	for _, p := range given {
		if ctx.HasPermission(p) {
			now = append(now, p)
		}
	}
	user := kit.User(r)
	kit.OK(w, r, currentData{
		APIToken:    h.toJSON(use.Token),
		Account:     account{ID: user.ID, Username: user.Username, Role: user.Role},
		Permissions: now,
		Full:        use.Full,
	})
}

// revoked is the answer of a revoke: the token, and what ended with it.
type revoked struct {
	tokenJSON
	Ended admintoken.Made `json:"ended"`
}

// revoke answers DELETE /api/panel/api-tokens/{id}: one's own token, or
// any for a super admin. What the token made that is still open ends
// with it, in the same transaction; the audit entry counts it.
func (h *handlers) revoke(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	if parsed, ok := admintoken.Parse(id); ok {
		id = parsed
	}
	id = strings.TrimSuffix(strings.TrimPrefix(id, admintoken.Prefix), "_…")
	user := kit.User(r)
	tok, err := h.tokens.Get(r.Context(), id)
	if err != nil {
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.failed_revoke_api_token", nil))
		return
	}
	// Another account's token: super admins, and an API token of one only
	// when it carries all of the account's permissions
	if tok == nil || (tok.UserID != user.ID && !(access.IsSuperAdminRole(user.Role) && kit.RoleTrusted(r))) {
		kit.Fail(w, r, http.StatusNotFound, kit.T(r, "api_errors.api_token_not_found", nil))
		return
	}
	if !tok.RevokedAt.IsZero() {
		kit.OK(w, r, revoked{tokenJSON: h.toJSON(tok)})
		return
	}
	ending, err := h.tokens.Revoke(r.Context(), tok.ID, user.Username)
	if err != nil {
		kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.failed_revoke_api_token", nil))
		return
	}
	if ending == nil || ending.Token == nil {
		// Revoked by another request meanwhile
		if tok, err = h.tokens.Get(r.Context(), tok.ID); err != nil || tok == nil {
			kit.OK(w, r, nil)
			return
		}
		kit.OK(w, r, revoked{tokenJSON: h.toJSON(tok)})
		return
	}
	// audit actions: api_token_revoked
	_ = h.d.LogAction(r, ending.AuditAction(), ending.AuditText())
	answer := revoked{tokenJSON: h.toJSON(ending.Token), Ended: ending.Ended}
	answer.Accounts = ending.Accounts
	kit.OK(w, r, answer)
}
