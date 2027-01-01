// Package maintenance holds the routes of the maintenance windows
// (package console/maintenance) at /api/maintenance.
//
// Reading windows and which devices they hold needs device.view;
// creating, changing, ending, extending and deleting them needs
// org.manage_devices, the permission of fleet tasks. A window for the
// whole server (scope "all") also needs server.config.
//
// An account sees and changes only windows whose devices all lie in its
// device scope; a window that names a device outside it is refused with
// 403 maintenance_scope. The devices are read when the window is saved
// and again when it is listed, so a group that later gains devices the
// account can't see takes the window out of its list.
package maintenance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/maintenance"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/renamed"
)

type handlers struct {
	d   *kit.Deps
	svc *maintenance.Service
	now func() time.Time
}

// Register adds the group's routes. Without a maintenance service it adds
// none.
func Register(d *kit.Deps) {
	if d.Maintenance == nil {
		return
	}
	h := &handlers{d: d, svc: d.Maintenance, now: time.Now}
	register(d, h)
}

func register(d *kit.Deps, h *handlers) {
	r := d.Router
	view := []kit.Middleware{d.RequireAuth, d.RequirePermission("device.view")}
	manage := []kit.Middleware{d.RequireAuth, d.RequirePermission("org.manage_devices")}

	r.Get("/api/maintenance/windows", h.list, view...)
	r.Post("/api/maintenance/windows", h.create, manage...)
	r.Get("/api/maintenance/windows/{id}", h.get, view...)
	r.Patch("/api/maintenance/windows/{id}", h.update, manage...)
	r.Delete("/api/maintenance/windows/{id}", h.remove, manage...)
	r.Post("/api/maintenance/windows/{id}/end", h.end, manage...)
	r.Post("/api/maintenance/windows/{id}/extend", h.extend, manage...)
	r.Get("/api/maintenance/devices", h.devices, view...)
}

// windowOut is a window as the routes answer it.
type windowOut struct {
	*maintenance.Window
	// ZoneName is the zone its times are read in.
	ZoneName string `json:"zone"`
	// State is "running", "grace" (ended, in its grace time), "upcoming"
	// or "over".
	State string `json:"state"`
	// RunStartMS and RunEndMS are the run that is on now, or the next.
	RunStartMS httpx.MilliTime `json:"run_starts_at"`
	RunEndMS   httpx.MilliTime `json:"run_ends_at"`
	// Devices is how many devices it holds now; -1 for the whole server.
	Devices int `json:"devices"`
	Held    int `json:"held"`
	// CanEdit says the account may change it.
	CanEdit bool `json:"can_edit"`
}

// scope is the device scope of the request's account, nil for one that
// sees every device.
func (h *handlers) scope(r *http.Request) (*access.DeviceScope, error) {
	ctx := r.Context()
	if h.d.DeviceGroups == nil {
		return nil, nil
	}
	return h.d.DeviceGroups.LimitedScope(ctx, kit.User(r), func() []*goapi.Object {
		return h.d.Backend.GetAllDevices(ctx, goapi.DeviceFilters{IncludeDeleted: true})
	})
}

// visibleTo reports whether every device of the window lies in the scope.
func visibleTo(scope *access.DeviceScope, w *maintenance.Window, all bool, devices []string, userID int64) bool {
	if scope.Unlimited() {
		return true
	}
	if all {
		return false
	}
	for _, d := range devices {
		if !scope.Has(d) {
			return false
		}
	}
	return len(devices) > 0 || w.CreatedByID == userID
}

func (h *handlers) out(ctx context.Context, w *maintenance.Window, all bool, devices []string, held map[string]int, canEdit bool, now time.Time) windowOut {
	zone := h.svc.ZoneOf(ctx, w)
	o := windowOut{Window: w, ZoneName: zone.String(), State: "over", Held: held[w.ID], CanEdit: canEdit, Devices: len(devices)}
	if all {
		o.Devices = -1
	}
	if r, ok := maintenance.RunningAt(w, zone, now); ok {
		o.State, o.RunStartMS, o.RunEndMS = "running", httpx.MilliTime(r.Start.UnixMilli()), httpx.MilliTime(r.End.UnixMilli())
	} else if r, ok := maintenance.HoldRun(w, zone, now); ok {
		o.State, o.RunStartMS, o.RunEndMS = "grace", httpx.MilliTime(r.Start.UnixMilli()), httpx.MilliTime(r.End.UnixMilli())
	} else if r, ok := maintenance.NextRun(w, zone, now); ok {
		o.State, o.RunStartMS, o.RunEndMS = "upcoming", httpx.MilliTime(r.Start.UnixMilli()), httpx.MilliTime(r.End.UnixMilli())
	}
	return o
}

