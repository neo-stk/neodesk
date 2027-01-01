// Package dataguard holds the data loss prevention routes: the policies
// that say what devices watch (USB sticks, file operations) and the
// events devices reported. The group is mounted twice, at
// /api/dataguard and at /api/nd, and every route of Register answers at
// both. What the devices say about the rules is in reports.go.
//
// The two routes for devices, GET dlp-policies and POST dlp-events, take
// a device token instead of a session (device.go). The apps call them at
// the server's API port, which hands them here (api/device_chat.go).
package dataguard

import (
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

type handlers struct {
	db  *store.DB
	api *goapi.Client
	log *kit.Logger
	// scope is the device scope of the account of a request, nil when it
	// sees every device
	scope func(r *http.Request) (*access.DeviceScope, error)
}

func newHandlers(d *kit.Deps) *handlers {
	h := &handlers{db: d.Store, api: d.GoAPI, log: d.Log.Child("DataGuard")}
	h.scope = func(r *http.Request) (*access.DeviceScope, error) {
		ctx := r.Context()
		return d.DeviceGroups.LimitedScope(ctx, kit.User(r), func() []*goapi.Object {
			return d.Backend.GetAllDevices(ctx, goapi.DeviceFilters{IncludeDeleted: true})
		})
	}
	return h
}

// Register adds the group's routes below the mount.
func Register(d *kit.Deps) {
	h := newHandlers(d)
	r := d.Router
	r.Get("/policies", h.policies, d.RequireAuth, d.RequirePermission("device.view"))
	r.Get("/policies/{id}", h.policy, d.RequireAuth, d.RequirePermission("device.view"))
	r.Post("/policies", h.create, d.RequireAuth, d.RequirePermission("server.config"))
	r.Patch("/policies/{id}", h.update, d.RequireAuth, d.RequirePermission("server.config"))
	r.Delete("/policies/{id}", h.remove, d.RequireAuth, d.RequirePermission("server.config"))
	r.Get("/events", h.events, d.RequireAuth, d.RequirePermission("audit.view"))
	r.Get("/stats", h.stats, d.RequireAuth, d.RequirePermission("audit.view"))
	r.Get("/dlp-policies", h.activePolicies, d.RequireDeviceToken, d.RequireTokenDeviceMatch, d.SignedAnswer("dlp-policies"))
	r.Post("/dlp-events", h.report, d.RequireDeviceToken, d.RequireTokenDeviceMatch)
}

// failure is the group's error answer: {"error":"..."}.
type failure struct {
	Error string `json:"error"`
}

func fail(w http.ResponseWriter, r *http.Request, status int, message string) {
	kit.JSON(w, r, status, failure{Error: message})
}

// maxID is the largest id an id column holds: SERIAL on PostgreSQL.
const maxID = 1<<31 - 1

// policyID is Number(req.params.id). ok is false for a value that is no
// whole number or lies beyond what an id column holds, which names no
// policy on either database.
func policyID(r *http.Request) (id jsbind.Value, ok bool) {
	n := jsbind.ParseNumber(r.PathValue("id"))
	if n != math.Trunc(n) || math.Abs(n) > maxID {
		return jsbind.Undefined, false
	}
	return jsbind.Number(n), true
}

// policies answers GET policies: every policy with its rules as a list. An
// account with a device scope gets those for its devices (cutPolicy).
func (h *handlers) policies(w http.ResponseWriter, r *http.Request) {
	policies, err := listPolicies(r.Context(), h.db)
	if err != nil {
		h.log.Error("GET /policies error:", err)
		fail(w, r, http.StatusInternalServerError, "Failed to fetch policies")
		return
	}
	scope, err := h.scope(r)
	if err != nil {
		h.log.Error("GET /policies error:", err)
		fail(w, r, http.StatusInternalServerError, "Failed to fetch policies")
		return
	}
	mine := make([]row, 0, len(policies))
	for _, p := range policies {
		if cutPolicy(p, scope) {
			mine = append(mine, p)
		}
	}
	kit.JSON(w, r, http.StatusOK, mine)
}

// policy answers GET policies/{id}.
func (h *handlers) policy(w http.ResponseWriter, r *http.Request) {
	id, ok := policyID(r)
	if !ok {
		fail(w, r, http.StatusNotFound, "Policy not found")
		return
	}
	policy, err := policyByID(r.Context(), h.db, id)
	if err != nil {
		h.log.Error("GET /policies/:id error:", err)
		fail(w, r, http.StatusInternalServerError, "Failed to fetch policy")
		return
	}
	scope, err := h.scope(r)
	if err != nil {
		h.log.Error("GET /policies/:id error:", err)
		fail(w, r, http.StatusInternalServerError, "Failed to fetch policy")
		return
	}
	if policy == nil || !cutPolicy(*policy, scope) {
		fail(w, r, http.StatusNotFound, "Policy not found")
		return
	}
	kit.JSON(w, r, http.StatusOK, policy)
}

// rulesText is the rules of a request as the text that is stored:
// JSON.stringify of the list.
func rulesText(rules jsbind.Value) jsbind.Value {
	if rules.IsUndefined() {
		return jsbind.String("[]")
	}
	return jsbind.String(rules.JSON())
}

// enabledFlag is a flag as the statement takes it: 1 or 0 on SQLite, and
// true or false on PostgreSQL.
func (h *handlers) enabledFlag(on bool) jsbind.Value {
	if h.db.IsPostgres() {
		return jsbind.Bool(on)
	}
	if on {
		return jsbind.Number(1)
	}
	return jsbind.Number(0)
}

// flag reads enabled from a body: true or false, also written 1 or 0. A
// text has quotes in its JSON, so "true" as text is no flag.
func flag(v jsbind.Value) (on, ok bool) {
	switch v.JSON() {
	case "true", "1":
		return true, true
	case "false", "0":
		return false, true
	}
	return false, false
}

// checkMembers answers 400 for the first member of the body that is not
// what a policy takes: texts, which may also be null where nullable says
// so, and enabled as a flag. The action allow is refused: the apps let pass
// what no policy covers, and the stricter of two policies wins, so it never did
// anything. A policy stored with it stays as it is.
func checkMembers(w http.ResponseWriter, r *http.Request, texts []string, nullable map[string]bool) bool {
	body := kit.Body(r)
	for _, member := range texts {
		v := jsbind.Of(body.Get(member))
		if v.IsUndefined() || v.IsString() || (v.IsNull() && nullable[member]) {
			continue
		}
		fail(w, r, http.StatusBadRequest, "Invalid "+member)
		return false
	}
	if action, _ := body.String("action"); jsbind.Trim(action) == "allow" {
		fail(w, r, http.StatusBadRequest, "action must be block or log: a policy with allow has no effect")
		return false
	}
	if enabled := jsbind.Of(body.Get("enabled")); !enabled.IsUndefined() {
		if _, ok := flag(enabled); !ok {
			fail(w, r, http.StatusBadRequest, "Invalid enabled")
			return false
		}
	}
	if show := jsbind.Of(body.Get("show_file_names")); !show.IsUndefined() {
		if _, ok := flag(show); !ok {
			fail(w, r, http.StatusBadRequest, "Invalid show_file_names")
			return false
		}
	}
	return true
}

// create answers POST policies with the body
// {name, description?, policy_type?, action?, scope?, show_file_names?,
// enabled?, rules?}: a name that is text, the other texts text or null
// (null takes the default), show_file_names and enabled flags (without
// enabled a policy is on, without show_file_names it is off) and rules a
// list.
func (h *handlers) create(w http.ResponseWriter, r *http.Request) {
	body := kit.Body(r)
	name, isText := body.String("name")
	name = jsbind.Trim(name)
	if !isText || name == "" {
		fail(w, r, http.StatusBadRequest, "Policy name is required")
		return
	}
	rules := jsbind.Of(body.Get("rules"))
	if !rules.IsUndefined() && !rules.IsArray() {
		fail(w, r, http.StatusBadRequest, "rules must be an array")
		return
	}
	texts := []string{"description", "policy_type", "action", "scope"}
	if !checkMembers(w, r, texts, map[string]bool{"description": true, "policy_type": true, "action": true, "scope": true}) {
		return
	}
	on := true
	if enabled := jsbind.Of(body.Get("enabled")); !enabled.IsUndefined() {
		on, _ = flag(enabled)
	}
	enabled := h.enabledFlag(on)
	showNames := false
	if show := jsbind.Of(body.Get("show_file_names")); !show.IsUndefined() {
		showNames, _ = flag(show)
	}
	empty := jsbind.String("")
	policy, err := createPolicy(r.Context(), h.db, newPolicy{
		Name:          jsbind.String(name),
		Description:   jsbind.Of(body.Get("description")).Or(empty),
		PolicyType:    jsbind.Of(body.Get("policy_type")).Or(empty),
		Action:        jsbind.Of(body.Get("action")).Or(jsbind.String("log")),
		Scope:         jsbind.Of(body.Get("scope")).Or(empty),
		ShowFileNames: h.enabledFlag(showNames),
		Enabled:       enabled,
		Rules:         rulesText(rules),
	})
	if err != nil {
		h.log.Error("POST /policies error:", err)
		fail(w, r, http.StatusInternalServerError, "Failed to create policy")
		return
	}
	kit.JSON(w, r, http.StatusCreated, policy)
}

// update answers PATCH policies/{id}: every member of the body that names
// a column is written: a name that is text, the other texts text (scope
// also null), show_file_names and enabled flags and rules a list. A body
// that names none answers the policy as it is.
func (h *handlers) update(w http.ResponseWriter, r *http.Request) {
	id, ok := policyID(r)
	if !ok {
		fail(w, r, http.StatusNotFound, "Policy not found")
		return
	}
	exists, err := policyExists(r.Context(), h.db, id)
	if err != nil {
		h.log.Error("PATCH /policies/:id error:", err)
		fail(w, r, http.StatusInternalServerError, "Failed to update policy")
		return
	}
	if !exists {
		fail(w, r, http.StatusNotFound, "Policy not found")
		return
	}
	body := kit.Body(r)
	rules := jsbind.Of(body.Get("rules"))
	if !rules.IsUndefined() && !rules.IsArray() {
		fail(w, r, http.StatusBadRequest, "rules must be an array")
		return
	}
	if name, isText := body.String("name"); body.Has("name") && (!isText || jsbind.Trim(name) == "") {
		fail(w, r, http.StatusBadRequest, "Policy name is required")
		return
	}
	if !checkMembers(w, r, []string{"description", "policy_type", "action", "scope"}, map[string]bool{"scope": true}) {
		return
	}
	var changes []change
	for _, column := range []string{"name", "description", "policy_type", "action", "scope"} {
		if body.Has(column) {
			value := jsbind.Of(body.Get(column))
			if column == "name" {
				value = jsbind.String(jsbind.Trim(value.Str()))
			}
			changes = append(changes, change{column, value})
		}
	}
	if body.Has("enabled") {
		on, _ := flag(jsbind.Of(body.Get("enabled")))
		changes = append(changes, change{"enabled", h.enabledFlag(on)})
	}
	if body.Has("show_file_names") {
		on, _ := flag(jsbind.Of(body.Get("show_file_names")))
		changes = append(changes, change{"show_file_names", h.enabledFlag(on)})
	}
	if !rules.IsUndefined() {
		changes = append(changes, change{"rules", rulesText(rules)})
	}
	updated, err := updatePolicy(r.Context(), h.db, id, changes)
	if err != nil {
		h.log.Error("PATCH /policies/:id error:", err)
		fail(w, r, http.StatusInternalServerError, "Failed to update policy")
		return
	}
	kit.JSON(w, r, http.StatusOK, updated)
}

type done struct {
	OK bool `json:"ok"`
}

// remove answers DELETE policies/{id}.
func (h *handlers) remove(w http.ResponseWriter, r *http.Request) {
	id, ok := policyID(r)
	if !ok {
		fail(w, r, http.StatusNotFound, "Policy not found")
		return
	}
	ok, err := deletePolicy(r.Context(), h.db, id)
	if err != nil {
		h.log.Error("DELETE /policies/:id error:", err)
		fail(w, r, http.StatusInternalServerError, "Failed to delete policy")
		return
	}
	if !ok {
		fail(w, r, http.StatusNotFound, "Policy not found")
		return
	}
	kit.JSON(w, r, http.StatusOK, done{OK: true})
}

// filterText reads a filter of the event list as text: a parameter the
// query gives once, or the first value of one it gives more than once or
// as a list. A parameter given as an object, like a missing one, is no
// filter ("").
func filterText(rawQuery, name string) string {
	v := jsbind.Query(rawQuery, name)
	if v.IsArray() {
		items := v.Items()
		if len(items) == 0 {
			return ""
		}
		v = items[0]
	}
	if v.IsString() {
		return v.Str()
	}
	return ""
}

// maxEvents is the largest limit of the event list, and its limit when
// the request gives none.
const maxEvents = 500

// limitOf reads the limit of the event list: maxEvents for none, ok false
// for text that is no whole number from 1 to maxEvents written in digits.
func limitOf(text string) (int, bool) {
	if text == "" {
		return maxEvents, true
	}
	if strings.Trim(text, "0123456789") != "" || len(text) > 4 {
		return 0, false
	}
	n, err := strconv.Atoi(text)
	return n, err == nil && n >= 1 && n <= maxEvents
}

// window is one end of the time window of the event list: zero for none.
// day says a date alone was given as the end, which takes in that day.
type window struct {
	at  time.Time
	day bool
}

// windowOf reads from (isEnd false) or to (isEnd true): a date, or a date
// and time as the console writes them, with or without a zone (none is
// UTC). A date alone as the end stands for the start of the next day,
// which the window leaves out. ok is false for text that is no time.
func windowOf(text string, isEnd bool) (window, bool) {
	if text == "" {
		return window{}, true
	}
	if day, err := time.Parse(time.DateOnly, text); err == nil {
		if isEnd {
			return window{at: day.AddDate(0, 0, 1), day: true}, true
		}
		return window{at: day}, true
	}
	at, ok := store.ParseTime(text)
	return window{at: at}, ok
}

// events answers GET events?device_id=&event_source=&event_type=&limit=
// &from=&to=: the reported events, newest first, 500 at most. limit,
// when given, is a whole number from 1 to 500; from and to are times, a
// date alone as to taking in that whole day. Anything else is 400. An
// account with a device scope gets the events of its devices.
func (h *handlers) events(w http.ResponseWriter, r *http.Request) {
	query := func(name string) string { return filterText(r.URL.RawQuery, name) }
	filter := eventFilter{
		DeviceID:    query("device_id"),
		EventSource: query("event_source"),
		EventType:   query("event_type"),
	}
	var ok bool
	if filter.Limit, ok = limitOf(query("limit")); !ok {
		fail(w, r, http.StatusBadRequest, "Invalid limit")
		return
	}
	for _, end := range []struct {
		name  string
		into  *window
		isEnd bool
	}{{"from", &filter.From, false}, {"to", &filter.To, true}} {
		if *end.into, ok = windowOf(query(end.name), end.isEnd); !ok {
			fail(w, r, http.StatusBadRequest, "Invalid "+end.name)
			return
		}
	}
	var err error
	if filter.Scope, err = h.scope(r); err != nil {
		h.log.Error("GET /events error:", err)
		fail(w, r, http.StatusInternalServerError, "Failed to fetch events")
		return
	}
	events, err := listEvents(r.Context(), h.db, filter)
	if err != nil {
		h.log.Error("GET /events error:", err)
		fail(w, r, http.StatusInternalServerError, "Failed to fetch events")
		return
	}
	kit.JSON(w, r, http.StatusOK, events)
}

// stats answers GET stats, over the events events shows the account.
func (h *handlers) stats(w http.ResponseWriter, r *http.Request) {
	scope, err := h.scope(r)
	if err != nil {
		h.log.Error("GET /stats error:", err)
		fail(w, r, http.StatusInternalServerError, "Failed to fetch stats")
		return
	}
	stats, err := countEvents(r.Context(), h.db, scope)
	if err != nil {
		h.log.Error("GET /stats error:", err)
		fail(w, r, http.StatusInternalServerError, "Failed to fetch stats")
		return
	}
	kit.JSON(w, r, http.StatusOK, stats)
}
