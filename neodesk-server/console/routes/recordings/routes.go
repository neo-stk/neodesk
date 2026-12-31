// Package recordings holds the routes of the recordings kept on the
// server (package console/recordings):
//
//   - the browser viewer asks whether a session is recorded, starts a
//     recording, uploads it in pieces while the session runs and ends it;
//   - the console lists, plays, downloads and deletes recordings, puts
//     them on legal hold and lifts the hold, edits the rules (off, on
//     request, always) and the storage;
//   - the NeoDesk app on a computer asks its rule and uploads the
//     recording it makes (POST /api/record, the RustDesk record upload,
//     with the device's token).
package recordings

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/recordings"
)

// The permissions of the recordings.
const (
	// PermView lists recordings and plays them.
	PermView = auth.PermRecordingView
	// PermDownload downloads a recording as a file.
	PermDownload = auth.PermRecordingDownload
	// PermDelete deletes recordings.
	PermDelete = auth.PermRecordingDelete
	// PermManage edits the rules: off, on request or always, and the
	// retention.
	PermManage = auth.PermRecordingManage
)

// sessionPermission is a permission that opens sessions the browser records,
// with the kinds of recordings those sessions make.
type sessionPermission struct {
	name  string
	kinds []string
}

// sessionPermissions are all of them. An account needs one of them to read the
// rule of a device, and the one of its session's kind to start a recording. A
// permission that opens a session and is missing here leaves its sessions
// without a rule, and the viewer doesn't start them.
var sessionPermissions = []sessionPermission{
	{auth.PermDeviceConnect, []string{recordings.KindScreen, recordings.KindMesh}},
	{auth.PermRemoteTargetConnect, []string{recordings.KindRDP, recordings.KindVNC}},
	{auth.PermAgentTerminal, []string{recordings.KindTerminal}},
	// An IoT device's terminal and its screen (cdapproxy.Channels)
	{auth.PermCDAPTerminal, []string{recordings.KindTerminal, recordings.KindScreen}},
	// Its video
	{auth.PermCDAPCommand, []string{recordings.KindScreen}},
	{auth.PermMeshTerminal, []string{recordings.KindTerminal}},
	{auth.PermDeviceShell, []string{recordings.KindTerminal}},
}

// permissionsOf are the permissions that open sessions of a kind, of every
// kind for "".
func permissionsOf(kind string) []string {
	var out []string
	for _, p := range sessionPermissions {
		if kind == "" || slices.Contains(p.kinds, kind) {
			out = append(out, p.name)
		}
	}
	return out
}

type handlers struct {
	d   *kit.Deps
	rec *recordings.Service
	log *kit.Logger
	now func() time.Time

	// watched remembers who watched which recording when, so seeking
	// (many range requests) writes one audit entry, not one per request
	mu      sync.Mutex
	watched map[string]time.Time
	// unsealed is when an upload of a computer was refused for not being
	// sealed: one audit entry an hour
	unsealed map[string]time.Time
}

