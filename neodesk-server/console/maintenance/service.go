package maintenance

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/alerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
)

// Logger takes the lines the service logs.
type Logger interface {
	Info(args ...any)
	Error(args ...any)
}

// Options are the settings of a Service.
type Options struct {
	// DB is the console's database.
	DB *store.DB
	// Resolve names the devices of a scope that is not "all".
	Resolve func(ctx context.Context, scope string) ([]string, error)
	// Zone is the server's time zone. Nil means serverzone.Location(),
	// SERVER_TIMEZONE or the zone saved on Settings, Time.
	Zone func(ctx context.Context) *time.Location
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
	// Audit writes an audit entry of the server itself (no account).
	Audit func(ctx context.Context, action, details string)
	// Logger takes what the service logs; nil logs nothing.
	Logger Logger
	// Lease reports whether this instance runs the sweep of Run; nil
	// always does.
	Lease func() bool
	// Summary hands the summary of a rule's quiet hours to its channels;
	// SummaryMail mails it, or a rule's collected alerts, to one recipient.
	// One that fails is tried again, the others are not (summary_queue.go).
	// nil sends none.
	Summary     func(ctx context.Context, s *Summary) error
	SummaryMail func(ctx context.Context, s *Summary, addr string) error
	// FleetDone reports whether the fleet task of a window is done (its
	// last device reported, or the task is gone) and when; nil never.
	FleetDone func(ctx context.Context, taskID string) (at time.Time, done bool)
	// Emit hands an event to the integrations; nil for none.
	Emit func(ctx context.Context, ev integrations.Event)
	// RefreshEvery is how long the devices of the windows are kept before
	// they are read again. Zero means 30 seconds.
	RefreshEvery time.Duration
}

// Service holds alerts back for the devices of running maintenance
// windows (Decide) and announces the start and end of each run (Sweep).
// It is safe for concurrent use.
type Service struct {
	o Options

	mu       sync.Mutex
	loadedAt time.Time
	active   []*activeWindow

	sweeping sync.Mutex
}

// activeWindow is a window that runs, is in its grace time or starts
// soon, with its devices.
type activeWindow struct {
	w       *Window
	zone    *time.Location
	all     bool
	devices map[string]bool
}

// New returns a service. It starts nothing.
func New(o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.RefreshEvery <= 0 {
		o.RefreshEvery = 30 * time.Second
	}
	return &Service{o: o}
}

func (s *Service) logError(args ...any) {
	if s.o.Logger != nil {
		s.o.Logger.Error(args...)
	}
}

func (s *Service) audit(ctx context.Context, action, details string) {
	if s.o.Audit != nil {
		s.o.Audit(ctx, action, details)
	}
}

// ServerZone is the server's time zone: Options.Zone where a test sets
// one, else SERVER_TIMEZONE (package serverzone).
func (s *Service) ServerZone(ctx context.Context) *time.Location {
	if s.o.Zone != nil {
		if z := s.o.Zone(ctx); z != nil {
			return z
		}
	}
	return serverzone.Location()
}

// ZoneOf is the zone a window's times are read in: its own, else the
// server's.
func (s *Service) ZoneOf(ctx context.Context, w *Window) *time.Location {
	if w.TimeZone != "" {
		if z, err := time.LoadLocation(w.TimeZone); err == nil {
			return z
		}
	}
	return s.ServerZone(ctx)
}

// Devices are the devices of a window's scope now; all is true for a
// window of the whole server. Fleet-task windows already store resolved
// device IDs in Scope, so they do not re-resolve through the 500-token API.
func (s *Service) Devices(ctx context.Context, w *Window) (all bool, devices []string, err error) {
	if w.WholeServer() {
		return true, nil, nil
	}
	if w.Source == SourceFleetTask {
		return false, SplitScope(w.Scope), nil
	}
	if s.o.Resolve == nil {
		return false, nil, fmt.Errorf("no device resolver")
	}
	devices, err = s.o.Resolve(ctx, w.Scope)
	return false, devices, err
}

