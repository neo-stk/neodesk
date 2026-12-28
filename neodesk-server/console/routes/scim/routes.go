// Package scim is the SCIM 2.0 provisioning API at /scim/v2 (package
// console/scim has the resources and the store). Only an API token of
// the scope "scim" reaches it (console/apitokens.go); it acts as the
// account that made the token, with that account's say over other
// accounts, and every change is in the audit log under it.
//
//	GET    /scim/v2/ServiceProviderConfig, /ResourceTypes, /Schemas
//	GET    /scim/v2/Users?filter=userName eq "x"&startIndex=1&count=100
//	POST   /scim/v2/Users
//	GET    /scim/v2/Users/{id}
//	PUT    /scim/v2/Users/{id}
//	PATCH  /scim/v2/Users/{id}
//	DELETE /scim/v2/Users/{id}
//	the same for /scim/v2/Groups
package scim

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/neodeskapp/neodesk/neodesk-server/humanize"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/admintoken"
	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/users"
	"github.com/neodeskapp/neodesk/neodesk-server/console/saml"
	"github.com/neodeskapp/neodesk/neodesk-server/console/scim"
)

// maxBody is the largest request body read.
const maxBody = 1_000_000

type handlers struct {
	d     *kit.Deps
	store *scim.Store
	prov  *users.Provisioning
}

// Register adds the routes and makes the tables.
func Register(d *kit.Deps) {
	h := &handlers{d: d, store: scim.NewStore(d.Store, nil), prov: users.NewProvisioning(d)}
	// The accounts section: reading needs read, changes need write
	r := d.Router.Section("users")
	r.Get("/scim/v2/ServiceProviderConfig", h.spConfig, h.token)
	r.Get("/scim/v2/ResourceTypes", h.resourceTypes, h.token)
	r.Get("/scim/v2/Schemas", h.schemas, h.token)
	r.Get("/scim/v2/Users", h.listUsers, h.token)
	r.Post("/scim/v2/Users", h.createUser, h.token)
	r.Get("/scim/v2/Users/{id}", h.getUser, h.token)
	r.Put("/scim/v2/Users/{id}", h.putUser, h.token)
	r.Patch("/scim/v2/Users/{id}", h.patchUser, h.token)
	r.Delete("/scim/v2/Users/{id}", h.deleteUser, h.token)
	r.Get("/scim/v2/Groups", h.listGroups, h.token)
	r.Post("/scim/v2/Groups", h.createGroup, h.token)
	r.Get("/scim/v2/Groups/{id}", h.getGroup, h.token)
	r.Put("/scim/v2/Groups/{id}", h.putGroup, h.token)
	r.Patch("/scim/v2/Groups/{id}", h.patchGroup, h.token)
	r.Delete("/scim/v2/Groups/{id}", h.deleteGroup, h.token)
}

