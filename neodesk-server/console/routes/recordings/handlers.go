package recordings

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/recordings"
)

func asProblem(err error, target **recordings.SettingsProblem) bool { return errors.As(err, target) }

// ruleAnswer is the rule in force for a device as the viewer and the app
// read it.
type ruleAnswer struct {
	DeviceID string `json:"device_id"`
	Mode     string `json:"mode"`
	Source   string `json:"source"`
	SourceID string `json:"source_id,omitempty"`
	// MayRecord: the person who connects may record (on request or always).
	MayRecord bool `json:"may_record"`
	// MustRecord: every session is recorded, and one that can't be doesn't
	// start (always).
	MustRecord bool `json:"must_record"`
	// PolicyForbids: the organization's policy has "Allow session
	// recording" off, which wins over the rules.
	PolicyForbids bool  `json:"policy_forbids"`
	RetentionDays int64 `json:"retention_days"`
	// Watermark: the viewer draws the name of the person connected, the
	// time and the device ID over the picture and into the recording, with
	// no control to hide it.
	Watermark bool `json:"watermark"`
	// GuestName is the name a guest link's viewer shows in the watermark:
	// the link's label (the guest rule only).
	GuestName string `json:"guest_name,omitempty"`
}

func answerOf(id string, res recordings.Resolved, forbids bool) ruleAnswer {
	return ruleAnswer{
		DeviceID:      id,
		Mode:          res.Mode,
		Source:        res.Source,
		SourceID:      res.SourceID,
		MayRecord:     res.Mode != recordings.ModeOff,
		MustRecord:    res.Mode == recordings.ModeAlways,
		PolicyForbids: forbids,
		RetentionDays: res.RetentionDays,
		Watermark:     res.Watermark,
	}
}

// rule answers GET /api/recordings/rule?device_id=: whether sessions to
// the device are recorded.
func (h *handlers) rule(w http.ResponseWriter, r *http.Request) {
	t, ok := h.reach(w, r, r.URL.Query().Get("device_id"))
	if !ok {
		return
	}
	res, forbids, err := h.ruleFor(r.Context(), t)
	if err != nil {
		h.unread(w, r, t.id, err)
		return
	}
	kit.OK(w, r, answerOf(t.id, res, forbids))
}

// formats are the formats each kind of browser recording takes.
func formatOf(kind, asked string) (string, bool) {
	if kind == recordings.KindTerminal {
		return "cast", asked == "" || asked == "cast"
	}
	if asked == "" || asked == "webm" {
		return "webm", true
	}
	return "", false
}

type startBody struct {
	DeviceID string `json:"device_id"`
	Kind     string `json:"kind"`
	Format   string `json:"format"`
	Mime     string `json:"mime"`
}

// start answers POST /api/recordings {device_id, kind, format?, mime?}:
// a new recording of a session the viewer opens.
//
//	no device_id                      400 recording_device_missing
//	a kind or format it doesn't know  400 recording_bad_kind
//	a kind the account can't open     403
//	recording off for the device      409 recording_off
//	storage full                      507 recording_storage_full
//	storage can't be written          503 recording_storage_unreachable
//	the rule can't be read now        503 recording_rule_unread
func (h *handlers) start(w http.ResponseWriter, r *http.Request) {
	var body startBody
	if err := kit.Bind(r, &body); err != nil {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "recordings.err_bad_kind", nil), "recording_bad_kind")
		return
	}
	format, ok := formatOf(body.Kind, body.Format)
	if !recordings.ValidKind(body.Kind) || !ok {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "recordings.err_bad_kind", nil), "recording_bad_kind")
		return
	}
	h.d.RequireAnyPermission(permissionsOf(body.Kind)...)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.begin(w, r, body, format)
	})).ServeHTTP(w, r)
}