// Resolve names the devices of a scope that is not "all", as a window's
// scope is resolved: for the Wazuh alert rules, which pick their devices
// the same way.
func (s *Service) Resolve(ctx context.Context, scope string) ([]string, error) {
	if s.o.Resolve == nil {
		return nil, fmt.Errorf("no device resolver")
	}
	return s.o.Resolve(ctx, scope)
}

// Invalidate drops what the service knows of the windows; the next
// decision reads them again. The routes call it after every change.
func (s *Service) Invalidate() {
	s.mu.Lock()
	s.loadedAt = time.Time{}
	s.mu.Unlock()
}

// HoldRun is the run of a window that holds a device at t: t is in the
// run or in the grace time after it. ok is false when there is none.
func HoldRun(w *Window, zone *time.Location, t time.Time) (Run, bool) {
	grace := w.Grace()
	for _, r := range w.runs(zone, t.Add(-grace), t.Add(time.Minute)) {
		if !t.Before(r.Start) && t.Before(r.End.Add(grace)) {
			return r, true
		}
	}
	return Run{}, false
}

// RunningAt is the run of a window at t, without the grace time.
func RunningAt(w *Window, zone *time.Location, t time.Time) (Run, bool) {
	for _, r := range w.runs(zone, t, t.Add(time.Minute)) {
		if r.Contains(t) {
			return r, true
		}
	}
	return Run{}, false
}

// NextRun is the run of a window that runs at t or comes next, with its
// end or extension applied.
func NextRun(w *Window, zone *time.Location, t time.Time) (Run, bool) {
	if runs := w.runs(zone, t, t.AddDate(0, 0, 400)); len(runs) > 0 {
		return runs[0], true
	}
	return Run{}, false
}

// refresh reads the windows again when what it knows is older than
// RefreshEvery: the ones that hold devices now or start within two
// minutes, each with its devices.
func (s *Service) refresh(ctx context.Context, now time.Time) []*activeWindow {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.loadedAt.IsZero() && now.Sub(s.loadedAt) < s.o.RefreshEvery && now.After(s.loadedAt) {
		return s.active
	}
	windows, err := ListWindows(ctx, s.o.DB)
	if err != nil {
		s.logError("Maintenance windows not read:", err)
		return s.active
	}
	var active []*activeWindow
	for _, w := range windows {
		zone := s.ZoneOf(ctx, w)
		soon := now.Add(2*time.Minute + s.o.RefreshEvery)
		_, holds := HoldRun(w, zone, now)
		if !holds {
			if r, ok := NextRun(w, zone, now); !ok || r.Start.After(soon) {
				continue
			}
		}
		all, devices, err := s.Devices(ctx, w)
		if err != nil {
			s.logError("Devices of maintenance window "+w.Name+" not read:", err)
			continue
		}
		set := make(map[string]bool, len(devices))
		for _, d := range devices {
			set[d] = true
		}
		active = append(active, &activeWindow{w: w, zone: zone, all: all, devices: set})
	}
	s.active, s.loadedAt = active, now
	return active
}

// HoldFor is the window that holds the alerts of a device at t, nil for
// none. Of several, the one created first holds.
func (s *Service) HoldFor(ctx context.Context, deviceID string, t time.Time) *Window {
	if deviceID == "" {
		return nil
	}
	var holder *Window
	for _, a := range s.refresh(ctx, t) {
		if !a.all && !a.devices[deviceID] {
			continue
		}
		if _, ok := HoldRun(a.w, a.zone, t); ok && (holder == nil || a.w.CreatedMS < holder.CreatedMS) {
			holder = a.w
		}
	}
	return holder
}

