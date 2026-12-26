// Package neopbx holds the routes of the link to a NeoPBX phone system
// (package console/neopbx, docs/neopbx.md):
//
//	GET  /api/integrations/neopbx            the settings, the token as set or not (server.config)
//	PUT  /api/integrations/neopbx            {enabled, url, token, extensions, match_email} (server.config)
//	POST /api/integrations/neopbx/test       ask NeoPBX with the stored settings (server.config)
//	GET  /api/integrations/neopbx/contacts   ?number= (E.164) or ?q=: people and their computers,
//	                                         for NeoPBX's lookup provider (device.view and user.view)
//	GET  /api/integrations/neopbx/me         whether the signed-in person can call, and from which extension
//	POST /api/integrations/neopbx/call       {number}: a call from the signed-in person's extension;
//	                                         an API token only with full access
//	GET  /api/integrations/neopbx/incoming   the calls that ring at the signed-in person's extension now,
//	                                         with the people the caller's number belongs to
//
// Every change writes an audit entry; making a call does too. The token
// is answered only as set or not, and never leaves for another server.
package neopbx

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/admintoken"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	core "github.com/neodeskapp/neodesk/neodesk-server/console/neopbx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/emailchange"
)

// Permission is what the settings need.
const Permission = "server.config"

type extensionEntry struct {
	id, number string
	missing    bool
	at         time.Time
}

type handlers struct {
	d      *kit.Deps
	state  *core.StateCache
	client func(base, token string) *http.Client

	mu   sync.Mutex
	exts map[int64]extensionEntry
}

// extensionFor is how long a person's extension is remembered.
const extensionFor = 5 * time.Minute

// missingExtensionFor is how long the absence of a person's extension is
// remembered, so accounts without an extension do not walk NeoPBX's pages on
// every console load.
const missingExtensionFor = 60 * time.Second

// Register adds the routes.
func Register(d *kit.Deps) {
	h := &handlers{d: d, state: core.NewStateCache(2*time.Second, nil), exts: map[int64]extensionEntry{}}
	h.client = func(string, string) *http.Client {
		var g *integrations.Guard
		if d.Integrations != nil {
			g = d.Integrations.Guard()
		}
		if g == nil {
			g = &integrations.Guard{}
		}
		c := g.HTTPClient(core.Timeout)
		// The token goes to the stored address and nowhere else
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		return c
	}
	if d.Jobs != nil {
		d.Jobs.Add("neopbx events", h.state.Run)
	}
	register(d, h)
}

func register(d *kit.Deps, h *handlers) {
	r := d.Router
	perm := d.RequirePermission(Permission)
	const base = "/api/integrations/neopbx"
	r.Get(base, h.get, d.RequireAuth, perm)
	r.Put(base, h.put, d.RequireAuth, perm)
	r.Post(base+"/test", h.test, d.RequireAuth, perm)
	r.Get(base+"/contacts", h.contacts, d.RequireAuth, d.RequirePermission("device.view"))
	r.Get(base+"/me", h.me, d.RequireAuth)
	r.Post(base+"/call", h.call, d.RequireAuth)
	r.Get(base+"/incoming", h.incoming, d.RequireAuth)
}

func (h *handlers) box() *integrations.Box {
	if h.d.Integrations == nil {
		return nil
	}
	return h.d.Integrations.Box()
}

func (h *handlers) fail(w http.ResponseWriter, r *http.Request, err error) {
	kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.neopbx_failed", nil))
	h.d.Log.Child("NEOPBX").Error("link: " + err.Error())
}

func (h *handlers) get(w http.ResponseWriter, r *http.Request) {
	s, err := core.Load(r.Context(), h.d.Store)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	kit.OK(w, r, core.ViewOf(s))
}

type putBody struct {
	Enabled    *bool              `json:"enabled"`
	URL        *string            `json:"url"`
	Token      *string            `json:"token"`
	Extensions *map[string]string `json:"extensions"`
	MatchEmail *bool              `json:"match_email"`
}