func (h *handlers) serverError(w http.ResponseWriter, r *http.Request, what string, err error) {
	if h.d.Log != nil {
		h.d.Log.Child("Maintenance").Error(what+":", err)
	}
	kit.Fail(w, r, http.StatusInternalServerError, kit.T(r, "api_errors.internal_server_error", nil))
}

// list answers GET /api/maintenance/windows?state=running|upcoming|over:
// the windows the account sees, the newest first, each with its state,
// its run (now or next), how many devices it holds and how many alerts it
// held. Without state it lists all.
func (h *handlers) list(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scope, err := h.scope(r)
	if err != nil {
		h.serverError(w, r, "Device scope", err)
		return
	}
	windows, err := maintenance.ListWindows(ctx, h.d.Store)
	if err != nil {
		h.serverError(w, r, "Maintenance windows", err)
		return
	}
	held, err := maintenance.HeldCounts(ctx, h.d.Store)
	if err != nil {
		h.serverError(w, r, "Held alerts", err)
		return
	}
	want := r.URL.Query().Get("state")
	now := h.now()
	out := []windowOut{}
	for _, win := range windows {
		all, devices, err := h.svc.Devices(ctx, win)
		if err != nil {
			// a group or device that is gone: the account still sees what
			// it made, without devices
			devices = nil
		}
		if !visibleTo(scope, win, all, devices, kit.UserID(r)) {
			continue
		}
		o := h.out(ctx, win, all, devices, held, h.mayEdit(r, scope, win, all), now)
		if want != "" && o.State != want && !(want == "running" && o.State == "grace") {
			continue
		}
		out = append(out, o)
	}
	// Running ones first, then upcoming by start, then the rest
	rank := map[string]int{"running": 0, "grace": 1, "upcoming": 2, "over": 3}
	sort.SliceStable(out, func(i, j int) bool {
		if rank[out[i].State] != rank[out[j].State] {
			return rank[out[i].State] < rank[out[j].State]
		}
		if out[i].State == "upcoming" {
			return out[i].RunStartMS < out[j].RunStartMS
		}
		return false
	})
	kit.OK(w, r, map[string]any{"windows": out, "total": len(out), "server_zone": h.svc.ServerZone(ctx).String()})
}

func (h *handlers) mayEdit(r *http.Request, scope *access.DeviceScope, w *maintenance.Window, all bool) bool {
	if !kit.HasPermission(r, "org.manage_devices") {
		return false
	}
	if all && !kit.HasPermission(r, "server.config") {
		return false
	}
	return true
}

// visible loads the window of the address and answers 404 when there is
// none or the account doesn't see it.
func (h *handlers) visible(w http.ResponseWriter, r *http.Request) (win *maintenance.Window, all bool, devices []string, scope *access.DeviceScope, ok bool) {
	ctx := r.Context()
	win, err := maintenance.GetWindow(ctx, h.d.Store, r.PathValue("id"))
	if err != nil {
		h.serverError(w, r, "Maintenance window", err)
		return nil, false, nil, nil, false
	}
	if win != nil {
		if scope, err = h.scope(r); err != nil {
			h.serverError(w, r, "Device scope", err)
			return nil, false, nil, nil, false
		}
		all, devices, err = h.svc.Devices(ctx, win)
		if err != nil {
			devices = nil
		}
		if visibleTo(scope, win, all, devices, kit.UserID(r)) {
			return win, all, devices, scope, true
		}
	}
	kit.FailCode(w, r, http.StatusNotFound, kit.T(r, "api_errors.maintenance_window_not_found", nil), "maintenance_not_found")
	return nil, false, nil, nil, false
}