// Decide is the alerts.Gate: a paused rule, or one muted for the device,
// writes nothing; an alert for a device that a window holds is written as
// held by it; one in its rule's quiet hours is written to go out in the
// summary.
func (s *Service) Decide(ctx context.Context, due alerts.Due) alerts.Decision {
	at := due.At
	if at.IsZero() {
		at = s.o.Now()
	}
	if s.snoozed(ctx, due.RuleID, due.DeviceID, at) {
		return alerts.Decision{Drop: true}
	}
	if w := s.HoldFor(ctx, due.DeviceID, at); w != nil {
		return alerts.Decision{Hold: &alerts.Hold{WindowID: w.ID, WindowName: w.Name}}
	}
	if rule, err := strconv.ParseInt(due.RuleID, 10, 64); err == nil && s.quietFor(ctx, rule, due.Severity, at) {
		return alerts.Decision{Quiet: true}
	}
	return alerts.Decision{}
}

// Run is the console's "maintenance" job: a Sweep every interval until
// ctx ends, on the instance that holds the lease.
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if s.o.Lease != nil && !s.o.Lease() {
				continue
			}
			s.Sweep(ctx)
		}
	}
}

// Sweep turns paused rules back on whose time came, and announces the runs
// that started and ended since the last sweep: an audit entry each. Every announcement is claimed in the database
// first, so two instances that sweep at once announce it once.
func (s *Service) Sweep(ctx context.Context) {
	if !s.sweeping.TryLock() {
		return
	}
	defer s.sweeping.Unlock()
	now := s.o.Now()
	s.resumeSnoozes(ctx, now)
	s.sendSummaries(ctx, now)
	s.sendCollected(ctx, now)
	if err := s.deliverSummaries(ctx, now); err != nil {
		s.logError("Summaries not delivered:", err)
	}
	s.closeFleetWindows(ctx, now)
	windows, err := ListWindows(ctx, s.o.DB)
	if err != nil {
		s.logError("Maintenance windows not read:", err)
		return
	}
	for _, w := range windows {
		zone := s.ZoneOf(ctx, w)
		for _, r := range w.runs(zone, now.Add(-2*24*time.Hour), now.Add(time.Second)) {
			if r.Start.After(now) {
				continue
			}
			s.announce(ctx, w, r, now)
		}
	}
}