func (h *handlers) put(w http.ResponseWriter, r *http.Request) {
	var b putBody
	if err := kit.Bind(r, &b); err != nil {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.neopbx_body", nil))
		return
	}
	ctx := r.Context()
	s, err := core.Load(ctx, h.d.Store)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	before := s
	if b.URL != nil {
		if strings.TrimSpace(*b.URL) == "" {
			s.URL = ""
		} else {
			u, err := core.CheckURL(*b.URL)
			if err != nil {
				kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.neopbx_address", nil), "address")
				return
			}
			s.URL = u
		}
	}
	box := h.box()
	// A token belongs to its server: another one needs it again
	if !core.SameServer(s.URL, before.URL) && (b.Token == nil || *b.Token == integrations.Mask) {
		s.Token = ""
	}
	if b.Token != nil && *b.Token != integrations.Mask {
		if tok := strings.TrimSpace(*b.Token); tok == "" {
			s.Token = ""
		} else {
			if len(tok) > 512 || s.URL == "" {
				kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.neopbx_token", nil), "token")
				return
			}
			sealed, err := core.Seal(box, "token", core.Host(s.URL), tok)
			if err != nil {
				h.fail(w, r, err)
				return
			}
			s.Token = sealed
		}
	}
	if b.Extensions != nil {
		next := map[string]string{}
		for account, ext := range *b.Extensions {
			ext = strings.TrimSpace(ext)
			if _, err := strconv.ParseInt(account, 10, 64); err != nil || (ext != "" && !core.ValidExtension(ext)) {
				kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.neopbx_extension", nil), "extension")
				return
			}
			if ext != "" {
				next[account] = ext
			}
		}
		if len(next) > 10000 {
			kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.neopbx_extension", nil), "extension")
			return
		}
		s.Extensions = next
	}
	if b.Enabled != nil {
		s.Enabled = *b.Enabled
	}
	if b.MatchEmail != nil {
		s.MatchEmail = *b.MatchEmail
	}
	if s.Enabled && (s.URL == "" || s.Token == "") {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.neopbx_incomplete", nil), "incomplete")
		return
	}
	if err := core.Save(ctx, h.d.Store, s); err != nil {
		h.fail(w, r, err)
		return
	}
	h.forget()
	_ = h.d.LogAction(r, "neopbx_link_changed", changes(before, s))
	kit.OK(w, r, core.ViewOf(s))
}

// changes names what a save changed, for the audit entry; never the token.
func changes(a, b core.Settings) string {
	var out []string
	if a.Enabled != b.Enabled {
		out = append(out, "enabled "+strconv.FormatBool(b.Enabled))
	}
	if a.URL != b.URL {
		out = append(out, "address "+b.URL)
	}
	if a.Token != b.Token {
		if b.Token == "" {
			out = append(out, "token removed")
		} else {
			out = append(out, "token replaced")
		}
	}
	if a.MatchEmail != b.MatchEmail {
		out = append(out, "e-mail matching "+map[bool]string{true: "on", false: "off"}[b.MatchEmail])
	}
	if len(a.Extensions) != len(b.Extensions) {
		out = append(out, "extensions "+strconv.Itoa(len(b.Extensions)))
	} else {
		for k, v := range b.Extensions {
			if a.Extensions[k] != v {
				out = append(out, "extensions "+strconv.Itoa(len(b.Extensions)))
				break
			}
		}
	}
	if len(out) == 0 {
		return "NeoPBX link saved without changes"
	}
	return "NeoPBX link: " + strings.Join(out, ", ")
}

func (h *handlers) forget() {
	h.state.Reset()
	h.mu.Lock()
	h.exts = map[int64]extensionEntry{}
	h.mu.Unlock()
}

// open is the client of the stored settings; ok is false (and the answer
// written) when the link is off or incomplete.
func (h *handlers) open(w http.ResponseWriter, r *http.Request, needEnabled bool) (*core.Client, core.Settings, bool) {
	s, err := core.Load(r.Context(), h.d.Store)
	if err != nil {
		h.fail(w, r, err)
		return nil, s, false
	}
	if s.URL == "" || s.Token == "" || (needEnabled && !s.Enabled) {
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.neopbx_off", nil), core.FailOff)
		return nil, s, false
	}
	tok, err := core.Open(h.box(), "token", core.Host(s.URL), s.Token)
	if err != nil {
		h.fail(w, r, err)
		return nil, s, false
	}
	return &core.Client{Base: s.URL, Token: tok, HTTP: h.client(s.URL, tok)}, s, true
}