// Register adds the group's routes. Without a recordings service (a
// console started without one in tests) it adds none.
func Register(d *kit.Deps) {
	if d.Recordings == nil {
		return
	}
	h := &handlers{d: d, rec: d.Recordings, log: d.Log.Child("RECORDINGS"), now: time.Now, watched: map[string]time.Time{}, unsealed: map[string]time.Time{}}
	r := d.Router
	connect := d.RequireAnyPermission(permissionsOf("")...)

	// The browser viewer
	r.Get("/api/recordings/rule", h.rule, d.RequireAuth, connect)
	r.Post("/api/recordings", h.start, d.RequireAuth, connect)
	// A guest link's recording brings its upload token instead of a session
	r.Put("/api/recordings/{id}/upload/{pos}", h.withToken(h.piece, d.RequireAuth, connect))
	r.Post("/api/recordings/{id}/end", h.withToken(h.end, d.RequireAuth, connect))
	r.Get("/api/recordings/guest/rule", h.guestRuleRoute)
	r.Post("/api/recordings/guest", h.guestStart)

	// The console
	view := d.RequirePermission(PermView)
	manage := d.RequirePermission(PermManage)
	server := d.RequirePermission("server.config")
	r.Get("/api/recordings", h.list, d.RequireAuth, view)
	r.Get("/api/recordings/rules", h.rules, d.RequireAuth, d.RequireAnyPermission(PermManage, PermView))
	r.Put("/api/recordings/rules", h.setRule, d.RequireAuth, manage)
	r.Delete("/api/recordings/rules/{scope}", h.deleteRule, d.RequireAuth, manage)
	r.Get("/api/recordings/storage", h.storage, d.RequireAuth, server)
	r.Put("/api/recordings/storage", h.saveStorage, d.RequireAuth, server)
	r.Post("/api/recordings/storage/check", h.checkStorage, d.RequireAuth, server)
	r.Get("/api/recordings/usage", h.usage, d.RequireAuth, d.RequireAnyPermission("server.config", "metrics.view", PermView))
	r.Get("/api/recordings/{id}", h.get, d.RequireAuth, view)
	r.Get("/api/recordings/{id}/media", h.media, d.RequireAuth, view)
	r.Get("/api/recordings/{id}/download", h.download, d.RequireAuth, d.RequirePermission(PermDownload))
	r.Delete("/api/recordings/{id}", h.remove, d.RequireAuth, d.RequirePermission(PermDelete))
	r.Put("/api/recordings/{id}/hold", h.hold, d.RequireAuth, d.RequirePermission(PermHold))
	r.Delete("/api/recordings/{id}/hold", h.release, d.RequireAuth, d.RequirePermission(PermHold))

	// The NeoDesk app on a computer, with its device token
	device := []kit.Middleware{d.RequireDeviceToken, d.RequireTokenDeviceMatch}
	r.Get("/api/nd/recording-rule", h.deviceRule, append(device, d.SignedAnswer("recording-rule"))...)
	d.Early.Post("/api/record", h.clientUpload, h.uploadDevice)

	if d.Jobs != nil {
		d.Jobs.Add("recordings sweep", func(ctx context.Context) {
			tick := time.NewTicker(time.Minute)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					if d.Held(kit.LeaseRecordingsSweep) {
						h.sweep(ctx)
					}
				}
			}
		})
	}
}

// withToken runs next behind the guards, or without them for a request
// that brings an upload token (X-Recording-Token): a guest link's
// recording, which own checks against the token.
func (h *handlers) withToken(next http.HandlerFunc, guards ...kit.Middleware) http.HandlerFunc {
	var guarded http.Handler = next
	for i := len(guards) - 1; i >= 0; i-- {
		guarded = guards[i](guarded)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Recording-Token") != "" {
			next(w, r)
			return
		}
		guarded.ServeHTTP(w, r)
	}
}

// sweep ends recordings whose upload stopped and deletes expired ones,
// with an audit entry for each.
func (h *handlers) sweep(ctx context.Context) {
	res, err := h.rec.Sweep(ctx)
	if err != nil {
		h.log.Warn("Recordings sweep:", err.Error())
	}
	for _, r := range res.Interrupted {
		_ = h.d.Audit.ForDevice(r.DeviceID).Write(ctx, 0, "recording_interrupted", "Recording "+r.ID+" of device "+r.DeviceID+" ended: no more pieces came", "")
	}
	for _, r := range res.Duplicates {
		_ = h.d.Audit.ForDevice(r.DeviceID).Write(ctx, 0, "recording_deleted", "Recording "+r.ID+" of device "+r.DeviceID+" deleted: the computer sent nothing, the browser recorded the session", "")
	}
	for _, r := range res.Expired {
		_ = h.d.Audit.ForDevice(r.DeviceID).Write(ctx, 0, "recording_expired", "Recording "+r.ID+" of device "+r.DeviceID+" deleted after its retention", "")
	}
}

// refuse answers a refusal of the service in the request's language
// (recordings.err_<code>), with its code.
func (h *handlers) refuse(w http.ResponseWriter, r *http.Request, err error) {
	if ref := recordings.IsRefusal(err); ref != nil {
		key := "recordings.err_" + strings.TrimPrefix(ref.Code, "recording_")
		text := kit.T(r, key, nil)
		if text == key || text == "" {
			text = ref.English
		}
		kit.FailCode(w, r, ref.Status, text, ref.Code)
		return
	}
	var problem *recordings.SettingsProblem
	if asProblem(err, &problem) {
		kit.FailCode(w, r, http.StatusBadRequest, problem.Field+" "+problem.Reason, "recording_bad_setting")
		return
	}
	h.log.Error("Recordings error:", err.Error())
	kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "errors.server_error", nil))
}

// device is a device or remote target the request may reach, with what
// the rules need; ok false when it answered already.
type target struct {
	id, name, org string
	orgs, groups  []string
	object        *goapi.Object
}