// get answers GET /api/maintenance/windows/{id}, with the ids of the
// devices it holds now (none listed for the whole server).
func (h *handlers) get(w http.ResponseWriter, r *http.Request) {
	win, all, devices, scope, ok := h.visible(w, r)
	if !ok {
		return
	}
	held, _ := maintenance.HeldCounts(r.Context(), h.d.Store)
	if devices == nil {
		devices = []string{}
	}
	kit.OK(w, r, map[string]any{"window": h.out(r.Context(), win, all, devices, held, h.mayEdit(r, scope, win, all), h.now()), "device_ids": devices})
}

// body is what create and update take. Every field is optional on an
// update; a create needs a name, a scope and a time.
type body struct {
	Name     *string          `json:"name"`
	Note     *string          `json:"note"`
	Scope    *string          `json:"scope"`
	Devices  []string         `json:"devices"`
	Schedule *string          `json:"schedule"`
	StartMS  *httpx.MilliTime `json:"starts_at"`
	EndMS    *httpx.MilliTime `json:"ends_at"`
	// Minutes starts a window that runs once now, for that many minutes.
	Minutes     *int     `json:"minutes"`
	Days        []string `json:"days"`
	StartTime   *string  `json:"start_time"`
	DurationMin *int     `json:"duration_minutes"`
	Cron        *string  `json:"cron"`
	TimeZone    *string  `json:"time_zone"`
	GraceMin    *int     `json:"grace_minutes"`
	Source      *string  `json:"source"`
}

// bind reads the body of create and update and answers the refusal
// itself: a member of the wrong type is named ("minutes" for 1.5), anything
// else is no JSON object.
func bind(w http.ResponseWriter, r *http.Request, b *body) bool {
	if refused := renamed.Refusal(renamed.MaintenanceWindow, kit.Body(r).Has); refused != "" {
		kit.FailCode(w, r, http.StatusBadRequest, refused, "maintenance_body")
		return false
	}
	err := kit.Bind(r, b)
	if err == nil {
		return true
	}
	if errors.Is(err, httpx.ErrTimeFormat) {
		// The member whose text is no time: starts_at first
		var given struct {
			StartsAt *string `json:"starts_at"`
		}
		member := "ends_at"
		if kit.Bind(r, &given) == nil && given.StartsAt != nil {
			if _, bad := httpx.ParseTime(*given.StartsAt); bad != nil {
				member = "starts_at"
			}
		}
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.time_format", kit.Vars("member", member, "example", httpx.TimeExample)), "time_format")
		return false
	}
	var wrong *json.UnmarshalTypeError
	if errors.As(err, &wrong) && wrong.Field != "" {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.member_wrong_type", kit.Vars("member", wrong.Field)), "maintenance_body")
		return false
	}
	kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.request_needs_json_object", nil), "maintenance_body")
	return false
}

// refusal is a 4xx answer.
type refusal struct {
	status        int
	message, code string
}

func (e *refusal) Error() string { return e.message }

func bad(message, code string) *refusal {
	return &refusal{status: http.StatusBadRequest, message: message, code: code}
}

func (h *handlers) refuse(w http.ResponseWriter, r *http.Request, err error) {
	var ref *refusal
	if errors.As(err, &ref) {
		kit.FailCode(w, r, ref.status, ref.message, ref.code)
		return
	}
	var unknown *maintenance.UnknownError
	if errors.As(err, &unknown) {
		kit.FailCode(w, r, http.StatusBadRequest, unknown.Error(), "maintenance_unknown_targets")
		return
	}
	h.serverError(w, r, "Maintenance window", err)
}