// begin is start for an account that may open sessions of the kind.
func (h *handlers) begin(w http.ResponseWriter, r *http.Request, body startBody, format string) {
	t, ok := h.reach(w, r, body.DeviceID)
	if !ok {
		return
	}
	ctx := r.Context()
	res, _, err := h.ruleFor(ctx, t)
	if err != nil {
		h.unread(w, r, t.id, err)
		return
	}
	if res.Mode == recordings.ModeOff {
		h.refuse(w, r, recordings.ErrOff)
		return
	}
	user := kit.User(r)
	var userID *int64
	username := ""
	if user != nil {
		id := user.ID
		userID, username = &id, user.Username
	}
	mimeType := body.Mime
	if len(mimeType) > 100 {
		mimeType = ""
	}
	rec, err := h.rec.Begin(ctx, recordings.Start{
		DeviceID:   t.id,
		DeviceName: t.name,
		OrgID:      t.org,
		SessionID:  h.browserSessionOf(ctx, t.id),
		Kind:       body.Kind,
		Source:     "browser",
		Format:     format,
		Mime:       mimeType,
		UserID:     userID,
		Username:   username,
		Mode:       res.Mode,
	})
	if err != nil {
		if ref := recordings.IsRefusal(err); ref != nil && res.Mode == recordings.ModeAlways {
			_ = h.d.LogAction(kit.ForDevice(r, t.id), "recording_unavailable", fmt.Sprintf("Session to device %s not started: it must be recorded and the recording can't start (%s)", t.id, ref.Code))
		}
		h.refuse(w, r, err)
		return
	}
	_ = h.d.LogAction(kit.ForDevice(r, t.id), "recording_started", fmt.Sprintf("Recording %s of device %s started (%s)", rec.ID, t.id, rec.Kind))
	kit.OK(w, r, map[string]any{"recording": rec, "mode": res.Mode, "piece_max_bytes": recordings.MaxPiece})
}

// own loads a recording the request's account started in the browser and
// that is still taking pieces; ok false when it answered already.
func (h *handlers) own(w http.ResponseWriter, r *http.Request) (*recordings.Recording, bool) {
	rec, err := h.rec.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		h.refuse(w, r, err)
		return nil, false
	}
	if !rec.TakesFrom(r.Header.Get("X-Recording-Token"), kit.UserID(r)) {
		h.refuse(w, r, recordings.ErrNotYours)
		return nil, false
	}
	return rec, true
}

// pieceRefusal is a refused piece with the size the server has, so the
// viewer goes on from there.
type pieceRefusal struct {
	Success bool   `json:"success"`
	Error   string `json:"error"`
	Code    string `json:"code"`
	Size    int64  `json:"size_bytes"`
}

// piece answers PUT /api/recordings/{id}/upload/{pos}: the body is the
// next piece of the file, starting at pos; X-Recording-Ms is the
// recording's length up to the piece's end.
func (h *handlers) piece(w http.ResponseWriter, r *http.Request) {
	rec, ok := h.own(w, r)
	if !ok {
		return
	}
	pos, err := strconv.ParseInt(r.PathValue("pos"), 10, 64)
	if err != nil || pos < 0 {
		h.refuse(w, r, recordings.ErrPieceOrder)
		return
	}
	// The room for uploads in memory, shared with those of the apps
	_, done, ok := h.d.Limits.Uploads.Hold(r, kit.ClientIP(r), rec.ID, recordings.MaxPiece)
	if !ok {
		w.Header().Set("Connection", "close")
		kit.Fail(w, r, http.StatusServiceUnavailable, kit.T(r, "errors.server_error_message", nil))
		return
	}
	defer done()
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, recordings.MaxPiece+1))
	if err != nil {
		h.refuse(w, r, recordings.ErrPieceSize)
		return
	}
	// The viewer may start its recording before the signal server wrote
	// the session's row: a later piece links it
	if rec.SessionID == nil {
		if session := h.browserSessionOf(r.Context(), rec.DeviceID); session != nil {
			_ = h.rec.LinkSession(r.Context(), rec, *session)
		}
	}
	mediaMS, _ := strconv.ParseInt(r.Header.Get("X-Recording-Ms"), 10, 64)
	cur, err := h.rec.AddPiece(r.Context(), rec, pos, data, mediaMS)
	if errors.Is(err, recordings.ErrPieceOrder) {
		now, _ := h.rec.Get(r.Context(), rec.ID)
		size := int64(0)
		if now != nil {
			size = now.Size
		}
		httpx.WriteJSON(w, r, http.StatusConflict, pieceRefusal{Error: kit.T(r, "recordings.err_piece_order", nil), Code: recordings.ErrPieceOrder.Code, Size: size})
		return
	}
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	kit.OK(w, r, map[string]any{"size_bytes": cur.Size, "duration_ms": cur.DurationMS})
}

