// Package reports is the report engine of the console: reports made on
// demand from the devices, activity, data guard events, audit log,
// tickets, network targets, inventories and alerts, as JSON or CSV.
//
// Each report reads its tables as the old console's database adapter did
// and computes with the values its JavaScript had, so a report has the
// same bytes on each database as before: counts by name (see tally),
// times as text on SQLite and as dates on PostgreSQL, numbers as
// JavaScript prints them.
package reports

import (
	"context"
	"math"
	"sort"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/goapi"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Options configure an Engine.
type Options struct {
	// DB is the console's database.
	DB *store.DB
	// Now is the clock for generated_at. Default time.Now.
	Now func() time.Time
	// Location is the zone in which a PostgreSQL time without a zone is
	// read and a time is written where a report counts values by their
	// text. Default UTC, the zone the database keeps its times in.
	Location *time.Location
	// SyncPeers brings the console's device table up to date with the
	// server's before the engine reads it (syncGoPeers in getAllPeers and
	// getPeerStats). Default: the table is read as it is.
	SyncPeers func(context.Context)
	// MaxActivityRange is the longest time an activity report covers: a
	// range that starts earlier, or has no start, starts this long before
	// its end, or before now without an end. Default
	// DefaultMaxActivityRange.
	MaxActivityRange time.Duration
}

// DefaultMaxActivityRange is the longest time an activity report covers
// unless Options say otherwise.
const DefaultMaxActivityRange = 366 * 24 * time.Hour

// Engine makes reports.
type Engine struct {
	db *store.DB
	// query runs the statements that read rows: db, or in a test a
	// database that notes them.
	query       store.Querier
	now         func() time.Time
	clock       clock
	sync        func(context.Context)
	maxActivity time.Duration
}

// New returns an engine.
func New(opts Options) *Engine {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Location == nil {
		opts.Location = time.UTC
	}
	if opts.SyncPeers == nil {
		opts.SyncPeers = func(context.Context) {}
	}
	if opts.MaxActivityRange <= 0 {
		opts.MaxActivityRange = DefaultMaxActivityRange
	}
	return &Engine{
		db: opts.DB, query: opts.DB, now: opts.Now, clock: clock{loc: opts.Location},
		sync: opts.SyncPeers, maxActivity: opts.MaxActivityRange,
	}
}

// Filters are the time range of a report as the request gave it, and the
// devices of the account it is made for. The reports of dated rows read
// the range (activity, data guard events and audit entries, tickets by
// the day they were made, network checks, alerts); the device and
// inventory reports show the current state. The range goes back in every
// report's filters.
type Filters struct {
	From, To jsbind.Value
	// Scope holds the devices the account may see; nil sees every device.
	// The devices outside it, and their activity, data guard events,
	// inventories, alerts and tickets, are left out of the reports. The
	// alert rules and the network targets are read whole.
	Scope *access.DeviceScope
	// Tickets is which tickets the account reads, for the tickets report;
	// its scope is Scope.
	Tickets access.TicketReach
	// Audit is what the account may read of the audit log, for the
	// security report; nil keeps every entry.
	Audit *auditlog.View
	// Fields are the device fields the device lists show (DeviceFields);
	// nil shows none. Only the reports of TakesDeviceFields read them.
	Fields *DeviceFields
	// from and to are the range as the statements bind it (see bound),
	// set by Generate.
	from, to string
	// text holds the lists whose CSV differs from their JSON, by section:
	// the device lists with field columns, their values as text.
	text map[string][]any
}

// RangeError is the error for a from or to that is no date or time.
type RangeError struct {
	Name string
}

func (e *RangeError) Error() string {
	return e.Name + " must be a date (2026-12-02) or a time in " + httpx.TimeFormatHint
}

// bound reads from or to (name) of a request as an ISO time in UTC with
// milliseconds, the form the activity tables hold; "" for a value that is
// not true, which sets no bound. A date alone is the start of that day in
// UTC, as to its last millisecond; a time is RFC 3339 with a zone. Anything
// else, a time without a zone too, is a RangeError.
func bound(v jsbind.Value, name string) (string, error) {
	if !v.Truthy() {
		return "", nil
	}
	if v.IsString() {
		if day, err := time.Parse(time.DateOnly, v.Str()); err == nil {
			if name == "to" {
				day = day.Add(24*time.Hour - time.Millisecond)
			}
			return httpx.ISOTime(day), nil
		}
		if t, err := httpx.ParseTime(v.Str()); err == nil {
			return httpx.ISOTime(t), nil
		}
	}
	return "", &RangeError{Name: name}
}

// JSON is JSON.stringify of the filters: the members that are not
// undefined, in the order from, to; then the keys of the field columns
// (fields) and the key the devices are grouped by (group_by) when the
// report shows device fields.
func (f Filters) JSON() string {
	out := []byte{'{'}
	for _, m := range []struct {
		key   string
		value jsbind.Value
	}{{"from", f.From}, {"to", f.To}} {
		if m.value.IsUndefined() {
			continue
		}
		if len(out) > 1 {
			out = append(out, ',')
		}
		out = appendQuoted(out, m.key)
		out = append(out, ':')
		if t, err := httpx.ParseTime(m.value.Str()); m.value.IsString() && err == nil {
			// A time as the API writes times; a date alone stays as it is
			out = appendQuoted(out, httpx.ISOTime(t))
			continue
		}
		out = append(out, m.value.JSON()...)
	}
	if f.Fields.active() {
		if len(out) > 1 {
			out = append(out, ',')
		}
		out = append(out, `"fields":[`...)
		for i, key := range f.Fields.Columns {
			if i > 0 {
				out = append(out, ',')
			}
			out = appendQuoted(out, key)
		}
		out = append(out, ']')
		if f.Fields.GroupBy != "" {
			out = append(out, `,"group_by":`...)
			out = appendQuoted(out, f.Fields.GroupBy)
		}
	}
	return string(append(out, '}'))
}

// Report is a generated report.
type Report struct {
	// Type is the name of the report, the text the request gave.
	Type        jsbind.Value
	Label       string
	GeneratedAt string
	Filters     Filters
	// Data is the report itself.
	Data *goapi.Object
}

// MarshalJSON writes {type, label, generated_at, filters, data}.
func (r *Report) MarshalJSON() ([]byte, error) {
	out := []byte(`{"type":`)
	out = append(out, r.Type.JSON()...)
	out = append(out, `,"label":`...)
	out = appendQuoted(out, r.Label)
	out = append(out, `,"generated_at":`...)
	out = appendQuoted(out, r.GeneratedAt)
	out = append(out, `,"filters":`...)
	out = append(out, r.Filters.JSON()...)
	out = append(out, `,"data":`...)
	out = appendJSON(out, r.Data)
	return append(out, '}'), nil
}

// TypeInfo is an entry of ListTypes.
type TypeInfo struct {
	Type  string `json:"type"`
	Label string `json:"label"`
}

type generator func(e *Engine, ctx context.Context, f Filters) (*goapi.Object, error)

// registry holds the report types in the order they are listed.
var registry = []struct {
	key, label string
	generate   generator
}{
	{"devices", "Device Summary", (*Engine).devices},
	{"activity", "Activity Summary", (*Engine).activity},
	{"security", "Security Report", (*Engine).security},
	{"tickets", "Ticket Report", (*Engine).tickets},
	{"network", "Network Report", (*Engine).network},
	{"inventory", "Inventory Report", (*Engine).inventory},
	{"alerts", "Alert Report", (*Engine).alerts},
}

// ListTypes is listReportTypes(): every type with its label.
func ListTypes() []TypeInfo {
	out := make([]TypeInfo, len(registry))
	for i, entry := range registry {
		out[i] = TypeInfo{Type: entry.key, Label: entry.label}
	}
	return out
}

// UnknownTypeError is the error for a type there is no report of. Its
// text is "Unknown report type: " and the type as text.
type UnknownTypeError struct {
	Type string
}

func (e *UnknownTypeError) Error() string { return "Unknown report type: " + e.Type }

// Generate is generateReport(type, opts). The type has to be a text that
// is the name of a report; anything else, a list that holds the name too,
// is an UnknownTypeError. From and to have to be dates or times (bound).
func (e *Engine) Generate(ctx context.Context, typ jsbind.Value, f Filters) (*Report, error) {
	for _, entry := range registry {
		if !typ.IsString() || entry.key != typ.Str() {
			continue
		}
		var err error
		if f.from, err = bound(f.From, "from"); err != nil {
			return nil, err
		}
		if f.to, err = bound(f.To, "to"); err != nil {
			return nil, err
		}
		if !TakesDeviceFields(entry.key) {
			f.Fields = nil
		}
		f.text = map[string][]any{}
		data, err := entry.generate(e, ctx, f)
		if err != nil {
			return nil, err
		}
		return &Report{Type: typ, Label: entry.label, GeneratedAt: httpx.ISOTime(e.now()), Filters: f, Data: data}, nil
	}
	return nil, &UnknownTypeError{Type: typ.ToString()}
}

// numberOrZero is Number(v) || 0; found false is undefined.
func (e *Engine) numberOrZero(v any, found bool) float64 {
	if !found {
		return 0
	}
	n := e.clock.Number(v)
	if math.IsNaN(n) {
		return 0
	}
	return n
}

// devices is generateDeviceReport.
func (e *Engine) devices(ctx context.Context, f Filters) (*goapi.Object, error) {
	peers, err := e.allPeers(ctx, f.Scope)
	if err != nil {
		return nil, err
	}
	stats, err := e.peerStats(ctx, f.Scope)
	if err != nil {
		return nil, err
	}
	platforms := newTally()
	var online, banned float64
	for _, p := range peers {
		platforms.add(e.clock.String(or(p.platform, true, "Unknown")))
		if p.online {
			online++
		}
		if p.banned {
			banned++
		}
	}
	total := float64(len(peers))
	data := goapi.NewObject(
		"total_devices", total,
		"online", online,
		"offline", total-online,
		"banned", banned,
		"platform_distribution", platforms.counts,
		"stats", stats,
	)
	if f.Fields.active() {
		text, err := e.deviceFieldsOf(ctx, f.Fields, peers, data)
		if err != nil {
			return nil, err
		}
		for section, rows := range text {
			f.text[section] = rows
		}
	}
	return data, nil
}

// appUsage is an entry of the activity report's top applications.
type appUsage struct {
	name, category               any
	totalSecs, sessions, devices float64
}

// activityFrom is the start of an activity report's range (see bound),
// moved up to the longest range before its end (Options.MaxActivityRange).
func (e *Engine) activityFrom(from, to string) string {
	end := e.now()
	if t, ok := store.ParseTime(to); to != "" && ok {
		end = t
	}
	earliest := end.Add(-e.maxActivity)
	if t, ok := store.ParseTime(from); from != "" && ok && !t.Before(earliest) {
		return from
	}
	return httpx.ISOTime(earliest)
}

// activity is generateActivityReport over at most the longest range. The
// database counts and sums the reports per device and the time per app.
func (e *Engine) activity(ctx context.Context, f Filters) (*goapi.Object, error) {
	from := e.activityFrom(f.from, f.to)
	perDevice, odd, err := e.activityPerDevice(ctx, from, f.to, f.Scope)
	if err != nil {
		return nil, err
	}
	var reports, active, idle float64
	var devices []any
	for _, d := range perDevice {
		v, found := prop(d, "reports")
		reports += e.numberOrZero(v, found)
		if id := d.Get("device_id"); Truthy(id) {
			devices = append(devices, id)
		}
	}
	for _, d := range append(perDevice, odd...) {
		v, found := prop(d, "active")
		active += e.numberOrZero(v, found)
		v, found = prop(d, "idle")
		idle += e.numberOrZero(v, found)
	}

	appsOf, err := e.appsPerDevice(ctx, from, f.to, f.Scope)
	if err != nil {
		appsOf = nil
	}
	usage := goapi.NewObject()
	for _, id := range devices {
		// PostgreSQL gives an app a row per category
		counted := map[string]bool{}
		for _, app := range appsOf[e.clock.String(id)] {
			name := or(app.Get("app_name"), true, "Unknown")
			key := e.clock.String(name)
			entry, _ := usage.Get(key).(*appUsage)
			if entry == nil {
				entry = &appUsage{name: name, category: or(app.Get("category"), true, "")}
				usage.Set(key, entry)
			}
			v, found := prop(app, "total_secs")
			entry.totalSecs += e.numberOrZero(v, found)
			v, found = prop(app, "session_count")
			entry.sessions += e.numberOrZero(v, found)
			if !counted[key] {
				counted[key] = true
				entry.devices++
			}
		}
	}
	keys := usage.Keys()
	entries := make([]*appUsage, len(keys))
	for i, key := range keys {
		entries[i] = usage.Get(key).(*appUsage)
	}
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].totalSecs > entries[j].totalSecs })
	if len(entries) > 20 {
		entries = entries[:20]
	}
	top := make([]any, len(entries))
	for i, entry := range entries {
		top[i] = goapi.NewObject(
			"name", entry.name, "category", entry.category,
			"total_seconds", entry.totalSecs, "sessions", entry.sessions, "devices", entry.devices,
		)
	}
	return goapi.NewObject(
		"devices_with_activity", float64(len(devices)),
		"daily_reports", reports,
		"total_active_seconds", active,
		"total_idle_seconds", idle,
		"top_applications", top,
	), nil
}