// apply writes the members of b into win and checks the result.
func (h *handlers) apply(win *maintenance.Window, b body, now time.Time, creating bool) error {
	endBefore := win.EndMS
	if creating || win.Schedule != maintenance.Once {
		endBefore = 0
	}
	if b.Name != nil {
		win.Name = strings.TrimSpace(*b.Name)
	}
	if win.Name == "" || len([]rune(win.Name)) > 120 {
		return bad("A window needs a name of up to 120 characters", "maintenance_name")
	}
	if b.Note != nil {
		win.Note = strings.TrimSpace(*b.Note)
		if len([]rune(win.Note)) > 2000 {
			return bad("The note can have up to 2000 characters", "maintenance_note")
		}
	}
	if len(b.Devices) > 0 {
		win.Scope = maintenance.NormalizeScope(strings.Join(b.Devices, "\n"))
	} else if b.Scope != nil {
		win.Scope = maintenance.NormalizeScope(*b.Scope)
	}
	if win.Scope == "" {
		return bad("Name the devices, groups, organizations, tags or sites the window is for", "maintenance_scope_empty")
	}
	parts := db.SplitFleetTargets(win.Scope)
	if len(parts) > 500 {
		return bad("Name at most 500 devices or groups", "maintenance_scope_empty")
	}
	if len(parts) > 1 && slices.ContainsFunc(parts, func(p string) bool { return strings.EqualFold(p, maintenance.ScopeAll) }) {
		return bad(`"all" stands for every device and can't be mixed with other devices or groups`, "maintenance_scope_all")
	}
	if b.Schedule != nil {
		win.Schedule = *b.Schedule
	}
	if b.Minutes != nil {
		if *b.Minutes < 1 || *b.Minutes > maintenance.MaxDurationMin {
			return bad("A window started now runs 1 minute to 7 days", "maintenance_schedule")
		}
		win.Schedule, win.StartMS, win.EndMS = maintenance.Once, httpx.MilliTimeOf(now), httpx.MilliTimeOf(now.Add(time.Duration(*b.Minutes)*time.Minute))
	}
	if win.Schedule == "" {
		win.Schedule = maintenance.Once
	}
	if b.StartMS != nil {
		win.StartMS = *b.StartMS
	}
	if b.EndMS != nil {
		win.EndMS = *b.EndMS
	}
	if b.Days != nil {
		days, err := maintenance.ParseDays(strings.Join(b.Days, ","))
		if err != nil {
			return bad(strings.TrimPrefix(err.Error(), maintenance.ErrSchedule.Error()+": "), "maintenance_schedule")
		}
		win.Days = days
	}
	if b.StartTime != nil {
		win.StartTime = strings.TrimSpace(*b.StartTime)
	}
	if b.DurationMin != nil {
		win.DurationMin = *b.DurationMin
	}
	if b.Cron != nil {
		win.Cron = strings.TrimSpace(*b.Cron)
	}
	if b.TimeZone != nil {
		zone := strings.TrimSpace(*b.TimeZone)
		if zone != "" {
			if _, err := time.LoadLocation(zone); err != nil || strings.EqualFold(zone, "local") {
				return bad("Pick a time zone such as Europe/Berlin", "maintenance_time_zone")
			}
		}
		win.TimeZone = zone
	}
	if b.GraceMin != nil {
		if *b.GraceMin < 0 || *b.GraceMin > maintenance.MaxGraceMin {
			return bad("The grace time is 0 minutes to 1 day", "maintenance_grace")
		}
		win.GraceMin = *b.GraceMin
	}
	if b.Source != nil && creating {
		switch *b.Source {
		case maintenance.SourceManual, maintenance.SourceDevices:
			win.Source = *b.Source
		default:
			return bad("Unknown source", "maintenance_source")
		}
	}
	// Keep only the fields of the schedule's kind
	switch win.Schedule {
	case maintenance.Once:
		win.Days, win.StartTime, win.DurationMin, win.Cron = []string{}, "", 0, ""
		if win.EndMS == 0 && win.Source != maintenance.SourceFleetTask {
			return bad("A window that runs once needs an end", "maintenance_schedule")
		}
		// A window that is over before it is saved would hold nothing and
		// only announce an end; an end left as it was stays as it is
		if win.EndMS != 0 && win.EndMS != endBefore && int64(win.EndMS) <= now.UnixMilli() {
			return bad("The end has to be in the future", "maintenance_schedule")
		}
	case maintenance.Weekly:
		win.StartMS, win.EndMS, win.Cron = 0, 0, ""
	case maintenance.Cron:
		win.StartMS, win.EndMS, win.Days, win.StartTime = 0, 0, []string{}, ""
	}
	if win.Days == nil {
		win.Days = []string{}
	}
	if err := win.ScheduleIn(time.UTC).Check(); err != nil {
		return bad(strings.TrimPrefix(err.Error(), maintenance.ErrSchedule.Error()+": "), "maintenance_schedule")
	}
	return nil
}