// announce writes the start of a run once, and its end once it is over.
// A run that ended before it was ever seen (the console was down) is
// recorded without a start entry.
func (s *Service) announce(ctx context.Context, w *Window, r Run, now time.Time) {
	db := s.o.DB
	startMS, endMS := r.Start.UnixMilli(), r.End.UnixMilli()
	// Every minute, for every run of the last two days: the recorded run is
	// read first, and only what changed is written, so the console's one
	// write connection is left alone when nothing did.
	var seenEndMS, endedMS int64
	err := db.QueryRow(ctx, `SELECT end_ms, ended_ms FROM maintenance_occurrences WHERE window_id = ? AND start_ms = ?`,
		w.ID, startMS).Scan(&seenEndMS, &endedMS)
	seen := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.logError("Maintenance window run not read:", err)
		return
	}
	if seen && endedMS != 0 {
		return // announced to the end
	}
	recorded := false
	if !seen {
		res, err := db.Exec(ctx, `INSERT INTO maintenance_occurrences (window_id, start_ms, end_ms, started_ms)
			VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`, w.ID, startMS, endMS, now.UnixMilli())
		if err != nil {
			s.logError("Maintenance window run not recorded:", err)
			return
		}
		n, _ := res.RowsAffected()
		recorded = n == 1
		seenEndMS = -1 // another instance recorded it just now: its end may differ
		if recorded {
			seenEndMS = endMS
		}
	}
	if recorded && r.End.After(now) {
		until := "until " + r.End.UTC().Format(time.RFC3339)
		if w.open() {
			until = "until its fleet task is done"
		}
		s.audit(ctx, "maintenance_window_started", "Window "+w.ID+": "+w.Name+", "+until)
		s.started(ctx, w, r)
	}
	if r.End.After(now) {
		// the end may have moved (ended early, extended)
		if seenEndMS != endMS {
			_, _ = db.Exec(ctx, `UPDATE maintenance_occurrences SET end_ms = ? WHERE window_id = ? AND start_ms = ? AND ended_ms = 0`,
				endMS, w.ID, startMS)
		}
		return
	}
	res, err := db.Exec(ctx, `UPDATE maintenance_occurrences SET ended_ms = ?, end_ms = ? WHERE window_id = ? AND start_ms = ? AND ended_ms = 0`,
		now.UnixMilli(), endMS, w.ID, startMS)
	if err != nil {
		s.logError("Maintenance window end not recorded:", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 1 {
		held := s.heldIn(ctx, w.ID, startMS, now.UnixMilli())
		s.audit(ctx, "maintenance_window_ended", "Window "+w.ID+": "+w.Name+", held "+strconv.Itoa(held)+" alerts")
		s.ended(ctx, w, r, held)
	}
}

// heldIn counts the alerts a window held from one time to another.
func (s *Service) heldIn(ctx context.Context, windowID string, fromMS, toMS int64) int {
	var n int
	_ = s.o.DB.QueryRow(ctx, `SELECT COUNT(*) FROM maintenance_alert_marks WHERE kind = 'window' AND window_id = ?
		AND created_ms >= ? AND created_ms <= ?`, windowID, fromMS, toMS).Scan(&n)
	return n
}

// started and ended tell the integrations: maintenance.started and
// maintenance.ended.
func (s *Service) started(ctx context.Context, w *Window, r Run) {
	s.emit(ctx, integrations.MaintenanceStarted, w, r, map[string]any{})
}

func (s *Service) ended(ctx context.Context, w *Window, r Run, held int) {
	s.emit(ctx, integrations.MaintenanceEnded, w, r, map[string]any{"held_alerts": held})
}

func (s *Service) emit(ctx context.Context, ty integrations.Type, w *Window, r Run, data map[string]any) {
	if s.o.Emit == nil {
		return
	}
	data["window_id"], data["window_name"], data["note"] = w.ID, w.Name, w.Note
	data["scope"], data["schedule"] = SplitScope(w.Scope), w.Schedule
	data["start"], data["end"] = r.Start.UTC().Format(time.RFC3339), r.End.UTC().Format(time.RFC3339)
	if w.open() {
		// the window of a fleet task ends when the task is done: not known yet
		data["end"] = nil
	}
	data["grace_minutes"] = w.GraceMin
	if w.FleetTaskID != "" {
		data["fleet_task_id"] = w.FleetTaskID
	}
	s.o.Emit(ctx, integrations.Event{Type: ty, Subject: w.Name, Link: integrations.MaintenanceLink(),
		Key: string(ty) + ":" + w.ID + ":" + strconv.FormatInt(r.Start.UnixMilli(), 10), Data: data})
}

// closeFleetWindows ends the open window of each fleet task whose last
// device reported, at the time it reported; the grace time follows.
func (s *Service) closeFleetWindows(ctx context.Context, now time.Time) {
	if s.o.FleetDone == nil {
		return
	}
	windows, err := ListWindows(ctx, s.o.DB)
	if err != nil {
		return
	}
	for _, w := range windows {
		if w.Source != SourceFleetTask || w.Schedule != Once || w.EndMS != 0 || int64(w.StartMS) > now.UnixMilli() {
			continue
		}
		at, done := s.o.FleetDone(ctx, w.FleetTaskID)
		if limit := time.UnixMilli(int64(w.StartMS)).Add(openTaskLimit); !done && now.After(limit) {
			at, done = limit, true
		}
		if !done {
			continue
		}
		end := at.UnixMilli()
		if end <= int64(w.StartMS) {
			end = int64(w.StartMS + 1)
		}
		res, err := s.o.DB.Exec(ctx, `UPDATE maintenance_windows SET end_ms = ?, updated_ms = ? WHERE id = ? AND end_ms = 0`, end, now.UnixMilli(), w.ID)
		if err != nil {
			continue
		}
		if n, _ := res.RowsAffected(); n == 1 {
			s.Invalidate()
		}
	}
}