// security is generateSecurityReport.
func (e *Engine) security(ctx context.Context, f Filters) (*goapi.Object, error) {
	stats, err := e.dlpEventStats(ctx, f)
	if err != nil {
		stats = goapi.NewObject("total", 0.0, "blocked", 0.0, "logged", 0.0, "usb_events", 0.0, "file_events", 0.0)
	}

	// The events with details parsed
	var recent []*goapi.Object
	if events, err := e.dlpEvents(ctx, 50, f); err == nil {
		recent = withParsedDetails(events)
	}

	peers, err := e.allPeers(ctx, f.Scope)
	if err != nil {
		return nil, err
	}
	banned := []any{}
	var bannedRows []*goapi.Object
	var bannedIDs []string
	for _, p := range peers {
		if p.banned {
			row := goapi.NewObject("id", p.id, "hostname", p.hostname, "ip", p.ip, "ban_reason", p.banReason)
			banned = append(banned, row)
			bannedRows, bannedIDs = append(bannedRows, row), append(bannedIDs, e.clock.String(p.id))
		}
	}
	if f.Fields.active() {
		r, err := f.Fields.withFields(ctx, bannedRows, bannedIDs)
		if err != nil {
			return nil, err
		}
		banned = list(r.json)
		f.text["banned_devices"] = list(r.text)
	}

	audit, err := e.auditLogs(ctx, 100, 0, f)
	if err != nil {
		return nil, err
	}
	total, err := e.auditCount(ctx, f)
	if err != nil {
		return nil, err
	}
	data := goapi.NewObject(
		"dlp", goapi.NewObject("stats", stats, "recent_events", objects(recent, 20)),
		"banned_devices", banned,
		"audit_log_count", total,
		"recent_audit", objects(audit, 20),
	)
	if f.Fields.active() {
		data.Set("device_fields", f.Fields.describe())
	}
	return data, nil
}