// reach finds the device and checks the account sees it: 404 for a device
// that doesn't exist, 403 for one outside the account's scope, 503 when the
// server can't tell.
func (h *handlers) reach(w http.ResponseWriter, r *http.Request, id string) (*target, bool) {
	ctx := r.Context()
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "recordings.err_device_missing", nil), "recording_device_missing")
		return nil, false
	}
	device, err := h.d.Backend.FindDevice(ctx, id)
	if err != nil {
		h.unread(w, r, id, err)
		return nil, false
	}
	if device == nil {
		kit.FailCode(w, r, http.StatusNotFound, kit.T(r, "recordings.err_device_not_found", nil), "recording_device_not_found")
		return nil, false
	}
	if user := kit.User(r); user != nil {
		allowed, err := h.d.DeviceGroups.UserCanAccessDevice(ctx, user, device)
		if err != nil {
			h.unread(w, r, id, err)
			return nil, false
		}
		if !allowed {
			kit.Fail(w, r, http.StatusForbidden, kit.T(r, "errors.forbidden", nil))
			return nil, false
		}
	}
	t, err := h.readTarget(ctx, id, device)
	if err != nil {
		h.unread(w, r, id, err)
		return nil, false
	}
	return t, true
}

// guestTarget is the device of a guest link's session with what the rules
// need; ok false when it answered already.
func (h *handlers) guestTarget(w http.ResponseWriter, r *http.Request, id string) (*target, bool) {
	ctx := r.Context()
	device, err := h.d.Backend.FindDevice(ctx, id)
	if err == nil {
		var t *target
		if t, err = h.readTarget(ctx, id, device); err == nil {
			return t, true
		}
	}
	h.unread(w, r, id, err)
	return nil, false
}

// unread answers that the device, its organizations, its groups, its policy or
// the rules can't be read now: 503 recording_rule_unread, never a rule. The
// viewer asks again for a few seconds and starts no session until it knows.
func (h *handlers) unread(w http.ResponseWriter, r *http.Request, id string, err error) {
	h.log.Error("Recording rule of", id, "not read:", err.Error())
	w.Header().Set("Retry-After", "2")
	kit.FailCode(w, r, http.StatusServiceUnavailable, kit.T(r, "recordings.err_rule_unread", nil), "recording_rule_unread")
}

func (h *handlers) targetOf(ctx context.Context, id string, device *goapi.Object) *target {
	t, _ := h.readTarget(ctx, id, device)
	return t
}

// readTarget is targetOf that says when the organizations or the groups of the
// device couldn't be read; the target lacks those.
func (h *handlers) readTarget(ctx context.Context, id string, device *goapi.Object) (*target, error) {
	t := &target{id: id, object: device}
	var unread error
	if device != nil {
		t.org = device.Str("org_id")
		if t.org == "" && !strings.HasPrefix(id, "rt_") {
			t.org, unread = h.orgOf(ctx, id)
		}
		// Its recordings are filed under the first; the rules of the
		// others count too
		orgs, err := devicefields.ReadDeviceOrgs(ctx, h.d.Store, []string{id})
		unread = errors.Join(unread, err)
		for org := range orgs[id] {
			t.orgs = append(t.orgs, org)
		}
		slices.Sort(t.orgs)
		if len(t.orgs) == 0 && t.org != "" {
			t.orgs = []string{t.org}
		}
		for _, key := range []string{"display_name", "hostname", "name"} {
			if v := device.Str(key); v != "" {
				t.name = v
				break
			}
		}
	}
	if !strings.HasPrefix(id, "rt_") && h.d.DeviceGroups != nil {
		groups, err := h.d.DeviceGroups.DeviceGroupsForPeer(ctx, id)
		unread = errors.Join(unread, err)
		for _, g := range groups {
			if guid := g.Str("guid"); guid != "" {
				t.groups = append(t.groups, guid)
			}
		}
	}
	return t, unread
}

// computerRule is the target and the rule of the computer whose token a request
// brings. When the server can't read the computer, its organizations, its
// groups or its policy, that is an error and no rule: the app would take a
// weaker one for the computer's own.
func (h *handlers) computerRule(ctx context.Context, id string) (*target, recordings.Resolved, bool, error) {
	device, err := h.d.Backend.FindDevice(ctx, id)
	if err != nil {
		return nil, recordings.Resolved{}, false, err
	}
	t, err := h.readTarget(ctx, id, device)
	if err != nil {
		return nil, recordings.Resolved{}, false, err
	}
	res, forbids, err := h.ruleFor(ctx, t)
	return t, res, forbids, err
}