// token lets only a request signed in with a SCIM token through; the
// pipeline has refused other tokens already.
func (h *handlers) token(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		use := admintoken.FromRequest(r)
		if use == nil || use.Token.Scope != admintoken.ScopeSCIM || kit.User(r) == nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="NeoDesk SCIM"`)
			fail(w, &scim.Error{Status: http.StatusUnauthorized, Detail: "A SCIM token is required: make one under API tokens"})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// --- answers ---------------------------------------------------------------

func write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/scim+json; charset=utf-8")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

type errorJSON struct {
	Schemas  []string `json:"schemas"`
	Status   string   `json:"status"`
	ScimType string   `json:"scimType,omitempty"`
	Detail   string   `json:"detail"`
}

func fail(w http.ResponseWriter, e *scim.Error) {
	write(w, e.Status, errorJSON{Schemas: []string{scim.SchemaError}, Status: strconv.Itoa(e.Status), ScimType: e.ScimType, Detail: e.Detail})
}

// failErr answers an error of the store or the account steps.
func (h *handlers) failErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, users.ErrNoAccount):
		fail(w, scim.ErrNotFound)
	case errors.Is(err, users.ErrNotYours):
		fail(w, &scim.Error{Status: http.StatusForbidden, Detail: "The account that made this token may not change this account"})
	case errors.Is(err, users.ErrLastSuperAdmin):
		fail(w, &scim.Error{Status: http.StatusConflict, ScimType: "mutability", Detail: "The last Super admin that can sign in can't be deactivated or deleted"})
	default:
		e := scim.AsError(err)
		if e.Status >= 500 {
			h.d.Log.Error("[SCIM] "+r.Method+" "+r.URL.Path+":", err)
		}
		fail(w, e)
	}
}

type listJSON struct {
	Schemas      []string `json:"schemas"`
	TotalResults int      `json:"totalResults"`
	StartIndex   int      `json:"startIndex"`
	ItemsPerPage int      `json:"itemsPerPage"`
	Resources    []any    `json:"Resources"`
}

// base is the address of /scim/v2, from the console's address.
func (h *handlers) base(r *http.Request) string {
	if h.d.Authn != nil {
		if v, _ := h.d.Authn.ServerConfig(r.Context(), "oidc.panel_url"); strings.TrimSpace(v) != "" {
			return strings.TrimRight(strings.TrimSpace(v), "/") + "/scim/v2"
		}
	}
	if h.d.Mail != nil {
		if b := strings.TrimRight(h.d.Mail.GetPanelBaseURL(), "/"); b != "" {
			return b + "/scim/v2"
		}
	}
	scheme := "http"
	if kit.Secure(r) {
		scheme = "https"
	}
	return scheme + "://" + r.Host + "/scim/v2"
}

// page reads startIndex and count.
func page(r *http.Request) (start, count int) {
	start, count = 1, 100
	if v, err := strconv.Atoi(r.URL.Query().Get("startIndex")); err == nil && v > 1 {
		start = v
	}
	if v, err := strconv.Atoi(r.URL.Query().Get("count")); err == nil && v >= 0 {
		count = v
	}
	if count > scim.MaxResults {
		count = scim.MaxResults
	}
	return start, count
}

func pathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

func readBody(r *http.Request) ([]byte, error) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		return nil, &scim.Error{Status: 400, ScimType: "invalidSyntax", Detail: "The body could not be read"}
	}
	if len(raw) > maxBody {
		return nil, &scim.Error{Status: 413, Detail: "The body is larger than " + humanize.System(time.UTC).Bytes(maxBody)}
	}
	return raw, nil
}

func readObject(r *http.Request) (map[string]any, error) {
	raw, err := readBody(r)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil || m == nil {
		return nil, &scim.Error{Status: 400, ScimType: "invalidSyntax", Detail: "The body must be a JSON object"}
	}
	return m, nil
}

// --- discovery ---------------------------------------------------------------

func (h *handlers) spConfig(w http.ResponseWriter, r *http.Request) {
	type supported struct {
		Supported bool `json:"supported"`
	}
	write(w, http.StatusOK, map[string]any{
		"schemas":          []string{scim.SchemaSPConfig},
		"documentationUri": "https://neode.sk/docs/people/scim",
		"patch":            supported{true},
		"bulk":             map[string]any{"supported": false, "maxOperations": 0, "maxPayloadSize": 0},
		"filter":           map[string]any{"supported": true, "maxResults": scim.MaxResults},
		"changePassword":   supported{false},
		"sort":             supported{false},
		"etag":             supported{false},
		"authenticationSchemes": []map[string]any{{
			"type": "oauthbearertoken", "name": "Bearer token", "primary": true,
			"description": "A NeoDesk API token of the scope SCIM, in the Authorization header",
		}},
		"meta": map[string]any{"resourceType": "ServiceProviderConfig", "location": h.base(r) + "/ServiceProviderConfig"},
	})
}

func (h *handlers) resourceTypes(w http.ResponseWriter, r *http.Request) {
	base := h.base(r)
	types := []any{
		map[string]any{"schemas": []string{scim.SchemaResourceType}, "id": "User", "name": "User", "endpoint": "/Users",
			"schema": scim.SchemaUser, "meta": map[string]any{"resourceType": "ResourceType", "location": base + "/ResourceTypes/User"}},
		map[string]any{"schemas": []string{scim.SchemaResourceType}, "id": "Group", "name": "Group", "endpoint": "/Groups",
			"schema": scim.SchemaGroup, "meta": map[string]any{"resourceType": "ResourceType", "location": base + "/ResourceTypes/Group"}},
	}
	write(w, http.StatusOK, listJSON{Schemas: []string{scim.SchemaListResponse}, TotalResults: 2, StartIndex: 1, ItemsPerPage: 2, Resources: types})
}

func attr(name, typ string, required bool, mutability string) map[string]any {
	return map[string]any{"name": name, "type": typ, "multiValued": false, "required": required,
		"caseExact": false, "mutability": mutability, "returned": "default", "uniqueness": "none"}
}

func (h *handlers) schemas(w http.ResponseWriter, r *http.Request) {
	user := map[string]any{"schemas": []string{scim.SchemaSchema}, "id": scim.SchemaUser, "name": "User", "attributes": []any{
		attr("userName", "string", true, "immutable"), attr("displayName", "string", false, "readWrite"),
		attr("externalId", "string", false, "readWrite"), attr("active", "boolean", false, "readWrite"),
		map[string]any{"name": "emails", "type": "complex", "multiValued": true, "required": false, "mutability": "readWrite", "returned": "default"},
		map[string]any{"name": "groups", "type": "complex", "multiValued": true, "required": false, "mutability": "readOnly", "returned": "default"},
	}}
	group := map[string]any{"schemas": []string{scim.SchemaSchema}, "id": scim.SchemaGroup, "name": "Group", "attributes": []any{
		attr("displayName", "string", true, "readWrite"), attr("externalId", "string", false, "readWrite"),
		map[string]any{"name": "members", "type": "complex", "multiValued": true, "required": false, "mutability": "readWrite", "returned": "default"},
	}}
	write(w, http.StatusOK, listJSON{Schemas: []string{scim.SchemaListResponse}, TotalResults: 2, StartIndex: 1, ItemsPerPage: 2, Resources: []any{user, group}})
}

// --- users -------------------------------------------------------------------

func (h *handlers) listUsers(w http.ResponseWriter, r *http.Request) {
	f, err := scim.ParseFilter(r.URL.Query().Get("filter"))
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	start, count := page(r)
	list, total, err := h.store.Users(r.Context(), f, start, count)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	base := h.base(r)
	out := listJSON{Schemas: []string{scim.SchemaListResponse}, TotalResults: total, StartIndex: start, ItemsPerPage: len(list), Resources: []any{}}
	for _, u := range list {
		out.Resources = append(out.Resources, u.JSON(base))
	}
	write(w, http.StatusOK, out)
}

func (h *handlers) getUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		fail(w, scim.ErrNotFound)
		return
	}
	u, err := h.store.User(r.Context(), id)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	write(w, http.StatusOK, u.JSON(h.base(r)))
}

// cleanUserName is the account name SCIM's userName gives: trimmed and in
// lower case, as SAML keeps it.
func cleanUserName(raw string) (string, error) {
	name := strings.ToLower(strings.TrimSpace(raw))
	if name == "" || len([]rune(name)) > 100 || strings.IndexFunc(name, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return "", &scim.Error{Status: 400, ScimType: "invalidValue", Detail: "userName must have 1 to 100 characters without spaces"}
	}
	return name, nil
}

// newRole is the role of an account SCIM makes: SAML's default role when
// SAML is set up, else Viewer. A group map of the sign-in sets it again.
func (h *handlers) newRole(r *http.Request) string {
	if c, err := saml.New(h.d.Store, nil, nil).Load(r.Context()); err == nil && c.MetadataXML != "" && c.DefaultRole != "" {
		return c.DefaultRole
	}
	return "viewer"
}

func (h *handlers) createUser(w http.ResponseWriter, r *http.Request) {
	body, err := readObject(r)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	change, err := scim.UserFromJSON(body)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	name, err := cleanUserName(*change.UserName)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	ctx := r.Context()
	if !kit.Access(r).HasPermission("user.create") {
		fail(w, &scim.Error{Status: http.StatusForbidden, Detail: "The token may not make accounts"})
		return
	}
	if taken, err := h.store.NameTaken(ctx, name, 0); err != nil {
		h.failErr(w, r, err)
		return
	} else if taken {
		fail(w, &scim.Error{Status: http.StatusConflict, ScimType: "uniqueness", Detail: "An account with this userName exists"})
		return
	}
	account, err := h.d.Authn.SCIMUser(ctx, name, h.newRole(r))
	if errors.Is(err, authn.ErrUsernameCollision) {
		fail(w, &scim.Error{Status: http.StatusConflict, ScimType: "uniqueness", Detail: "An account with this userName exists"})
		return
	}
	if err != nil || account == nil {
		h.failErr(w, r, fmt.Errorf("make account: %w", err))
		return
	}
	id := int64(account.ID.V)
	if err := h.store.Track(ctx, id, change.ExternalID); err != nil {
		h.failErr(w, r, err)
		return
	}
	if err := h.store.SetProfile(ctx, id, change.Email, change.DisplayName); err != nil {
		h.failErr(w, r, err)
		return
	}
	if err := h.d.LogAction(r, "scim_user_created", "SCIM made account "+name); err != nil {
		h.failErr(w, r, err)
		return
	}
	if use := admintoken.FromRequest(r); use != nil && use.Token != nil && h.d.AdminTokens != nil {
		if err := h.d.AdminTokens.NoteAccount(ctx, use.Token.ID, id); err != nil {
			h.failErr(w, r, err)
			return
		}
	}
	if change.Active != nil && !*change.Active {
		if err := h.prov.SetActive(r, id, false); err != nil {
			h.failErr(w, r, err)
			return
		}
	}
	u, err := h.store.User(ctx, id)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	out := u.JSON(h.base(r))
	w.Header().Set("Location", out.Meta.Location)
	write(w, http.StatusCreated, out)
}

// applyUser changes a SCIM-visible account: the external id, address and
// name, and active (as Disable account does). The user name can't
// change: the account's name is its key in sign-ins and in the history.
func (h *handlers) applyUser(w http.ResponseWriter, r *http.Request, id int64, c scim.UserChange) bool {
	ctx := r.Context()
	u, err := h.store.User(ctx, id)
	if err != nil {
		h.failErr(w, r, err)
		return false
	}
	if c.UserName != nil && !strings.EqualFold(strings.TrimSpace(*c.UserName), u.UserName) {
		fail(w, &scim.Error{Status: http.StatusBadRequest, ScimType: "mutability", Detail: "userName can't be changed"})
		return false
	}
	if !kit.Access(r).HasPermission("user.edit") {
		fail(w, &scim.Error{Status: http.StatusForbidden, Detail: "The token may not change accounts"})
		return false
	}
	// The rule of the Users page, for the profile as for active
	if err := h.prov.MayChange(r, id); err != nil {
		h.failErr(w, r, err)
		return false
	}
	if c.Active != nil && *c.Active != u.Active {
		if err := h.prov.SetActive(r, id, *c.Active); err != nil {
			h.failErr(w, r, err)
			return false
		}
	}
	if err := h.store.SetProfile(ctx, id, c.Email, c.DisplayName); err != nil {
		h.failErr(w, r, err)
		return false
	}
	if err := h.store.Track(ctx, id, c.ExternalID); err != nil {
		h.failErr(w, r, err)
		return false
	}
	if c.Email != nil || c.DisplayName != nil || c.ExternalID != nil {
		if err := h.d.LogAction(r, "scim_user_updated", "SCIM changed account "+u.UserName); err != nil {
			h.failErr(w, r, err)
			return false
		}
	}
	return true
}

func (h *handlers) answerUser(w http.ResponseWriter, r *http.Request, id int64) {
	u, err := h.store.User(r.Context(), id)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	write(w, http.StatusOK, u.JSON(h.base(r)))
}

func (h *handlers) putUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		fail(w, scim.ErrNotFound)
		return
	}
	body, err := readObject(r)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	change, err := scim.UserFromJSON(body)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	if h.applyUser(w, r, id, change) {
		h.answerUser(w, r, id)
	}
}

func (h *handlers) patchUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		fail(w, scim.ErrNotFound)
		return
	}
	raw, err := readBody(r)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	p, err := scim.ParsePatch(raw)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	change, err := scim.UserPatch(p)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	if h.applyUser(w, r, id, change) {
		h.answerUser(w, r, id)
	}
}

func (h *handlers) deleteUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		fail(w, scim.ErrNotFound)
		return
	}
	if _, err := h.store.User(r.Context(), id); err != nil {
		h.failErr(w, r, err)
		return
	}
	if !kit.Access(r).HasPermission("user.delete") {
		fail(w, &scim.Error{Status: http.StatusForbidden, Detail: "The token may not delete accounts"})
		return
	}
	if err := h.prov.Delete(r, id); err != nil {
		h.failErr(w, r, err)
		return
	}
	if err := h.store.Forget(r.Context(), id); err != nil {
		h.failErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// --- groups ------------------------------------------------------------------

// withMembers is false for excludedAttributes=members, which Entra ID sends.
func withMembers(r *http.Request) bool {
	for _, a := range strings.Split(r.URL.Query().Get("excludedAttributes"), ",") {
		if strings.EqualFold(strings.TrimSpace(a), "members") {
			return false
		}
	}
	return true
}

func (h *handlers) listGroups(w http.ResponseWriter, r *http.Request) {
	f, err := scim.ParseFilter(r.URL.Query().Get("filter"))
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	start, count := page(r)
	members := withMembers(r)
	list, total, err := h.store.Groups(r.Context(), f, start, count, members)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	base := h.base(r)
	out := listJSON{Schemas: []string{scim.SchemaListResponse}, TotalResults: total, StartIndex: start, ItemsPerPage: len(list), Resources: []any{}}
	for _, g := range list {
		out.Resources = append(out.Resources, g.JSON(base, members))
	}
	write(w, http.StatusOK, out)
}

func (h *handlers) answerGroup(w http.ResponseWriter, r *http.Request, id int64, status int) {
	members := withMembers(r)
	g, err := h.store.Group(r.Context(), id, members)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	out := g.JSON(h.base(r), members)
	if status == http.StatusCreated {
		w.Header().Set("Location", out.Meta.Location)
	}
	write(w, status, out)
}

func (h *handlers) getGroup(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		fail(w, scim.ErrNotFound)
		return
	}
	h.answerGroup(w, r, id, http.StatusOK)
}

func (h *handlers) mayEditGroups(w http.ResponseWriter, r *http.Request) bool {
	if !kit.Access(r).HasPermission("user.edit") {
		fail(w, &scim.Error{Status: http.StatusForbidden, Detail: "The token may not change user groups"})
		return false
	}
	return true
}

// membersChange checks a change of a group's members against the token's
// account (users.Provisioning.MayChangeMembers), for the accounts that
// join or leave only. note names them for the audit entry. It answers and
// returns false when the change is refused.
func (h *handlers) membersChange(w http.ResponseWriter, r *http.Request, joined, left []int64) (note string, ok bool) {
	for _, part := range []struct {
		what string
		ids  []int64
	}{{"joined", joined}, {"left", left}} {
		names, err := h.prov.MayChangeMembers(r, part.ids)
		if err != nil {
			h.failErr(w, r, err)
			return "", false
		}
		if len(names) == 0 {
			continue
		}
		more := ""
		if n := len(names) - membersNamed; n > 0 {
			names, more = names[:membersNamed], fmt.Sprintf(" and %d more", n)
		}
		note += "; " + part.what + ": " + strings.Join(names, ", ") + more
	}
	return note, true
}

// membersNamed is how many accounts an audit entry of a group names.
const membersNamed = 20

func (h *handlers) createGroup(w http.ResponseWriter, r *http.Request) {
	body, err := readObject(r)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	change, err := scim.GroupFromJSON(body)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	if !h.mayEditGroups(w, r) {
		return
	}
	ctx := r.Context()
	if taken, err := h.store.GroupNameTaken(ctx, *change.DisplayName, 0); err != nil {
		h.failErr(w, r, err)
		return
	} else if taken {
		fail(w, &scim.Error{Status: http.StatusConflict, ScimType: "uniqueness", Detail: "A user group with this displayName exists"})
		return
	}
	joined, _, err := h.store.MembershipChange(ctx, 0, change)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	note, ok := h.membersChange(w, r, joined, nil)
	if !ok {
		return
	}
	id, err := h.store.CreateGroup(ctx, change)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	if err := h.d.LogAction(r, "scim_group_created", "SCIM made user group "+*change.DisplayName+note); err != nil {
		h.failErr(w, r, err)
		return
	}
	h.answerGroup(w, r, id, http.StatusCreated)
}

func (h *handlers) changeGroup(w http.ResponseWriter, r *http.Request, id int64, c scim.GroupChange) {
	ctx := r.Context()
	g, err := h.store.Group(ctx, id, false)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	if !h.mayEditGroups(w, r) {
		return
	}
	if c.DisplayName != nil {
		if *c.DisplayName == "" {
			fail(w, &scim.Error{Status: 400, ScimType: "invalidValue", Detail: "displayName can't be empty"})
			return
		}
		if taken, err := h.store.GroupNameTaken(ctx, *c.DisplayName, id); err != nil {
			h.failErr(w, r, err)
			return
		} else if taken {
			fail(w, &scim.Error{Status: http.StatusConflict, ScimType: "uniqueness", Detail: "A user group with this displayName exists"})
			return
		}
	}
	joined, left, err := h.store.MembershipChange(ctx, id, c)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	note, ok := h.membersChange(w, r, joined, left)
	if !ok {
		return
	}
	if err := h.store.ChangeGroup(ctx, id, c); err != nil {
		h.failErr(w, r, err)
		return
	}
	if err := h.d.LogAction(r, "scim_group_updated", "SCIM changed user group "+g.DisplayName+note); err != nil {
		h.failErr(w, r, err)
		return
	}
	h.answerGroup(w, r, id, http.StatusOK)
}

func (h *handlers) putGroup(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		fail(w, scim.ErrNotFound)
		return
	}
	body, err := readObject(r)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	change, err := scim.GroupFromJSON(body)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	if !change.SetMembers {
		change.Members, change.SetMembers = []int64{}, true
	}
	h.changeGroup(w, r, id, change)
}

func (h *handlers) patchGroup(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		fail(w, scim.ErrNotFound)
		return
	}
	raw, err := readBody(r)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	p, err := scim.ParsePatch(raw)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	change, err := scim.GroupPatch(p)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	h.changeGroup(w, r, id, change)
}

// deleteGroup deletes a group SCIM made as Delete on the user groups page
// does: its access policy and the role limits that name it go too.
func (h *handlers) deleteGroup(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		fail(w, scim.ErrNotFound)
		return
	}
	ctx := r.Context()
	g, err := h.store.Group(ctx, id, false)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	if !h.mayEditGroups(w, r) {
		return
	}
	// Deleting the group takes everybody out, also who SCIM doesn't see
	members, err := h.d.Access.UserGroupMembers(ctx, id)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	left := make([]int64, len(members))
	for i, member := range members {
		left[i] = member.ID
	}
	note, ok := h.membersChange(w, r, nil, left)
	if !ok {
		return
	}
	guid, err := h.store.GroupGUID(ctx, id)
	if err != nil {
		h.failErr(w, r, err)
		return
	}
	if err := h.d.Access.KeepGroupLimits(ctx, guid); err != nil {
		h.failErr(w, r, err)
		return
	}
	if _, err := h.d.Access.SavePolicy(ctx, access.SubjectGroup, guid, nil, nil); err != nil {
		h.failErr(w, r, err)
		return
	}
	if err := h.d.DeviceGroups.DeleteUserGroup(ctx, guid); err != nil {
		h.failErr(w, r, err)
		return
	}
	if err := h.store.ForgetGroup(ctx, id); err != nil {
		h.failErr(w, r, err)
		return
	}
	if err := h.d.LogAction(r, "scim_group_deleted", "SCIM deleted user group "+g.DisplayName+note); err != nil {
		h.failErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