// withParsedDetails is the events with details as
//
//	typeof details === 'string' ? JSON.parse(details) : (details || {})
//
// where details that are text and no JSON are {}.
func withParsedDetails(events []*goapi.Object) []*goapi.Object {
	out := make([]*goapi.Object, len(events))
	for i, event := range events {
		details, found := prop(event, "details")
		var value any = goapi.NewObject()
		switch text, isText := details.(string); {
		case isText:
			if parsed, err := ParseJSON(text); err == nil {
				value = parsed
			}
		case found && Truthy(details):
			value = details
		}
		out[i] = event.Clone().Set("details", value)
	}
	return out
}

// objects is rows.slice(0, n) as an array.
func objects(rows []*goapi.Object, n int) []any {
	if len(rows) > n {
		rows = rows[:n]
	}
	out := make([]any, len(rows))
	for i, row := range rows {
		out[i] = row
	}
	return out
}

// tickets is generateTicketReport over the tickets of the scope made in
// the period.
func (e *Engine) tickets(ctx context.Context, f Filters) (*goapi.Object, error) {
	stats, err := e.ticketStats(ctx, f)
	if err != nil {
		stats = goapi.NewObject("total", 0.0, "open", 0.0, "closed", 0.0, "in_progress", 0.0)
	}
	categories, priorities := newTally(), newTally()
	var total float64
	if byCategory, err := e.ticketsBy(ctx, "category", f); err == nil {
		for _, group := range byCategory {
			n := e.clock.Number(group.Get("n"))
			categories.addN(e.clock.String(or(group.Get("name"), true, "uncategorized")), n)
			total += n
		}
	}
	if byPriority, err := e.ticketsBy(ctx, "priority", f); err == nil {
		for _, group := range byPriority {
			priorities.addN(e.clock.String(or(group.Get("name"), true, "normal")), e.clock.Number(group.Get("n")))
		}
	}
	return goapi.NewObject(
		"stats", stats,
		"total_tickets", total,
		"category_distribution", categories.counts,
		"priority_distribution", priorities.counts,
	), nil
}

