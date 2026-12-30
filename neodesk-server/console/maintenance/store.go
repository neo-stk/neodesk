package maintenance

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// Window is a row of maintenance_windows.
type Window struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Note string `json:"note"`
	// Scope is the devices the window holds alerts for, as a fleet task
	// names its targets (device ids, group names, org:, group:, tag:),
	// plus site:<id>; "all" is every device of the server.
	Scope       string          `json:"scope"`
	Schedule    string          `json:"schedule"`
	StartMS     httpx.MilliTime `json:"starts_at"`
	EndMS       httpx.MilliTime `json:"ends_at"`
	Days        []string        `json:"days"`
	StartTime   string          `json:"start_time"`
	DurationMin int             `json:"duration_minutes"`
	Cron        string          `json:"cron"`
	// TimeZone is the window's own zone, "" for the server's.
	TimeZone    string `json:"time_zone"`
	GraceMin    int    `json:"grace_minutes"`
	Source      string `json:"source"`
	FleetTaskID string `json:"fleet_task_id"`
	// CutFromMS and CutToMS end the run that started at CutFromMS at
	// CutToMS instead: earlier when it was ended, later when extended.
	CutFromMS   int64           `json:"-"`
	CutToMS     int64           `json:"-"`
	CreatedBy   string          `json:"created_by"`
	CreatedByID int64           `json:"-"`
	CreatedMS   httpx.MilliTime `json:"created_at"`
	UpdatedMS   httpx.MilliTime `json:"updated_at"`
}

// The sources of a window.
const (
	SourceManual    = ""
	SourceDevices   = "devices"
	SourceFleetTask = "fleet_task"
)

// ScopeAll is the scope of a window for every device of the server.
const ScopeAll = "all"

// WholeServer reports whether the window is for every device.
func (w *Window) WholeServer() bool { return strings.EqualFold(strings.TrimSpace(w.Scope), ScopeAll) }

// ScheduleIn is the window's schedule with the zone its times are read in.
func (w *Window) ScheduleIn(zone *time.Location) Schedule {
	return Schedule{Kind: w.Schedule, StartMS: int64(w.StartMS), EndMS: int64(w.EndMS), Days: w.Days,
		StartTime: w.StartTime, DurationMin: w.DurationMin, Cron: w.Cron, Zone: zone}
}

// Grace is the window's grace time.
func (w *Window) Grace() time.Duration {
	return time.Duration(w.GraceMin) * time.Minute
}

// open reports whether the window has no end yet: the window of a fleet
// task that runs until the task is done.
func (w *Window) open() bool { return w.Schedule == Once && w.EndMS == 0 }

// cut applies the end or extension of a run to it; ok is false for a run
// that was ended before it began.
func (w *Window) cut(r Run) (Run, bool) {
	if w.CutFromMS != 0 && r.Start.UnixMilli() == w.CutFromMS {
		r.End = time.UnixMilli(w.CutToMS)
		if !r.End.After(r.Start) {
			return r, false
		}
	}
	return r, true
}

// runs are the window's runs that overlap from..to, each with its end or
// extension applied. A run extended past its own end is found also when
// that end lies before from.
func (w *Window) runs(zone *time.Location, from, to time.Time) []Run {
	look := from
	if w.CutFromMS != 0 && w.CutToMS > from.UnixMilli() {
		if start := time.UnixMilli(w.CutFromMS).Add(-time.Millisecond); start.Before(look) {
			look = start
		}
	}
	var out []Run
	for _, r := range w.ScheduleIn(zone).Runs(look, to) {
		if r, ok := w.cut(r); ok && r.End.After(from) {
			out = append(out, r)
		}
	}
	return out
}

const windowColumns = `id, name, note, scope, schedule, start_ms, end_ms, days, start_time, duration_min, cron,
	time_zone, grace_min, source, fleet_task_id, cut_from_ms, cut_to_ms, created_by, created_by_id, created_ms, updated_ms`