type endBody struct {
	DurationMS int64  `json:"duration_ms"`
	Reason     string `json:"reason"`
}

// end answers POST /api/recordings/{id}/end {duration_ms?, reason?}.
func (h *handlers) end(w http.ResponseWriter, r *http.Request) {
	rec, ok := h.own(w, r)
	if !ok {
		return
	}
	var body endBody
	_ = kit.Bind(r, &body)
	done, err := h.rec.Finish(r.Context(), rec, recordings.StateFinished, body.Reason, body.DurationMS)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	// The computer doesn't allow recording: the audit log says the
	// session ran unrecorded (or stopped being recorded)
	if body.Reason == recordings.ReasonDeviceRefused && rec.State == recordings.StateRecording {
		_ = h.d.Audit.ForDevice(rec.DeviceID).Write(r.Context(), kit.ActorID(r), "recording_refused_by_device",
			fmt.Sprintf("Session to device %s ran unrecorded: the computer doesn't allow recording (Recording %s)", rec.DeviceID, rec.ID), kit.ClientIP(r))
	}
	kit.OK(w, r, map[string]any{"recording": done})
}

// list answers GET /api/recordings?device=&person=&from=&to=&session_id=
// &device_id=&held=&limit=&offset=: the recordings of the devices the
// account sees, newest first. from and to are dates (2026-11-29) or times
// in RFC 3339; to as a date is the whole day. held=true lists only the
// recordings under a legal hold, held=false only those without one.
func (h *handlers) list(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := recordings.Filter{Device: strings.TrimSpace(q.Get("device")), Person: strings.TrimSpace(q.Get("person"))}
	if v := q.Get("from"); v != "" {
		t, ok := parseWhen(v, false)
		if !ok {
			kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "recordings.err_bad_date", nil), "recording_bad_date")
			return
		}
		f.FromMS = t.UnixMilli()
	}
	if v := q.Get("to"); v != "" {
		t, ok := parseWhen(v, true)
		if !ok {
			kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "recordings.err_bad_date", nil), "recording_bad_date")
			return
		}
		f.ToMS = t.UnixMilli()
	}
	if v := q.Get("held"); v != "" {
		held, err := strconv.ParseBool(v)
		if err != nil {
			kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "recordings.err_bad_held", nil), "recording_bad_held")
			return
		}
		f.Held = &held
	}
	if v := q.Get("session_id"); v != "" {
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.session_id_must_number", nil), "recording_bad_session")
			return
		}
		f.SessionID = &id
	}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	f.Offset, _ = strconv.Atoi(q.Get("offset"))
	ctx := r.Context()
	scope, err := h.d.DeviceGroups.LimitedScope(ctx, kit.User(r), func() []*goapi.Object {
		return h.d.Backend.GetAllDevices(ctx, goapi.DeviceFilters{})
	})
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	if !scope.Unlimited() {
		f.DeviceIDs = scope.IDs()
		if f.DeviceIDs == nil {
			f.DeviceIDs = []string{}
		}
	}
	if id := strings.TrimSpace(q.Get("device_id")); id != "" {
		if !scope.Has(id) {
			f.DeviceIDs = []string{}
		} else {
			f.DeviceIDs = []string{id}
		}
	}
	list, total, err := h.rec.List(ctx, f)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	kit.OK(w, r, map[string]any{"recordings": list, "total": total})
}