// orgOf is the organization of a device as the API server has it (the
// console's device object leaves it out), "" for none.
func (h *handlers) orgOf(ctx context.Context, id string) (string, error) {
	if h.d.GoAPI == nil {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	resp, err := h.d.GoAPI.Get(ctx, "/peers/"+goapi.EncodeURIComponent(id))
	if goapi.AsError(err).Status() == http.StatusNotFound {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the organization of device %s: %w", id, err)
	}
	org, _ := goapi.Dig(resp.Data(), "org_id").(string)
	return org, nil
}

// ruleFor is the rule in force for a device. The organization's policy
// switch "Allow session recording" (features.allow_recording) off wins:
// the device's sessions are not recorded, whatever the rules say. A policy
// that couldn't be read is an error, a *policyUnread.
func (h *handlers) ruleFor(ctx context.Context, t *target) (recordings.Resolved, bool, error) {
	res, err := h.rec.Resolve(ctx, recordings.Target{DeviceID: t.id, OrgIDs: t.orgs, Groups: t.groups})
	if err != nil {
		return res, false, err
	}
	forbids, err := h.policyForbids(ctx, t.id)
	if forbids {
		// The watermark stays: it is about the picture, not the recording
		return recordings.Resolved{Mode: recordings.ModeOff, Source: "policy", RetentionDays: res.RetentionDays, Watermark: res.Watermark}, true, err
	}
	return res, false, nil
}

// reportedRule is the rule for a report about a session that ran unrecorded.
// A policy that couldn't be read counts as forbidding there, so the report is
// still taken.
func (h *handlers) reportedRule(ctx context.Context, t *target) (recordings.Resolved, error) {
	res, _, err := h.ruleFor(ctx, t)
	var unread *policyUnread
	if errors.As(err, &unread) {
		h.log.Warn("Recording report of device "+t.id+": its organization's policy could not be read:", err.Error())
		err = nil
	}
	return res, err
}

// policyUnread is an organization policy that couldn't be read.
type policyUnread struct{ error }

// policyForbids says the device's organization policy has "Allow session
// recording" off. GET /api/peers/{id}/policy has the groups under
// "policies" ({device_id, org_id, policies: {features: {...}}, shell}). A
// device the API server doesn't know has no policy. When the policy can't be
// read, or only in part (policies_incomplete), it answers true with a
// *policyUnread.
func (h *handlers) policyForbids(ctx context.Context, deviceID string) (bool, error) {
	if h.d.GoAPI == nil || strings.HasPrefix(deviceID, "rt_") {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	resp, err := h.d.GoAPI.Get(ctx, "/peers/"+goapi.EncodeURIComponent(deviceID)+"/policy")
	if goapi.AsError(err).Status() == http.StatusNotFound {
		return false, nil
	}
	if err == nil && goapi.Truthy(goapi.Dig(resp.Data(), "policies_incomplete")) {
		err = errors.New("the API server could not read all of it")
	}
	if err != nil {
		return true, &policyUnread{err}
	}
	allowed, isBool := goapi.Dig(resp.Data(), "policies", "features", "allow_recording").(bool)
	return isBool && !allowed, nil
}

// sessionOf is the open connection session of a device, the newest; nil
// when the server knows none (a remote target, a terminal of an agent).
// It is the session a recording the app on the device makes belongs to:
// the app records any session to it.
func (h *handlers) sessionOf(ctx context.Context, deviceID string) *int64 {
	return h.openSession(ctx, `SELECT id FROM peer_connection_sessions WHERE host_id = ? AND ended_at IS NULL ORDER BY id DESC LIMIT 1`, deviceID)
}

// browserSessionOf is the newest open session of the device from the
// console's browser viewer (an account's or a guest link's), the one a
// browser recording belongs to; nil when there is none, or none yet. Sessions of
// the apps on other computers are left out: one of those may be open at
// the same time, or never got its end written (#701).
func (h *handlers) browserSessionOf(ctx context.Context, deviceID string) *int64 {
	return h.openSession(ctx, `SELECT id FROM peer_connection_sessions WHERE host_id = ? AND peer_id = ? AND ended_at IS NULL ORDER BY id DESC LIMIT 1`, deviceID, webRemotePeer)
}

func (h *handlers) openSession(ctx context.Context, query string, args ...any) *int64 {
	var id int64
	if err := h.d.Store.QueryRow(ctx, query, args...).Scan(&id); err != nil {
		return nil
	}
	return &id
}
