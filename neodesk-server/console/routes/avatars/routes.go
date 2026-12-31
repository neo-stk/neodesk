// Package avatars serves the profile pictures of console users: the list
// of who has one and the pictures themselves, and lets each account
// upload or remove its own.
//
// An account with a role for the whole server sees everybody's picture and
// name. Any other account sees its own, those of the members of its
// organizations and those of the server's own staff: the accounts with a
// role for the whole server or in no organization.
package avatars

import (
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	avatarsvc "github.com/neodeskapp/neodesk/neodesk-server/console/avatars"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

type handlers struct {
	avatars *avatarsvc.Service
	db      *store.DB
	log     *kit.Logger
	audit   func(r *http.Request, action, details string) error
}

// Register adds the group's routes.
func Register(d *kit.Deps) {
	h := &handlers{avatars: d.Avatars, db: d.Store, log: d.Log.Child("Avatar"), audit: d.LogAction}
	if d.Audit == nil {
		h.audit = func(*http.Request, string, string) error { return nil }
	}
	r := d.Router
	r.Get("/api/users/avatars", h.list, d.RequireAuth, d.Limits.PanelRead.Middleware)
	// Every account asks for pictures, like the list: the users section,
	// which the other routes below /api/users belong to, does not guard it
	r.NoSection().Get("/api/users/{id}/avatar", h.picture, d.RequireAuth, d.Limits.PanelRead.Middleware)
	// Everyone changes their own picture, like their profile
	r.Put("/api/users/me/avatar", h.upload, d.RequireAuth, d.Limits.Upload.Middleware)
	r.Delete("/api/users/me/avatar", h.remove, d.RequireAuth)
}

// ownPicture is the answer of an upload or a removal: the new version of
// the picture, null when there is none.
type ownPicture struct {
	AvatarVersion *string `json:"avatar_version"`
}

// upload answers PUT /api/users/me/avatar. The body is the picture file
// itself, with its type as Content-Type: PNG, JPEG, WebP or GIF, at most
// 512 KB. It takes the place of the account's picture, also one from
// single sign-on, and stays when the account signs in with single
// sign-on again.
func (h *handlers) upload(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength > avatarsvc.MaxAvatarBytes {
		kit.FailCode(w, r, http.StatusRequestEntityTooLarge, kit.T(r, "api_errors.picture_too_large", nil), "too_large")
		return
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, avatarsvc.MaxAvatarBytes+1))
	if err != nil {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.picture_did_not_arrive", nil), "empty")
		return
	}
	declared := r.Header.Get("Content-Type")
	if !strings.HasPrefix(lowerASCII(strings.TrimSpace(declared)), "image/") {
		declared = ""
	}
	picture, err := h.avatars.SetUploadedPicture(r.Context(), kit.UserID(r), declared, data)
	if err != nil {
		var refusal *avatarsvc.Error
		if errors.As(err, &refusal) {
			status := http.StatusBadRequest
			if refusal.Code == "too_large" {
				status = http.StatusRequestEntityTooLarge
			}
			kit.FailCode(w, r, status, refusal.Message, refusal.Code)
			return
		}
		h.log.Error("upload error:", err)
		kit.Fail(w, r, http.StatusInternalServerError, "server_error")
		return
	}
	_ = h.audit(r, "profile_updated", "Uploaded a profile picture")
	kit.OK(w, r, ownPicture{AvatarVersion: &picture.Version})
}

// remove answers DELETE /api/users/me/avatar: the account's picture goes,
// wherever it came from. One from single sign-on comes back at the next
// sign-in when the identity provider still sends it.
func (h *handlers) remove(w http.ResponseWriter, r *http.Request) {
	removed, err := h.avatars.RemovePicture(r.Context(), kit.UserID(r))
	if err != nil {
		h.log.Error("remove error:", err)
		kit.Fail(w, r, http.StatusInternalServerError, "server_error")
		return
	}
	if removed {
		_ = h.audit(r, "profile_updated", "Removed the profile picture")
	}
	kit.OK(w, r, ownPicture{})
}

type directory struct {
	Users []avatarsvc.DirectoryEntry `json:"users"`
}