// refused answers a failed request to NeoPBX with its code. Any other
// error is the console's own, such as its database's.
func (h *handlers) refused(w http.ResponseWriter, r *http.Request, err error) {
	var e *core.Error
	if !errors.As(err, &e) {
		h.fail(w, r, err)
		return
	}
	code := core.CodeOf(err)
	status := http.StatusBadGateway
	if code == core.FailNoExtension {
		status = http.StatusConflict
	}
	kit.FailCode(w, r, status, kit.T(r, "api_errors.neopbx_"+code, nil), code)
}

func (h *handlers) test(w http.ResponseWriter, r *http.Request) {
	c, _, ok := h.open(w, r, false)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), core.Timeout)
	defer cancel()
	start := time.Now()
	err := c.Check(ctx)
	out := map[string]any{"ok": err == nil, "error": "", "duration_ms": time.Since(start).Milliseconds()}
	if err != nil {
		out["error"] = core.CodeOf(err)
	}
	kit.OK(w, r, out)
}

// device is a computer as the lookup provider reads it.
type device struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Online     bool   `json:"online"`
	ConnectURL string `json:"connect_url"`
}

// contact is a person as the lookup provider reads it.
type contact struct {
	ID      string   `json:"id"`
	Kind    string   `json:"kind"`
	Name    string   `json:"name"`
	Company string   `json:"company"`
	Email   string   `json:"email"`
	Phone   string   `json:"phone"`
	OpenURL string   `json:"open_url"`
	Devices []device `json:"devices"`
}

// consoleBase is the console's address for links: the configured public
// address, else the one the request came to.
func (h *handlers) consoleBase(r *http.Request) string {
	if h.d.Mail != nil {
		if b := strings.TrimRight(h.d.Mail.GetPanelBaseURL(), "/"); b != "" {
			return b
		}
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// contactsOf are the people with their computers the request's account
// may see.
func (h *handlers) contactsOf(r *http.Request, people []core.Person) ([]contact, error) {
	ctx := r.Context()
	out := make([]contact, 0, len(people))
	if len(people) == 0 {
		return out, nil
	}
	var all []*goapi.Object
	if h.d.Backend != nil {
		all = h.d.Backend.GetAllDevices(ctx, goapi.DeviceFilters{})
	}
	var allowed func(string) bool = func(string) bool { return true }
	if h.d.DeviceGroups != nil {
		scope, err := h.d.DeviceGroups.LimitedScope(ctx, kit.User(r), func() []*goapi.Object { return all })
		if err != nil {
			return nil, err
		}
		allowed = scope.Has
	}
	base := h.consoleBase(r)
	for _, p := range people {
		c := contact{ID: strconv.FormatInt(p.ID, 10), Kind: "person", Name: p.Name, Email: p.Email, Phone: p.Phone,
			OpenURL: base + "/users/" + strconv.FormatInt(p.ID, 10), Devices: []device{}}
		for _, d := range all {
			id, _ := d.Get("id").(string)
			user, _ := d.Get("username").(string)
			user = strings.TrimSpace(user)
			if id == "" || user == "" || !allowed(id) || goapi.Truthy(d.Get("soft_deleted")) {
				continue
			}
			if !strings.EqualFold(user, p.Username) && (p.Email == "" || !strings.EqualFold(user, p.Email)) {
				continue
			}
			name, _ := d.Get("display_name").(string)
			if name == "" {
				name, _ = d.Get("hostname").(string)
			}
			if name == "" {
				name = id
			}
			c.Devices = append(c.Devices, device{ID: id, Name: name, Online: goapi.Truthy(d.Get("online")),
				ConnectURL: base + "/remote/" + goapi.EncodeURIComponent(id)})
		}
		out = append(out, c)
	}
	return out, nil
}

func (h *handlers) contacts(w http.ResponseWriter, r *http.Request) {
	// People are accounts: reading them needs user.view besides device.view
	if !kit.HasPermission(r, "user.view") {
		kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "api_errors.neopbx_forbidden_people", nil), "forbidden")
		return
	}
	number := strings.TrimSpace(r.URL.Query().Get("number"))
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	var people []core.Person
	var err error
	switch {
	case number != "":
		if !core.ValidE164(number) {
			kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.neopbx_number", nil), "number")
			return
		}
		people, err = core.PeopleByPhone(r.Context(), h.d.Store, number)
	case len([]rune(q)) >= 2 && len(q) <= 100:
		people, err = core.PeopleByText(r.Context(), h.d.Store, q)
	default:
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.neopbx_query", nil), "query")
		return
	}
	if err != nil {
		h.fail(w, r, err)
		return
	}
	list, err := h.contactsOf(r, people)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	kit.OK(w, r, map[string]any{"items": list, "total": len(list)})
}