// allowed checks that the account may hold the alerts of the window's
// devices: server.config for the whole server, otherwise every device in
// its device scope. It returns the devices.
func (h *handlers) allowed(r *http.Request, win *maintenance.Window) (all bool, devices []string, err error) {
	all, devices, err = h.svc.Devices(r.Context(), win)
	if err != nil {
		return false, nil, err
	}
	if all {
		if !kit.HasPermission(r, "server.config") {
			return false, nil, &refusal{http.StatusForbidden, "A window for the whole server needs the permission to manage the server's settings", "maintenance_whole_server"}
		}
		return true, nil, nil
	}
	scope, err := h.scope(r)
	if err != nil {
		return false, nil, err
	}
	if scope.Unlimited() {
		return false, devices, nil
	}
	var outside []string
	for _, d := range devices {
		if !scope.Has(d) {
			outside = append(outside, d)
		}
	}
	if len(outside) > 0 {
		return false, nil, &refusal{http.StatusForbidden, "The window names devices outside your device scope", "maintenance_scope"}
	}
	return false, devices, nil
}

func describe(win *maintenance.Window) string {
	text := "Window " + win.ID + ": " + win.Name + ", " + win.Schedule
	switch win.Schedule {
	case maintenance.Once:
		text += " from " + time.UnixMilli(int64(win.StartMS)).UTC().Format(time.RFC3339)
		if win.EndMS != 0 {
			text += " to " + time.UnixMilli(int64(win.EndMS)).UTC().Format(time.RFC3339)
		}
	case maintenance.Weekly:
		text += " " + strings.Join(win.Days, ",") + " " + win.StartTime + " for " + strconv.Itoa(win.DurationMin) + " min"
	case maintenance.Cron:
		text += " " + win.Cron + " for " + strconv.Itoa(win.DurationMin) + " min"
	}
	return text + ", devices: " + strings.ReplaceAll(win.Scope, "\n", ", ")
}

// create answers POST /api/maintenance/windows with a body (see body):
// the window as it is stored. {devices, minutes} starts one now. Audit
// entry "maintenance_window_created".
func (h *handlers) create(w http.ResponseWriter, r *http.Request) {
	var b body
	if !bind(w, r, &b) {
		return
	}
	now := h.now()
	win := &maintenance.Window{GraceMin: maintenance.DefaultGraceMin, Days: []string{}}
	if err := h.apply(win, b, now, true); err != nil {
		h.refuse(w, r, err)
		return
	}
	all, devices, err := h.allowed(r, win)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	if user := kit.User(r); user != nil {
		win.CreatedBy = user.Username
	}
	win.CreatedByID = kit.UserID(r)
	win.CreatedMS, win.UpdatedMS = httpx.MilliTime(now.UnixMilli()), httpx.MilliTime(now.UnixMilli())
	if err := maintenance.InsertWindow(r.Context(), h.d.Store, win); err != nil {
		h.serverError(w, r, "Maintenance window create", err)
		return
	}
	h.svc.Invalidate()
	_ = h.d.LogAction(r, "maintenance_window_created", describe(win))
	h.svc.Sweep(r.Context())
	kit.JSON(w, r, http.StatusCreated, map[string]any{"success": true, "data": map[string]any{
		"window": h.out(r.Context(), win, all, devices, nil, true, now)}})
}

// update answers PATCH /api/maintenance/windows/{id}: the members given
// are changed, with the checks of create. Audit entry
// "maintenance_window_changed".
func (h *handlers) update(w http.ResponseWriter, r *http.Request) {
	win, wasAll, _, _, ok := h.visible(w, r)
	if !ok {
		return
	}
	if wasAll && !kit.HasPermission(r, "server.config") {
		h.refuse(w, r, &refusal{http.StatusForbidden, "A window for the whole server needs the permission to manage the server's settings", "maintenance_whole_server"})
		return
	}
	var b body
	if !bind(w, r, &b) {
		return
	}
	now := h.now()
	if err := h.apply(win, b, now, false); err != nil {
		h.refuse(w, r, err)
		return
	}
	all, devices, err := h.allowed(r, win)
	if err != nil {
		h.refuse(w, r, err)
		return
	}
	win.UpdatedMS = httpx.MilliTime(now.UnixMilli())
	if err := maintenance.UpdateWindow(r.Context(), h.d.Store, win); err != nil {
		h.serverError(w, r, "Maintenance window change", err)
		return
	}
	h.svc.Invalidate()
	_ = h.d.LogAction(r, "maintenance_window_changed", describe(win))
	h.svc.Sweep(r.Context())
	held, _ := maintenance.HeldCounts(r.Context(), h.d.Store)
	kit.OK(w, r, map[string]any{"window": h.out(r.Context(), win, all, devices, held, true, now)})
}