// parseWhen reads a date or an RFC 3339 time; a date as the end of a
// range is the end of that day (UTC).
func parseWhen(v string, end bool) (time.Time, bool) {
	if t, err := time.Parse(time.RFC3339, v); err == nil {
		return t, true
	}
	if t, err := time.Parse(time.DateOnly, v); err == nil {
		if end {
			t = t.Add(24*time.Hour - time.Millisecond)
		}
		return t, true
	}
	return time.Time{}, false
}

// visible loads a recording of a device the account sees: 404 for one
// that doesn't exist or is outside the account's scope.
func (h *handlers) visible(w http.ResponseWriter, r *http.Request) (*recordings.Recording, bool) {
	ctx := r.Context()
	rec, err := h.rec.Get(ctx, r.PathValue("id"))
	if err != nil {
		h.refuse(w, r, err)
		return nil, false
	}
	if user := kit.User(r); user != nil {
		device := h.d.Backend.GetDeviceByID(ctx, rec.DeviceID, true)
		if device != nil {
			allowed, err := h.d.DeviceGroups.UserCanAccessDevice(ctx, user, device)
			if err != nil {
				h.refuse(w, r, err)
				return nil, false
			}
			if !allowed {
				h.refuse(w, r, recordings.ErrNotFound)
				return nil, false
			}
		} else if !h.seesEverything(r) {
			// a device that is gone: only accounts that see every device
			h.refuse(w, r, recordings.ErrNotFound)
			return nil, false
		}
	}
	return rec, true
}

func (h *handlers) seesEverything(r *http.Request) bool {
	user := kit.User(r)
	if user == nil {
		return false
	}
	switch user.Role {
	case "super_admin", "admin", "global_admin", "server_admin":
		return true
	}
	return false
}

// get answers GET /api/recordings/{id}.
func (h *handlers) get(w http.ResponseWriter, r *http.Request) {
	rec, ok := h.visible(w, r)
	if !ok {
		return
	}
	kit.OK(w, r, map[string]any{"recording": rec})
}

func contentType(rec *recordings.Recording) string {
	switch rec.Format {
	case "cast":
		return "application/x-asciicast"
	case "mp4":
		return "video/mp4"
	}
	if rec.Mime != "" && strings.HasPrefix(rec.Mime, "video/webm") {
		if t, _, err := mime.ParseMediaType(rec.Mime); err == nil {
			return t
		}
	}
	return "video/webm"
}

// fileName is the name a download gets.
func fileName(rec *recordings.Recording) string {
	started := time.UnixMilli(int64(rec.StartedMS)).UTC().Format("20060102-150405")
	device := strings.Map(func(c rune) rune {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' {
			return c
		}
		return '_'
	}, rec.DeviceID)
	return "neodesk-" + device + "-" + started + "." + rec.Format
}

// serve answers the file of a recording, byte ranges included.
func (h *handlers) serve(w http.ResponseWriter, r *http.Request, rec *recordings.Recording, attachment bool) {
	rd, err := h.rec.Open(r.Context(), rec)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	w.Header().Set("Content-Type", contentType(rec))
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if attachment {
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": fileName(rec)}))
	}
	http.ServeContent(w, r, "", time.UnixMilli(int64(rec.LastMS)), rd)
}

// media answers GET /api/recordings/{id}/media: the file to play, with
// byte ranges so the player can seek. The first request of an account
// for a recording writes the audit entry "recording_watched"; more
// requests within half an hour (seeking) write none.
func (h *handlers) media(w http.ResponseWriter, r *http.Request) {
	rec, ok := h.visible(w, r)
	if !ok {
		return
	}
	key := strconv.FormatInt(kit.ActorID(r), 10) + "/" + rec.ID
	h.mu.Lock()
	last, seen := h.watched[key]
	now := h.now()
	fresh := !seen || now.Sub(last) > 30*time.Minute
	h.watched[key] = now
	if len(h.watched) > 10000 {
		for k, t := range h.watched {
			if now.Sub(t) > 30*time.Minute {
				delete(h.watched, k)
			}
		}
	}
	h.mu.Unlock()
	if fresh {
		_ = h.d.LogAction(kit.ForDevice(r, rec.DeviceID), "recording_watched", fmt.Sprintf("Recording %s of device %s watched", rec.ID, rec.DeviceID))
	}
	h.serve(w, r, rec, false)
}