// extensionOf finds the signed-in person's extension at NeoPBX, from the
// settings' entry or, with match_email on, by the account's e-mail
// address (emailToMatch), and remembers it a while.
func (h *handlers) extensionOf(ctx context.Context, c *core.Client, s core.Settings, account int64) (id, number string, err error) {
	h.mu.Lock()
	if e, ok := h.exts[account]; ok {
		ttl := extensionFor
		if e.missing {
			ttl = missingExtensionFor
		}
		if time.Since(e.at) < ttl {
			h.mu.Unlock()
			if e.missing {
				return "", "", &core.Error{Code: core.FailNoExtension}
			}
			return e.id, e.number, nil
		}
	}
	h.mu.Unlock()
	explicit := s.Extensions[strconv.FormatInt(account, 10)]
	email := ""
	if explicit == "" {
		if !s.MatchEmail {
			return "", "", &core.Error{Code: core.FailNoExtension}
		}
		if email, err = h.emailToMatch(ctx, account); err != nil {
			return "", "", err
		}
		if email == "" {
			return "", "", &core.Error{Code: core.FailNoExtension}
		}
	}
	id, number, err = c.ExtensionFor(ctx, explicit, email)
	if err != nil {
		var e *core.Error
		if errors.As(err, &e) && e.Code == core.FailNoExtension {
			h.mu.Lock()
			h.exts[account] = extensionEntry{missing: true, at: time.Now()}
			h.mu.Unlock()
		}
		return "", "", err
	}
	h.mu.Lock()
	h.exts[account] = extensionEntry{id: id, number: number, at: time.Now()}
	h.mu.Unlock()
	return id, number, nil
}

// emailToMatch is the address an account may find its extension at
// NeoPBX by, "" when it may not: the account is enabled and has an
// address, no other enabled account has the same address (in any case),
// and the address did not take effect without its owner confirming it
// (the newest email_changed entry about the account that changed more
// than the case does not end in emailchange.HowUnconfirmed).
func (h *handlers) emailToMatch(ctx context.Context, account int64) (string, error) {
	db := h.d.Store
	enabled := db.Pick("(disabled IS NULL OR disabled = 0)", "(disabled IS NULL OR disabled = FALSE)")
	var email string
	err := db.QueryRow(ctx, "SELECT COALESCE(email, '') FROM users WHERE id = ? AND "+enabled, account).Scan(&email)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if email = strings.TrimSpace(email); email == "" {
		return "", nil
	}
	var same int
	if err := db.QueryRow(ctx, "SELECT COUNT(*) FROM users WHERE "+enabled+" AND LOWER(TRIM(COALESCE(email, ''))) = ?",
		strings.ToLower(email)).Scan(&same); err != nil {
		return "", err
	}
	if same != 1 {
		return "", nil
	}
	rows, err := db.Query(ctx, "SELECT COALESCE(details, '') FROM audit_log WHERE action = 'email_changed' AND target_user_id = ? ORDER BY id DESC LIMIT 20", account)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var details string
		if err := rows.Scan(&details); err != nil {
			return "", err
		}
		if strings.Contains(details, "("+emailchange.HowCaseOnly+")") {
			continue
		}
		if strings.Contains(details, "("+emailchange.HowUnconfirmed+")") {
			return "", nil
		}
		break
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return email, nil
}

func (h *handlers) me(w http.ResponseWriter, r *http.Request) {
	s, err := core.Load(r.Context(), h.d.Store)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	out := map[string]any{"enabled": s.Enabled && s.URL != "" && s.Token != "", "extension": "", "error": ""}
	if out["enabled"] == false {
		kit.OK(w, r, out)
		return
	}
	c, s, ok := h.open(w, r, true)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), core.Timeout)
	defer cancel()
	if _, number, err := h.extensionOf(ctx, c, s, kit.UserID(r)); err != nil {
		var e *core.Error
		if !errors.As(err, &e) {
			h.fail(w, r, err)
			return
		}
		out["error"] = e.Code
	} else {
		out["extension"] = number
	}
	kit.OK(w, r, out)
}