// editable is visible for a change: the whole server needs server.config.
func (h *handlers) editable(w http.ResponseWriter, r *http.Request) (*maintenance.Window, bool, []string, bool) {
	win, all, devices, _, ok := h.visible(w, r)
	if !ok {
		return nil, false, nil, false
	}
	if all && !kit.HasPermission(r, "server.config") {
		h.refuse(w, r, &refusal{http.StatusForbidden, "A window for the whole server needs the permission to manage the server's settings", "maintenance_whole_server"})
		return nil, false, nil, false
	}
	return win, all, devices, true
}

// remove answers DELETE /api/maintenance/windows/{id}. The alerts it held
// stay, marked with its name. Audit entry "maintenance_window_deleted".
func (h *handlers) remove(w http.ResponseWriter, r *http.Request) {
	win, _, _, ok := h.editable(w, r)
	if !ok {
		return
	}
	if err := maintenance.DeleteWindow(r.Context(), h.d.Store, win.ID); err != nil {
		h.serverError(w, r, "Maintenance window delete", err)
		return
	}
	h.svc.Invalidate()
	_ = h.d.LogAction(r, "maintenance_window_deleted", "Window "+win.ID+": "+win.Name)
	kit.OK(w, r, nil)
}

// end answers POST /api/maintenance/windows/{id}/end: the run that is on
// ends now; the grace time follows. A window that is not running is 409
// maintenance_not_running. Audit entry "maintenance_window_ended_early".
func (h *handlers) end(w http.ResponseWriter, r *http.Request) {
	win, all, devices, ok := h.editable(w, r)
	if !ok {
		return
	}
	now := h.now()
	zone := h.svc.ZoneOf(r.Context(), win)
	run, running := maintenance.RunningAt(win, zone, now)
	if !running {
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.window_not_running", nil), "maintenance_not_running")
		return
	}
	if win.Schedule == maintenance.Once {
		win.EndMS = httpx.MilliTime(now.UnixMilli())
		if win.EndMS <= win.StartMS {
			win.EndMS = win.StartMS + 1
		}
	} else {
		win.CutFromMS, win.CutToMS = run.Start.UnixMilli(), now.UnixMilli()
	}
	win.UpdatedMS = httpx.MilliTime(now.UnixMilli())
	if err := maintenance.UpdateWindow(r.Context(), h.d.Store, win); err != nil {
		h.serverError(w, r, "Maintenance window end", err)
		return
	}
	h.svc.Invalidate()
	_ = h.d.LogAction(r, "maintenance_window_ended_early", "Window "+win.ID+": "+win.Name+", grace time "+strconv.Itoa(win.GraceMin)+" min")
	h.svc.Sweep(r.Context())
	held, _ := maintenance.HeldCounts(r.Context(), h.d.Store)
	kit.OK(w, r, map[string]any{"window": h.out(r.Context(), win, all, devices, held, true, now)})
}

type extendBody struct {
	Minutes int `json:"minutes"`
}