// people are the accounts whose name and picture the request's account
// sees, nil for all of them.
func (h *handlers) people(r *http.Request) (map[int64]bool, error) {
	ctx, user := r.Context(), kit.User(r)
	if user != nil && auth.IsServerLevel(user.Role) {
		return nil, nil
	}
	// A database without organizations (the console's own tests) has only
	// the server's staff
	var organizations int
	if err := h.db.QueryRow(ctx, h.db.Pick(
		`SELECT COUNT(*) FROM pragma_table_info('org_users') WHERE name = 'server_user_id'`,
		`SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'org_users' AND column_name = 'server_user_id'`)).
		Scan(&organizations); err != nil || organizations == 0 {
		return nil, err
	}
	rows, err := h.db.Query(ctx, `SELECT u.id, COALESCE(u.role, ''), COALESCE(o.org_id, '') FROM users u LEFT JOIN org_users o ON o.server_user_id = u.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	me := kit.UserID(r)
	seen, mine, members := map[int64]bool{me: true}, map[string]bool{}, map[int64][]string{}
	for rows.Next() {
		var id int64
		var role, org string
		if err := rows.Scan(&id, &role, &org); err != nil {
			return nil, err
		}
		switch {
		case org == "" || auth.IsServerLevel(role):
			seen[id] = true
		case id == me:
			mine[org] = true
		default:
			members[id] = append(members[id], org)
		}
	}
	for id, orgs := range members {
		seen[id] = seen[id] || slices.ContainsFunc(orgs, func(org string) bool { return mine[org] })
	}
	return seen, rows.Err()
}

// list answers GET /api/users/avatars: id, name and picture version of
// every user with a picture that the account sees (people).
func (h *handlers) list(w http.ResponseWriter, r *http.Request) {
	seen, err := h.people(r)
	var users []avatarsvc.DirectoryEntry
	if err == nil {
		users, err = h.avatars.ListDirectory(r.Context())
	}
	if err != nil {
		h.log.Error("list error:", err)
		kit.Fail(w, r, http.StatusInternalServerError, "server_error")
		return
	}
	if seen != nil {
		// The list is shared: the ones to answer go into a new one
		all := users
		users = make([]avatarsvc.DirectoryEntry, 0, len(all))
		for _, u := range all {
			if seen[u.ID] {
				users = append(users, u)
			}
		}
	}
	w.Header().Set("Cache-Control", "private, no-cache")
	kit.OK(w, r, directory{Users: users})
}

// picture answers GET /api/users/{id}/avatar with the stored bytes of a
// user's picture, 404 for one the account doesn't see (people).
//
// The ETag is the picture's version. An address with the current version
// as ?v= never changes, so the browser may keep its answer for a day; any
// other address is checked against the ETag each time. The headers keep a
// browser from reading the bytes as anything but a picture.
func (h *handlers) picture(w http.ResponseWriter, r *http.Request) {
	id := userID(r.PathValue("id"))
	if id == 0 {
		kit.Fail(w, r, http.StatusNotFound, "not_found")
		return
	}
	// An id the users table's integer column cannot hold belongs to no
	// user; PostgreSQL would refuse it as a query argument
	var row *avatarsvc.Avatar
	if id <= math.MaxInt32 {
		seen, err := h.people(r)
		if err == nil && (seen == nil || seen[id]) {
			row, err = h.avatars.GetAvatar(r.Context(), id)
		}
		if err != nil {
			h.log.Error("read error:", err)
			kit.Fail(w, r, http.StatusInternalServerError, "server_error")
			return
		}
	}
	header := w.Header()
	// A row without bytes is no picture
	if row == nil || len(row.Data) == 0 || !servable(lowerASCII(row.MimeType)) {
		header.Set("Cache-Control", "private, no-cache")
		kit.Fail(w, r, http.StatusNotFound, "not_found")
		return
	}
	etag := `"` + row.Version + `"`
	cache := "private, no-cache"
	if v, ok := queryText(r.URL.RawQuery, "v"); ok && v == row.Version {
		cache = "private, max-age=86400"
	}
	header.Set("Cache-Control", cache)
	header.Set("ETag", etag)
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Content-Security-Policy", "default-src 'none'")
	header.Set("Content-Disposition", "inline")
	header.Set("Cross-Origin-Resource-Policy", "same-origin")
	if matchesETag(strings.Join(r.Header.Values("If-None-Match"), ", "), etag) {
		// No Content-Type: the HTTP server takes it off every 304
		w.WriteHeader(http.StatusNotModified)
		return
	}
	header.Set("Content-Type", lowerASCII(row.MimeType))
	header.Set("Content-Length", strconv.Itoa(len(row.Data)))
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(row.Data)
	}
}

// userID reads the id of a picture address: one to ten digits. Anything
// else, and zero, is 0.
func userID(text string) int64 {
	if len(text) < 1 || len(text) > 10 {
		return 0
	}
	for i := 0; i < len(text); i++ {
		if text[i] < '0' || text[i] > '9' {
			return 0
		}
	}
	id, _ := strconv.ParseInt(text, 10, 64)
	return id
}

// servable reports the picture types the console sends.
func servable(mime string) bool {
	switch mime {
	case avatarsvc.TypePNG, avatarsvc.TypeJPEG, avatarsvc.TypeWebP, avatarsvc.TypeGIF:
		return true
	}
	return false
}

// matchesETag reports whether an If-None-Match header names the ETag:
// one of its comma-separated entries, with or without "W/" in front, is
// the ETag exactly. "*" matches nothing.
func matchesETag(header, etag string) bool {
	if header == "" {
		return false
	}
	for _, entry := range strings.Split(httpx.Latin1(header), ",") {
		if strings.TrimPrefix(strings.TrimFunc(entry, isJSSpace), "W/") == etag {
			return true
		}
	}
	return false
}

// isJSSpace reports what JavaScript's trim removes.
func isJSSpace(r rune) bool {
	switch r {
	case '\t', '\n', '\v', '\f', '\r', ' ', 0xa0, 0x1680, 0x2028, 0x2029, 0x202f, 0x205f, 0x3000, 0xfeff:
		return true
	}
	return r >= 0x2000 && r <= 0x200a
}

func lowerASCII(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, s)
}

// queryText returns a parameter of the query when the query gives it once
// as plain text. ok is false when it is missing, repeated or written with
// brackets (v[]=, v[x]=), which the old console read as a list or an
// object.
func queryText(rawQuery, name string) (value string, ok bool) {
	seen := 0
	for _, pair := range strings.Split(rawQuery, "&") {
		if pair == "" {
			continue
		}
		rawKey, rawValue, _ := strings.Cut(pair, "=")
		key := queryDecode(rawKey)
		switch {
		case key == name:
			seen++
			value = queryDecode(rawValue)
		case strings.HasPrefix(key, name+"["):
			return "", false
		}
	}
	return value, seen == 1
}

// queryDecode decodes one key or value of a query: "+" is a space, and a
// text whose escapes do not decode stays as it is.
func queryDecode(s string) string {
	s = strings.ReplaceAll(s, "+", " ")
	if decoded, err := url.PathUnescape(s); err == nil {
		return decoded
	}
	return s
}