// callNumber reads a number people typed: an outside number with +, 00
// or 0, or an internal number; at most 32 characters of digits, spaces,
// +, -, / and brackets.
func callNumber(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 32 {
		return "", false
	}
	raw = core.WithoutTrunkZero(raw)
	var b strings.Builder
	for i, ch := range raw {
		switch {
		case ch >= '0' && ch <= '9':
			b.WriteRune(ch)
		case ch == '+' && i == 0:
			b.WriteRune(ch)
		case strings.ContainsRune(" -/().", ch):
		default:
			return "", false
		}
	}
	n := b.String()
	return n, len(strings.TrimPrefix(n, "+")) >= 2
}

func (h *handlers) call(w http.ResponseWriter, r *http.Request) {
	// A call speaks for the person; a token with chosen permissions, such
	// as the one NeoPBX's lookup provider holds, may not make one
	if use := admintoken.FromRequest(r); use != nil && !use.Full {
		kit.FailCode(w, r, http.StatusForbidden, kit.T(r, "api_errors.neopbx_token_not_full", nil), access.CodeTokenNotFull)
		return
	}
	var b struct {
		Number string `json:"number"`
	}
	if err := kit.Bind(r, &b); err != nil {
		kit.Fail(w, r, http.StatusBadRequest, kit.T(r, "api_errors.neopbx_body", nil))
		return
	}
	number, ok := callNumber(b.Number)
	if !ok {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.neopbx_number", nil), "number")
		return
	}
	c, s, ok := h.open(w, r, true)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*core.Timeout)
	defer cancel()
	extID, ext, err := h.extensionOf(ctx, c, s, kit.UserID(r))
	if err != nil {
		h.refused(w, r, err)
		return
	}
	callID, err := c.Call(ctx, extID, number)
	if err != nil {
		var e *core.Error
		if errors.As(err, &e) && e.Status == http.StatusNotFound {
			// The extension went away: ask again next time
			h.mu.Lock()
			delete(h.exts, kit.UserID(r))
			h.mu.Unlock()
		}
		h.refused(w, r, err)
		return
	}
	_ = h.d.LogAction(r, "neopbx_call_started", "Call to "+number+" from extension "+ext)
	kit.OK(w, r, map[string]any{"call_id": callID, "extension": ext, "number": number})
}

// incomingCall is a call that rings at the person's extension.
type incomingCall struct {
	CallID    string    `json:"call_id"`
	Number    string    `json:"number"`
	Name      string    `json:"name"`
	StartedAt string    `json:"started_at"`
	People    []contact `json:"people"`
}

func (h *handlers) incoming(w http.ResponseWriter, r *http.Request) {
	s, err := core.Load(r.Context(), h.d.Store)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	if !s.Enabled || s.URL == "" || s.Token == "" {
		kit.OK(w, r, map[string]any{"items": []incomingCall{}, "total": 0})
		return
	}
	c, s, ok := h.open(w, r, true)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), core.Timeout)
	defer cancel()
	extID, ext, err := h.extensionOf(ctx, c, s, kit.UserID(r))
	if err != nil {
		h.refused(w, r, err)
		return
	}
	calls, err := h.state.Get(ctx, c)
	if err != nil {
		h.refused(w, r, err)
		return
	}
	mayLook := kit.HasPermission(r, "user.view") && kit.HasPermission(r, "device.view")
	out := []incomingCall{}
	for _, call := range core.At(calls, extID, ext) {
		in := incomingCall{CallID: call.CallID, Number: call.Number, Name: call.Name, StartedAt: call.StartedAt, People: []contact{}}
		if mayLook && core.ValidE164(call.Number) {
			people, err := core.PeopleByPhone(r.Context(), h.d.Store, call.Number)
			if err != nil {
				h.fail(w, r, err)
				return
			}
			if in.People, err = h.contactsOf(r, people); err != nil {
				h.fail(w, r, err)
				return
			}
		}
		out = append(out, in)
	}
	kit.OK(w, r, map[string]any{"items": out, "total": len(out)})
}