// network is generateNetworkReport. With a period each target counts by
// its newest check in the period, and as unknown without one there.
func (e *Engine) network(ctx context.Context, f Filters) (*goapi.Object, error) {
	targets, err := e.networkTargets(ctx)
	if err != nil {
		targets = nil
	}
	if f.from != "" || f.to != "" {
		checks, err := e.lastChecks(ctx, f)
		if err != nil {
			return nil, err
		}
		for _, t := range targets {
			check := checks[e.clock.String(t.Get("id"))]
			if check == nil {
				t.Set("last_status", nil).Set("last_rtt_ms", nil).Set("last_check_at", nil)
				continue
			}
			t.Set("last_status", check.Get("status")).Set("last_rtt_ms", check.Get("rtt_ms")).Set("last_check_at", check.Get("checked_at"))
		}
	}
	var up, down, unknown float64
	list := make([]any, len(targets))
	for i, t := range targets {
		status, _ := t.Get("last_status").(string)
		switch jsLower(status) {
		case "up":
			up++
		case "down":
			down++
		default:
			unknown++
		}
		list[i] = t
	}
	return goapi.NewObject(
		"total_targets", float64(len(targets)),
		"up", up,
		"down", down,
		"unknown", unknown,
		"targets", list,
	), nil
}

// inventory is generateInventoryReport.
func (e *Engine) inventory(ctx context.Context, f Filters) (*goapi.Object, error) {
	inventories, err := e.allInventories(ctx, f.Scope)
	if err != nil {
		inventories = nil
	}
	systems := newTally()
	var ramBytes float64
	for _, inv := range inventories {
		var hw any = goapi.NewObject()
		if isObject(inv.hardware) {
			hw = inv.hardware
		}
		osName, found := prop(hw, "os_name")
		systems.add(e.clock.String(or(osName, found, "Unknown")))

		// Number(hw.memory && hw.memory.total_bytes) || 0
		memory, memoryFound := prop(hw, "memory")
		bytes, bytesFound := memory, memoryFound
		if memoryFound && Truthy(memory) {
			bytes, bytesFound = prop(memory, "total_bytes")
		}
		ramBytes += e.numberOrZero(bytes, bytesFound)
	}
	avg := 0.0
	if n := float64(len(inventories)); n > 0 {
		avg = jsRound(ramBytes / n)
	}
	return goapi.NewObject(
		"total_inventoried", float64(len(inventories)),
		"os_distribution", systems.counts,
		"avg_ram_bytes", avg,
	), nil
}

