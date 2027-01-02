package reports

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/reportschedule"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// A schedule mails a saved report to a list of recipients every day, week
// or month. Like the scheduled backup it lives in the settings table as
// JSON, three rows per saved report id:
//
//	report_schedule:<id>         the schedule (Schedule)
//	report_schedule_status:<id>  how its last run went (ScheduleStatus)
//	report_schedule_run:<id>     the slot of its last run, as an ISO time
//
// The last row is what makes a period run once: an instance runs a slot
// only after it moved that row forward to it (claimSlot), and the database
// lets one instance do that.
const (
	scheduleKeyPrefix = "report_schedule:"
	statusKeyPrefix   = "report_schedule_status:"
	runKeyPrefix      = "report_schedule_run:"
)

// Recipient is who gets a scheduled report: a console account, mailed at
// its address in its language, or a plain address.
type Recipient struct {
	User  string `json:"user,omitempty"`
	Email string `json:"email,omitempty"`
}

// Schedule is the schedule of a saved report.
type Schedule struct {
	Enabled   bool   `json:"enabled"`
	Frequency string `json:"frequency"`
	// Weekday is the day of a weekly schedule, 0 (Sunday) to 6; Day the day
	// of a monthly one, 1 to 31 (the last day in a shorter month).
	Weekday int `json:"weekday"`
	Day     int `json:"day"`
	// TimeOfDay is "HH:MM" in the server's time zone.
	TimeOfDay  string      `json:"time_of_day"`
	Recipients []Recipient `json:"recipients"`
	// Format is the file the mail carries: "csv".
	Format string `json:"format"`
	// Fields are the keys of the device field columns and GroupBy the key
	// the devices are grouped by, for a report that lists devices
	// (reports.TakesDeviceFields). A run shows those its owner sees then.
	Fields  []string `json:"fields,omitempty"`
	GroupBy string   `json:"group_by,omitempty"`
	// Owner is the account that saved the schedule. The report is made of
	// what it may see, and the schedule stops when it may no longer read
	// reports.
	Owner   string `json:"owner"`
	OwnerID int64  `json:"owner_id"`
	// ChangedAt is when the timing was set: slots before it never run.
	ChangedAt string `json:"changed_at"`
}

// timing is when the schedule runs.
func (s Schedule) timing() reportschedule.Timing {
	return reportschedule.Timing{Frequency: s.Frequency, Weekday: s.Weekday, Day: s.Day, TimeOfDay: s.TimeOfDay}
}

// ScheduleStatus is how the last run of a schedule went.
type ScheduleStatus struct {
	LastAttemptAt *string `json:"last_attempt_at"`
	LastSuccessAt *string `json:"last_success_at"`
	// LastError is why the last run failed, null after one that went well.
	LastError *string `json:"last_error"`
	// LastFrom and LastTo are the period of the last run.
	LastFrom *string `json:"last_from"`
	LastTo   *string `json:"last_to"`
	// LastSent is how many recipients the last run reached.
	LastSent int `json:"last_sent"`
	// Stopped says why the schedule was turned off by the server: the
	// owner's account is gone ("owner_missing") or disabled
	// ("owner_disabled"), or it may no longer read reports
	// ("owner_no_access"). Empty otherwise.
	Stopped string `json:"stopped"`
}

func settingKey(prefix string, id int64) string { return prefix + strconv.FormatInt(id, 10) }

// loadSchedule reads the schedule of a saved report; nil when it has none.
func loadSchedule(ctx context.Context, db *store.DB, id int64) (*Schedule, error) {
	text, found, err := store.Setting(ctx, db, settingKey(scheduleKeyPrefix, id))
	if err != nil || !found {
		return nil, err
	}
	var s Schedule
	if err := json.Unmarshal([]byte(text), &s); err != nil {
		// a row no schedule can be read from is no schedule
		return nil, nil
	}
	if s.Recipients == nil {
		s.Recipients = []Recipient{}
	}
	return &s, nil
}

func storeSchedule(ctx context.Context, db *store.DB, id int64, s Schedule) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return store.SetSetting(ctx, db, settingKey(scheduleKeyPrefix, id), string(raw))
}