func scanWindow(row interface{ Scan(...any) error }) (*Window, error) {
	var w Window
	var days string
	if err := row.Scan(&w.ID, &w.Name, &w.Note, &w.Scope, &w.Schedule, &w.StartMS, &w.EndMS, &days, &w.StartTime,
		&w.DurationMin, &w.Cron, &w.TimeZone, &w.GraceMin, &w.Source, &w.FleetTaskID, &w.CutFromMS, &w.CutToMS,
		&w.CreatedBy, &w.CreatedByID, &w.CreatedMS, &w.UpdatedMS); err != nil {
		return nil, err
	}
	w.Days = []string{}
	if days != "" {
		w.Days = strings.Split(days, ",")
	}
	return &w, nil
}

// ListWindows returns every window, the newest first.
func ListWindows(ctx context.Context, q store.Querier) ([]*Window, error) {
	rows, err := q.Query(ctx, `SELECT `+windowColumns+` FROM maintenance_windows ORDER BY created_ms DESC, id`)
	if err != nil {
		return nil, fmt.Errorf("read the maintenance windows: %w", err)
	}
	defer rows.Close()
	out := []*Window{}
	for rows.Next() {
		w, err := scanWindow(rows)
		if err != nil {
			return nil, fmt.Errorf("read a maintenance window: %w", err)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// GetWindow returns the window with the id, nil when there is none.
func GetWindow(ctx context.Context, q store.Querier, id string) (*Window, error) {
	w, err := scanWindow(q.QueryRow(ctx, `SELECT `+windowColumns+` FROM maintenance_windows WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read maintenance window %s: %w", id, err)
	}
	return w, nil
}

// NewID makes a window id.
func NewID(prefix string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

// InsertWindow writes a new window; it fills the id when it is empty.
func InsertWindow(ctx context.Context, q store.Querier, w *Window) error {
	if w.ID == "" {
		w.ID = NewID("mw_")
	}
	_, err := q.Exec(ctx, `INSERT INTO maintenance_windows (`+windowColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		w.ID, w.Name, w.Note, w.Scope, w.Schedule, w.StartMS, w.EndMS, strings.Join(w.Days, ","), w.StartTime,
		w.DurationMin, w.Cron, w.TimeZone, w.GraceMin, w.Source, w.FleetTaskID, w.CutFromMS, w.CutToMS,
		w.CreatedBy, w.CreatedByID, w.CreatedMS, w.UpdatedMS)
	if err != nil {
		return fmt.Errorf("write the maintenance window: %w", err)
	}
	return nil
}

// UpdateWindow writes every field of a window but its id and creator.
func UpdateWindow(ctx context.Context, q store.Querier, w *Window) error {
	_, err := q.Exec(ctx, `UPDATE maintenance_windows SET name = ?, note = ?, scope = ?, schedule = ?, start_ms = ?,
		end_ms = ?, days = ?, start_time = ?, duration_min = ?, cron = ?, time_zone = ?, grace_min = ?, source = ?,
		fleet_task_id = ?, cut_from_ms = ?, cut_to_ms = ?, updated_ms = ? WHERE id = ?`,
		w.Name, w.Note, w.Scope, w.Schedule, w.StartMS, w.EndMS, strings.Join(w.Days, ","), w.StartTime,
		w.DurationMin, w.Cron, w.TimeZone, w.GraceMin, w.Source, w.FleetTaskID, w.CutFromMS, w.CutToMS,
		w.UpdatedMS, w.ID)
	if err != nil {
		return fmt.Errorf("change maintenance window %s: %w", w.ID, err)
	}
	return nil
}

// DeleteWindow removes a window and the record of its runs. The alerts it
// held stay, with its name.
func DeleteWindow(ctx context.Context, db *store.DB, id string) error {
	return db.InTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM maintenance_occurrences WHERE window_id = ?`, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM maintenance_windows WHERE id = ?`, id)
		return err
	})
}

// HeldCounts are the number of alerts each window held, by window id.
func HeldCounts(ctx context.Context, q store.Querier) (map[string]int, error) {
	rows, err := q.Query(ctx, `SELECT window_id, COUNT(*) FROM maintenance_alert_marks WHERE kind = 'window' GROUP BY window_id`)
	if err != nil {
		return nil, fmt.Errorf("count the held alerts: %w", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

// Mark kinds of maintenance_alert_marks.
const (
	MarkWindow = "window"
	MarkQuiet  = "quiet"
	// MarkMail is an alert whose mail waits for a list of its rule's
	// alerts; its channels and workflows got it.
	MarkMail = "mail"
)