// alerts is generateAlertReport, with the alerts that were not sent
// marked and counted in held_alerts and quiet_alerts (#392).
func (e *Engine) alerts(ctx context.Context, f Filters) (*goapi.Object, error) {
	rules, err := e.alertRules(ctx)
	if err != nil {
		rules = nil
	}
	history, err := e.alertHistory(ctx, f)
	if err != nil {
		history = nil
	}
	// An alert a maintenance window held or a rule's quiet hours kept
	// back is marked as the alert history of Automation marks it, and
	// counted apart besides the total
	marks, err := e.alertMarks(ctx, history)
	if err != nil {
		marks = nil
	}
	perRule := newTally()
	held, quiet := 0.0, 0.0
	for _, h := range history {
		perRule.add(e.clock.String(or(h.Get("rule_id"), true, "unknown")))
		m, ok := marks[e.clock.String(h.Get("id"))]
		switch {
		case !ok:
		case m.kind == "window":
			held++
			h.Set("held_by", m.windowName)
			h.Set("held_window_id", m.windowID)
		default:
			quiet++
			h.Set("quiet", true)
		}
	}
	active := 0.0
	for _, r := range rules {
		enabled, enabledFound := prop(r, "enabled")
		on, onFound := prop(r, "active")
		if (enabledFound && Truthy(enabled)) || (onFound && Truthy(on)) {
			active++
		}
	}
	return goapi.NewObject(
		"total_rules", float64(len(rules)),
		"active_rules", active,
		"total_alerts", float64(len(history)),
		"alerts_per_rule", perRule.counts,
		"recent_alerts", objects(history, 20),
		"held_alerts", held,
		"quiet_alerts", quiet,
	), nil
}