// loadStatus reads how the last run went; the zero status before the
// first.
func loadStatus(ctx context.Context, db *store.DB, id int64) (ScheduleStatus, error) {
	var st ScheduleStatus
	text, found, err := store.Setting(ctx, db, settingKey(statusKeyPrefix, id))
	if err != nil || !found {
		return st, err
	}
	_ = json.Unmarshal([]byte(text), &st)
	return st, nil
}

func storeStatus(ctx context.Context, db *store.DB, id int64, st ScheduleStatus) error {
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return store.SetSetting(ctx, db, settingKey(statusKeyPrefix, id), string(raw))
}

// forgetSchedule removes the schedule of a saved report with its status
// and its last run.
func forgetSchedule(ctx context.Context, db *store.DB, id int64) error {
	_, err := db.Exec(ctx, `DELETE FROM settings WHERE key IN (?, ?, ?)`,
		settingKey(scheduleKeyPrefix, id), settingKey(statusKeyPrefix, id), settingKey(runKeyPrefix, id))
	return err
}

// storedSchedule is a schedule with the id of its saved report.
type storedSchedule struct {
	ReportID int64
	Schedule
}

// allSchedules reads every schedule, by report id.
func allSchedules(ctx context.Context, db *store.DB) ([]storedSchedule, error) {
	rows, err := db.Query(ctx, `SELECT key, value FROM settings WHERE key LIKE ?`, scheduleKeyPrefix+"%")
	if err != nil {
		return nil, fmt.Errorf("list the report schedules: %w", err)
	}
	defer rows.Close()
	var out []storedSchedule
	for rows.Next() {
		var key string
		var value sql.NullString
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		// LIKE reads "_" as any character: only the keys of the prefix count
		rest, ok := strings.CutPrefix(key, scheduleKeyPrefix)
		if !ok {
			continue
		}
		id, err := strconv.ParseInt(rest, 10, 64)
		if err != nil {
			continue
		}
		var s Schedule
		if json.Unmarshal([]byte(value.String), &s) != nil {
			continue
		}
		if s.Recipients == nil {
			s.Recipients = []Recipient{}
		}
		out = append(out, storedSchedule{ReportID: id, Schedule: s})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ReportID < out[j].ReportID })
	return out, rows.Err()
}

// lastRunSlot is the slot of the schedule's last run; the zero time before
// the first.
func lastRunSlot(ctx context.Context, db *store.DB, id int64) (time.Time, error) {
	text, found, err := store.Setting(ctx, db, settingKey(runKeyPrefix, id))
	if err != nil || !found {
		return time.Time{}, err
	}
	t, _ := store.ParseTime(text)
	return t, nil
}

// claimSlot takes the run of a slot for this instance: it moves the row of
// the schedule's last run forward to the slot and reports whether it was
// the one that did. Of several instances that find the same slot due, one
// gets true. ISO times in UTC compare as text in the order of time.
func claimSlot(ctx context.Context, db *store.DB, id int64, slot time.Time) (bool, error) {
	key, value := settingKey(runKeyPrefix, id), httpx.ISOTime(slot)
	moved, err := db.Exec(ctx, db.Pick(
		`UPDATE settings SET value = ?, updated_at = datetime('now') WHERE key = ? AND value < ?`,
		`UPDATE settings SET value = ?, updated_at = NOW() WHERE key = ? AND value < ?`), value, key, value)
	if err != nil {
		return false, err
	}
	if n, err := moved.RowsAffected(); err != nil || n > 0 {
		return n > 0, err
	}
	// no row yet, or one at this slot or later: only the first can be made
	made, err := db.Exec(ctx, db.Pick(
		`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, datetime('now')) ON CONFLICT(key) DO NOTHING`,
		`INSERT INTO settings (key, value, updated_at) VALUES (?, ?, NOW()) ON CONFLICT(key) DO NOTHING`), key, value)
	if err != nil {
		return false, err
	}
	n, err := made.RowsAffected()
	return n > 0, err
}