// download answers GET /api/recordings/{id}/download: the file as an
// attachment, with the audit entry "recording_downloaded".
func (h *handlers) download(w http.ResponseWriter, r *http.Request) {
	rec, ok := h.visible(w, r)
	if !ok {
		return
	}
	_ = h.d.LogAction(kit.ForDevice(r, rec.DeviceID), "recording_downloaded", fmt.Sprintf("Recording %s of device %s downloaded", rec.ID, rec.DeviceID))
	h.serve(w, r, rec, true)
}

// remove answers DELETE /api/recordings/{id}, with the audit entry
// "recording_deleted". A recording under a legal hold answers 409
// recording_held.
func (h *handlers) remove(w http.ResponseWriter, r *http.Request) {
	rec, ok := h.visible(w, r)
	if !ok {
		return
	}
	if err := h.rec.Delete(r.Context(), rec); err != nil {
		h.refuse(w, r, err)
		return
	}
	_ = h.d.LogAction(kit.ForDevice(r, rec.DeviceID), "recording_deleted", fmt.Sprintf("Recording %s of device %s deleted", rec.ID, rec.DeviceID))
	kit.OK(w, r, nil)
}

// rules answers GET /api/recordings/rules: the rules the account may change
// and the server's (ownRules), and the defaults.
func (h *handlers) rules(w http.ResponseWriter, r *http.Request) {
	list, err := h.rec.Rules(r.Context())
	if err == nil {
		list, err = h.ownRules(r, list)
	}
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	kit.OK(w, r, map[string]any{
		"rules":                  list,
		"default_mode":           recordings.DefaultMode,
		"default_retention_days": recordings.DefaultRetentionDays,
	})
}

type ruleBody struct {
	Scope         string `json:"scope"`
	ScopeID       string `json:"scope_id"`
	Mode          string `json:"mode"`
	Watermark     string `json:"watermark"`
	RetentionDays *int64 `json:"retention_days"`
}

// setRule answers PUT /api/recordings/rules {scope, scope_id, mode,
// watermark, retention_days}: a rule is saved; one with no mode, no
// watermark and no retention is removed. An account may change the rules of
// what is its own only (ownsRule). Audit entry
// "recording_rule_saved".
func (h *handlers) setRule(w http.ResponseWriter, r *http.Request) {
	var body ruleBody
	if err := kit.Bind(r, &body); err != nil {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.scope_missing", nil), "recording_bad_setting")
		return
	}
	if recordings.ValidScope(body.Scope) && !h.mayChangeRule(w, r, body.Scope, strings.TrimSpace(body.ScopeID)) {
		return
	}
	who := ""
	if user := kit.User(r); user != nil {
		who = user.Username
	}
	rule := recordings.Rule{Scope: body.Scope, ScopeID: strings.TrimSpace(body.ScopeID), Mode: body.Mode, Watermark: body.Watermark, RetentionDays: body.RetentionDays, UpdatedBy: who}
	if err := h.rec.SetRule(r.Context(), rule); err != nil {
		h.refuse(w, r, err)
		return
	}
	retention := "unchanged"
	if body.RetentionDays != nil {
		retention = strconv.FormatInt(*body.RetentionDays, 10) + " days"
	}
	mode := body.Mode
	if mode == "" {
		mode = "none"
	}
	watermark := body.Watermark
	if watermark == "" {
		watermark = "inherited"
	}
	_ = h.d.LogAction(r, "recording_rule_saved", fmt.Sprintf("Recording rule for %s %s: mode %s, watermark %s, retention %s", body.Scope, rule.ScopeID, mode, watermark, retention))
	h.rules(w, r)
}