// extend answers POST /api/maintenance/windows/{id}/extend {minutes}: the
// run that is on (or in its grace time) ends that many minutes later than
// it would. Audit entry "maintenance_window_extended".
func (h *handlers) extend(w http.ResponseWriter, r *http.Request) {
	win, all, devices, ok := h.editable(w, r)
	if !ok {
		return
	}
	var b extendBody
	if err := kit.Bind(r, &b); err != nil || b.Minutes < 1 || b.Minutes > maintenance.MaxDurationMin {
		kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.extend_by_1_minute_7_days", nil), "maintenance_extend")
		return
	}
	now := h.now()
	zone := h.svc.ZoneOf(r.Context(), win)
	run, holding := maintenance.HoldRun(win, zone, now)
	if !holding {
		kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.window_not_running", nil), "maintenance_not_running")
		return
	}
	end := run.End
	if end.Before(now) {
		end = now
	}
	end = end.Add(time.Duration(b.Minutes) * time.Minute)
	if win.Schedule == maintenance.Once {
		if win.EndMS == 0 {
			// the open window of a fleet task: it ends with the task
			kit.FailCode(w, r, http.StatusConflict, kit.T(r, "api_errors.window_ends_when_fleet_task_done", nil), "maintenance_open")
			return
		}
		win.EndMS = httpx.MilliTime(end.UnixMilli())
		if time.Duration(win.EndMS-win.StartMS)*time.Millisecond > maintenance.MaxOnce {
			kit.FailCode(w, r, http.StatusBadRequest, kit.T(r, "api_errors.window_last_at_most_31_days", nil), "maintenance_extend")
			return
		}
	} else {
		win.CutFromMS, win.CutToMS = run.Start.UnixMilli(), end.UnixMilli()
	}
	win.UpdatedMS = httpx.MilliTime(now.UnixMilli())
	if err := maintenance.UpdateWindow(r.Context(), h.d.Store, win); err != nil {
		h.serverError(w, r, "Maintenance window extend", err)
		return
	}
	h.svc.Invalidate()
	_ = h.d.LogAction(r, "maintenance_window_extended", fmt.Sprintf("Window %s: %s, by %d min, until %s", win.ID, win.Name, b.Minutes, end.UTC().Format(time.RFC3339)))
	held, _ := maintenance.HeldCounts(r.Context(), h.d.Store)
	kit.OK(w, r, map[string]any{"window": h.out(r.Context(), win, all, devices, held, true, now)})
}

// heldDevice is a device a window holds now.
type heldDevice struct {
	WindowID   string `json:"window_id"`
	WindowName string `json:"window_name"`
	// UntilMS is the end of the run; the grace time follows.
	UntilMS httpx.MilliTime `json:"ends_at"`
	// Grace says the run is over and the grace time runs.
	Grace bool `json:"grace"`
	// GraceMin is the window's grace time in minutes.
	GraceMin int `json:"grace_minutes"`
	// CanEnd and CanExtend say the account may end the run now or extend
	// it, so the device list and the device page offer End and Extend to
	// accounts that can't open the Automation page.
	CanEnd    bool `json:"can_end"`
	CanExtend bool `json:"can_extend"`
}

// devices answers GET /api/maintenance/devices?device_id=: the devices in
// the account's scope that a window holds now, by id, for the icon in the
// device list and the banner on the device page, with whether the account
// may end or extend the window. A window for the whole server holds every
// device, so it is answered as "all".
func (h *handlers) devices(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	scope, err := h.scope(r)
	if err != nil {
		h.serverError(w, r, "Device scope", err)
		return
	}
	windows, err := maintenance.ListWindows(ctx, h.d.Store)
	if err != nil {
		h.serverError(w, r, "Maintenance windows", err)
		return
	}
	only := r.URL.Query().Get("device_id")
	now := h.now()
	out := map[string]heldDevice{}
	var all *heldDevice
	// Of several windows the one created first holds a device, as
	// maintenance.Service.HoldFor decides: read them oldest first, and a
	// device whose own window came after one for the whole server is left
	// to "all"
	sort.SliceStable(windows, func(i, j int) bool { return windows[i].CreatedMS < windows[j].CreatedMS })
	for _, win := range windows {
		zone := h.svc.ZoneOf(ctx, win)
		run, holding := maintenance.HoldRun(win, zone, now)
		if !holding {
			continue
		}
		held := heldDevice{WindowID: win.ID, WindowName: win.Name, UntilMS: httpx.MilliTime(run.End.UnixMilli()), Grace: !now.Before(run.End), GraceMin: win.GraceMin}
		whole, devices, err := h.svc.Devices(ctx, win)
		if err != nil {
			continue
		}
		// End and Extend as the routes allow them: the account manages
		// devices and sees every device of the window
		if h.mayEdit(r, scope, win, whole) && visibleTo(scope, win, whole, devices, kit.UserID(r)) {
			held.CanEnd = !held.Grace
			held.CanExtend = win.Schedule != maintenance.Once || win.EndMS != 0
		}
		if whole {
			if all == nil {
				all = &held
			}
			continue
		}
		if all != nil {
			continue
		}
		for _, d := range devices {
			if (only != "" && d != only) || !scope.Has(d) {
				continue
			}
			if _, seen := out[d]; !seen {
				out[d] = held
			}
		}
	}
	kit.OK(w, r, map[string]any{"devices": out, "all": all})
}