// deleteRule answers DELETE /api/recordings/rules/{scope}?scope_id=: the
// rule goes, and the wider one applies. Audit entry
// "recording_rule_deleted".
func (h *handlers) deleteRule(w http.ResponseWriter, r *http.Request) {
	scope, id := r.PathValue("scope"), strings.TrimSpace(r.URL.Query().Get("scope_id"))
	if !recordings.ValidScope(scope) {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.scope_must_server_org_group_device", nil), "recording_bad_setting")
		return
	}
	if scope != recordings.ScopeServer && id == "" {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.scope_id_names_organization_group_device", nil), "recording_bad_setting")
		return
	}
	if !h.mayChangeRule(w, r, scope, id) {
		return
	}
	if err := h.rec.DeleteRule(r.Context(), scope, id); err != nil {
		h.refuse(w, r, err)
		return
	}
	_ = h.d.LogAction(r, "recording_rule_deleted", fmt.Sprintf("Recording rule for %s %s deleted", scope, id))
	h.rules(w, r)
}

// storage answers GET /api/recordings/storage: the storage settings and
// the usage, with a probe of the storage.
func (h *handlers) storage(w http.ResponseWriter, r *http.Request) {
	set, err := h.rec.Settings(r.Context())
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	usage, err := h.usageFor(r, true)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	kit.OK(w, r, map[string]any{"settings": set, "usage": usage})
}

// saveStorage answers PUT /api/recordings/storage with the settings that
// change. Audit entry "recording_storage_saved" naming the settings, never
// the secret.
func (h *handlers) saveStorage(w http.ResponseWriter, r *http.Request) {
	var c recordings.SettingsChange
	if err := kit.Bind(r, &c); err != nil {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.body_must_settings_json", nil), "recording_bad_setting")
		return
	}
	if err := h.rec.SaveSettings(r.Context(), c); err != nil {
		h.refuse(w, r, err)
		return
	}
	var changed []string
	for name, set := range map[string]bool{"storage": c.Storage != nil, "folder": c.Folder != nil, "s3": c.S3 != nil,
		"s3_secret": c.S3Secret != nil, "encrypt": c.Encrypt != nil, "cap_bytes": c.CapBytes != nil, "warn_percent": c.WarnPercent != nil} {
		if set {
			changed = append(changed, name)
		}
	}
	sort.Strings(changed)
	_ = h.d.LogAction(r, "recording_storage_saved", "Recording storage settings saved: "+strings.Join(changed, ", "))
	h.storage(w, r)
}

// checkStorage answers POST /api/recordings/storage/check: the storage
// takes a write, a read and a delete, or the reason it doesn't.
func (h *handlers) checkStorage(w http.ResponseWriter, r *http.Request) {
	if err := h.rec.Check(r.Context()); err != nil {
		kit.OK(w, r, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	kit.OK(w, r, map[string]any{"ok": true})
}

// usage answers GET /api/recordings/usage: what the recordings take, the
// cap and its warning (the server status page shows it).
func (h *handlers) usage(w http.ResponseWriter, r *http.Request) {
	u, err := h.usageFor(r, false)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	kit.OK(w, r, u)
}

// usageFor is the usage as the account of r sees it: full_for names only
// computers it may see.
func (h *handlers) usageFor(r *http.Request, probe bool) (recordings.Usage, error) {
	ctx := r.Context()
	u, err := h.rec.Usage(ctx, probe)
	if err != nil || len(u.FullFor) == 0 {
		return u, err
	}
	scope, err := h.d.DeviceGroups.LimitedScope(ctx, kit.User(r), func() []*goapi.Object {
		return h.d.Backend.GetAllDevices(ctx, goapi.DeviceFilters{})
	})
	if err != nil {
		return u, err
	}
	u.FullFor = slices.DeleteFunc(u.FullFor, func(c recordings.Computer) bool { return !scope.Has(c.DeviceID) })
	return u, nil
}
