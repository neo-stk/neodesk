package reports

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/goapi"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/jsbind"
	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
	"github.com/neo-stk/neodesk/neodesk-server/console/reportschedule"
	fieldroutes "github.com/neo-stk/neodesk/neodesk-server/console/routes/devicefields"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/serverzone"
)

// The schedule routes, below /api/reports. Every one needs a session with
// audit.view and the role that saves and deletes reports (requireAdmin),
// and names a saved report the account may read:
//
//	GET    /schedules                  every schedule, for the list
//	GET    /schedule-recipients        the accounts a schedule can mail
//	GET    /saved/{id}/schedule        the schedule, its last run, its next
//	PUT    /saved/{id}/schedule        set it; the account becomes its owner
//	DELETE /saved/{id}/schedule        remove it
//	POST   /saved/{id}/schedule/send   send the report now

// maxRecipients is how many recipients a schedule may have.
const maxRecipients = 50

// formats are the files a scheduled report can go out as. No report has a
// PDF, so it is CSV for all of them.
var formats = []string{"csv"}

// reportID is the id in the path as a row id; ok false for anything that
// names no row.
func reportID(r *http.Request) (int64, bool) {
	n := jsbind.ParseNumber(r.PathValue("id"))
	if n != math.Trunc(n) || n < 1 || n > maxID {
		return 0, false
	}
	return int64(n), true
}

// scheduledReport is the saved report of the path when the account may
// read it. It answers 404 itself and returns nil otherwise.
func (h *handlers) scheduledReport(w http.ResponseWriter, r *http.Request) (int64, *goapi.Object) {
	id, ok := reportID(r)
	if !ok {
		kit.FailText(w, r, http.StatusNotFound, "Saved report not found")
		return 0, nil
	}
	report, scope, err := h.savedReport(r, jsbind.Number(float64(id)))
	if err != nil {
		h.log.Error("schedule error:", err)
		kit.FailText(w, r, http.StatusInternalServerError, "Failed to fetch report")
		return 0, nil
	}
	if report == nil || !readsSaved(r, scope, report.Get("created_by")) {
		kit.FailText(w, r, http.StatusNotFound, "Saved report not found")
		return 0, nil
	}
	return id, report
}

// nextRun is when a schedule runs next: null while it is off. TimeZone
// names the server's zone, in which the time of day is read.
type nextRun struct {
	At       *string `json:"at"`
	TimeZone string  `json:"time_zone"`
}

// scheduleAnswer is what GET and PUT answer.
type scheduleAnswer struct {
	// Schedule is null for a report without one.
	Schedule *Schedule      `json:"schedule"`
	Status   ScheduleStatus `json:"status"`
	Next     nextRun        `json:"next"`
	// MailReady says the console can send mail. Without it no schedule
	// sends anything.
	MailReady bool     `json:"mail_ready"`
	Formats   []string `json:"formats"`
}

// location is the zone a schedule's time of day and its periods are read
// in: loc where a test sets one, else the server's time zone.
func (h *handlers) location() *time.Location {
	if h.loc != nil {
		return h.loc
	}
	return serverzone.Location()
}

// nextOf is when the schedule runs next: a slot that is due now, else the
// first one after now.
func (h *handlers) nextOf(ctx context.Context, id int64, s *Schedule) (nextRun, error) {
	next := nextRun{TimeZone: h.location().String()}
	if s == nil || !s.Enabled || !s.timing().Valid() {
		return next, nil
	}
	last, err := lastRunSlot(ctx, h.db, id)
	if err != nil {
		return next, err
	}
	since, _ := store.ParseTime(s.ChangedAt)
	slot, due := s.timing().Due(h.now(), since, last, h.location())
	if !due {
		slot = s.timing().NextSlot(h.now(), h.location())
	}
	at := httpx.ISOTime(slot)
	next.At = &at
	return next, nil
}

func (h *handlers) answerSchedule(w http.ResponseWriter, r *http.Request, id int64) {
	ctx := r.Context()
	s, err := loadSchedule(ctx, h.db, id)
	var st ScheduleStatus
	if err == nil {
		st, err = loadStatus(ctx, h.db, id)
	}
	var next nextRun
	if err == nil {
		next, err = h.nextOf(ctx, id, s)
	}
	if err != nil {
		h.log.Error("schedule error:", err)
		kit.FailText(w, r, http.StatusInternalServerError, "Failed to read the schedule")
		return
	}
	kit.JSON(w, r, http.StatusOK, scheduleAnswer{Schedule: s, Status: st, Next: next, MailReady: h.d.Mail.Ready(ctx), Formats: formats})
}

// getSchedule answers GET /api/reports/saved/{id}/schedule.
func (h *handlers) getSchedule(w http.ResponseWriter, r *http.Request) {
	if id, report := h.scheduledReport(w, r); report != nil {
		h.answerSchedule(w, r, id)
	}
}

// scheduleBody is the body of PUT. Users and Emails are recipients too,
// for a client that sends lists of names (the command line).
type scheduleBody struct {
	Enabled    *bool       `json:"enabled"`
	Frequency  string      `json:"frequency"`
	Weekday    *int        `json:"weekday"`
	Day        *int        `json:"day"`
	TimeOfDay  string      `json:"time_of_day"`
	Recipients []Recipient `json:"recipients"`
	Users      []string    `json:"users"`
	Emails     []string    `json:"emails"`
	Format     string      `json:"format"`
	Fields     []string    `json:"fields"`
	GroupBy    string      `json:"group_by"`
}

// plainEmail is an address a schedule mails: one address, nothing a mail
// header reads as more.
var plainEmail = regexp.MustCompile(`^[^\s@<>,;:"()\[\]\\]+@[^\s@<>,;:"()\[\]\\]+\.[^\s@<>,;:"()\[\]\\.]+$`)

// scheduleFrom checks the body of a save and returns its schedule,
// without owner and ChangedAt; the error is what the answer says.
func (h *handlers) scheduleFrom(ctx context.Context, body scheduleBody) (Schedule, error) {
	s := Schedule{Enabled: true, Frequency: body.Frequency, Weekday: 1, Day: 1, TimeOfDay: body.TimeOfDay, Format: "csv", Recipients: []Recipient{}}
	if body.Enabled != nil {
		s.Enabled = *body.Enabled
	}
	switch body.Frequency {
	case reportschedule.Daily:
	case reportschedule.Weekly:
		if body.Weekday == nil {
			return s, errors.New("weekday is required for a weekly schedule: 0 (Sunday) to 6")
		}
		s.Weekday = *body.Weekday
	case reportschedule.Monthly:
		if body.Day == nil {
			return s, errors.New("day is required for a monthly schedule: 1 to 31")
		}
		s.Day = *body.Day
	default:
		return s, errors.New("frequency must be daily, weekly or monthly")
	}
	if !s.timing().Valid() {
		switch {
		case s.Weekday < 0 || s.Weekday > 6:
			return s, errors.New("weekday must be 0 (Sunday) to 6")
		case s.Day < 1 || s.Day > 31:
			return s, errors.New("day must be 1 to 31")
		}
		return s, errors.New("time_of_day must be a time like 08:00")
	}
	if body.Format != "" && body.Format != "csv" {
		if body.Format == "pdf" {
			return s, errors.New("This report has no PDF. Use csv")
		}
		return s, errors.New("format must be csv")
	}

	seen := map[string]bool{}
	add := func(rc Recipient) {
		if key := "u:" + rc.User + "\x00e:" + strings.ToLower(rc.Email); !seen[key] {
			seen[key] = true
			s.Recipients = append(s.Recipients, rc)
		}
	}
	list := append([]Recipient(nil), body.Recipients...)
	for _, name := range body.Users {
		list = append(list, Recipient{User: name})
	}
	for _, address := range body.Emails {
		list = append(list, Recipient{Email: address})
	}
	for _, rc := range list {
		user, address := strings.TrimSpace(rc.User), strings.TrimSpace(rc.Email)
		switch {
		case user != "" && address != "":
			return s, errors.New("A recipient is an account or an address, not both")
		case user != "":
			var name string
			err := h.db.QueryRow(ctx, `SELECT username FROM users WHERE username = ?`, user).Scan(&name)
			if errors.Is(err, sql.ErrNoRows) {
				return s, fmt.Errorf("There is no account %q", user)
			}
			if err != nil {
				return s, storeError{err}
			}
			add(Recipient{User: name})
		case address != "":
			if len(address) > 254 || !plainEmail.MatchString(address) {
				return s, fmt.Errorf("%q is not an email address", address)
			}
			add(Recipient{Email: address})
		default:
			return s, errors.New("A recipient needs an account (user) or an address (email)")
		}
	}
	if len(s.Recipients) == 0 {
		return s, errors.New("A schedule needs at least one recipient")
	}
	if len(s.Recipients) > maxRecipients {
		return s, fmt.Errorf("A schedule can have up to %d recipients", maxRecipients)
	}
	return s, nil
}

// storeError is a database error behind a schedule check: the server's
// fault, not the schedule's.
type storeError struct{ error }

// saveSchedule answers PUT /api/reports/saved/{id}/schedule with the body
// {enabled?, frequency, weekday?, day?, time_of_day, recipients, format?,
// fields?, group_by?}. The device fields count for a report that lists
// devices and must be fields the account sees.
// The account that saves becomes the schedule's owner. The timing counts
// from this save when it changed: the first run is the next slot.
func (h *handlers) saveSchedule(w http.ResponseWriter, r *http.Request) {
	id, report := h.scheduledReport(w, r)
	if report == nil {
		return
	}
	ctx := r.Context()
	var body scheduleBody
	if err := kit.Bind(r, &body); err != nil {
		kit.FailText(w, r, http.StatusBadRequest, "The schedule could not be read: "+err.Error())
		return
	}
	s, err := h.scheduleFrom(ctx, body)
	if err != nil && !errors.As(err, new(storeError)) {
		kit.FailText(w, r, http.StatusBadRequest, err.Error())
		return
	}
	var old *Schedule
	if err == nil {
		old, err = loadSchedule(ctx, h.db, id)
	}
	var st ScheduleStatus
	if err == nil {
		st, err = loadStatus(ctx, h.db, id)
	}
	if err != nil {
		h.log.Error("schedule save error:", err)
		kit.FailText(w, r, http.StatusInternalServerError, "Failed to save the schedule")
		return
	}
	fields, err := h.pickFields(ctx, fieldroutes.ViewerOf(h.d, r), report.Str("report_type"), cleanKeys(body.Fields), strings.TrimSpace(body.GroupBy), true)
	if err != nil {
		fieldroutes.Refuse(h.d, w, r, err)
		return
	}
	if fields != nil {
		s.Fields, s.GroupBy = fields.Columns, fields.GroupBy
	}
	user := kit.User(r)
	s.Owner, s.OwnerID = user.Username, user.ID
	s.ChangedAt = httpx.ISOTime(h.now())
	if old != nil && old.ChangedAt != "" && old.Enabled == s.Enabled && old.timing() == s.timing() {
		// a save of the recipients keeps the next run where it was
		s.ChangedAt = old.ChangedAt
	}
	// saved by someone who may: what stopped it is over
	st.Stopped = ""
	if err := errors.Join(storeSchedule(ctx, h.db, id, s), storeStatus(ctx, h.db, id, st)); err != nil {
		h.log.Error("schedule save error:", err)
		kit.FailText(w, r, http.StatusInternalServerError, "Failed to save the schedule")
		return
	}
	state := "on"
	if !s.Enabled {
		state = "off"
	}
	details := fmt.Sprintf("Schedule of report %q (saved report %d) set: %s at %s, %d recipients, %s",
		report.Str("title"), id, s.Frequency, s.TimeOfDay, len(s.Recipients), state)
	h.d.Note(r, h.log, "report_schedule_saved", details)
	h.answerSchedule(w, r, id)
}

// deleteSchedule answers DELETE /api/reports/saved/{id}/schedule.
func (h *handlers) deleteSchedule(w http.ResponseWriter, r *http.Request) {
	id, report := h.scheduledReport(w, r)
	if report == nil {
		return
	}
	ctx := r.Context()
	old, err := loadSchedule(ctx, h.db, id)
	if err == nil && old == nil {
		kit.FailText(w, r, http.StatusNotFound, "This report has no schedule")
		return
	}
	if err == nil {
		err = forgetSchedule(ctx, h.db, id)
	}
	if err != nil {
		h.log.Error("schedule delete error:", err)
		kit.FailText(w, r, http.StatusInternalServerError, "Failed to remove the schedule")
		return
	}
	h.d.Note(r, h.log, "report_schedule_removed", fmt.Sprintf("Schedule of report %q (saved report %d) removed", report.Str("title"), id))
	kit.JSON(w, r, http.StatusOK, deleted{OK: true})
}

// sentNow is the answer of a send: how many recipients got the report and
// the period it covers.
type sentNow struct {
	OK   bool   `json:"ok"`
	Sent int    `json:"sent"`
	From string `json:"from"`
	To   string `json:"to"`
}

// sendSchedule answers POST /api/reports/saved/{id}/schedule/send: the
// report now, for the period a run at this moment covers, whether the
// schedule is on or off. It does not count as the period's run. A failure
// is 400 with the reason, which the schedule's status keeps too.
func (h *handlers) sendSchedule(w http.ResponseWriter, r *http.Request) {
	id, report := h.scheduledReport(w, r)
	if report == nil {
		return
	}
	ctx := r.Context()
	s, err := loadSchedule(ctx, h.db, id)
	if err != nil {
		h.log.Error("schedule send error:", err)
		kit.FailText(w, r, http.StatusInternalServerError, "Failed to read the schedule")
		return
	}
	if s == nil {
		kit.FailText(w, r, http.StatusNotFound, "This report has no schedule")
		return
	}
	if !s.timing().Valid() {
		kit.FailText(w, r, http.StatusBadRequest, "The schedule has no valid timing. Save it again")
		return
	}
	now := h.now()
	sent, err := h.runSchedule(ctx, id, *s, now, false, func(action, details string) error {
		return h.d.LogAction(r, action, details)
	})
	if err != nil {
		h.log.Error("schedule send error:", err)
		kit.FailText(w, r, http.StatusBadRequest, err.Error())
		return
	}
	from, to := s.timing().Period(now, h.location())
	kit.JSON(w, r, http.StatusOK, sentNow{OK: true, Sent: sent, From: httpx.ISOTime(from), To: httpx.ISOTime(to)})
}

// scheduleRow is a schedule in the list.
type scheduleRow struct {
	ReportID   int64   `json:"report_id"`
	Enabled    bool    `json:"enabled"`
	Frequency  string  `json:"frequency"`
	Weekday    int     `json:"weekday"`
	Day        int     `json:"day"`
	TimeOfDay  string  `json:"time_of_day"`
	Recipients int     `json:"recipients"`
	Owner      string  `json:"owner"`
	NextAt     *string `json:"next_at"`
	LastError  *string `json:"last_error"`
	Stopped    string  `json:"stopped"`
}

// listSchedules answers GET /api/reports/schedules: the schedules of the
// saved reports the account may read, by report id.
func (h *handlers) listSchedules(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	reports, scope, err := h.savedReports(r)
	var list []storedSchedule
	if err == nil {
		list, err = allSchedules(ctx, h.db)
	}
	if err != nil {
		h.log.Error("schedules error:", err)
		kit.FailText(w, r, http.StatusInternalServerError, "Failed to read the schedules")
		return
	}
	readable := map[int64]bool{}
	for _, report := range reports {
		if readsSaved(r, scope, report.Get("created_by")) {
			if n, ok := report.Number("id"); ok {
				readable[int64(n)] = true
			}
		}
	}
	out := []scheduleRow{}
	for _, s := range list {
		if !readable[s.ReportID] {
			continue
		}
		st, err := loadStatus(ctx, h.db, s.ReportID)
		var next nextRun
		if err == nil {
			next, err = h.nextOf(ctx, s.ReportID, &s.Schedule)
		}
		if err != nil {
			h.log.Error("schedules error:", err)
			kit.FailText(w, r, http.StatusInternalServerError, "Failed to read the schedules")
			return
		}
		out = append(out, scheduleRow{
			ReportID: s.ReportID, Enabled: s.Enabled, Frequency: s.Frequency, Weekday: s.Weekday, Day: s.Day, TimeOfDay: s.TimeOfDay,
			Recipients: len(s.Recipients), Owner: s.Owner, NextAt: next.At, LastError: st.LastError, Stopped: st.Stopped,
		})
	}
	kit.JSON(w, r, http.StatusOK, out)
}

// recipientAccount is an account a schedule can mail.
type recipientAccount struct {
	Username string `json:"username"`
	// HasEmail says the account has an address; one without gets nothing.
	HasEmail bool `json:"has_email"`
}

// scheduleRecipients answers GET /api/reports/schedule-recipients: the
// accounts that can sign in, by name. It tells whether an account has an
// address, not the address.
func (h *handlers) scheduleRecipients(w http.ResponseWriter, r *http.Request) {
	rows, err := h.db.Query(r.Context(), `SELECT username, email, disabled FROM users ORDER BY username`)
	if err != nil {
		h.log.Error("schedule recipients error:", err)
		kit.FailText(w, r, http.StatusInternalServerError, "Failed to read the accounts")
		return
	}
	defer rows.Close()
	out := []recipientAccount{}
	for rows.Next() {
		var name string
		var email sql.NullString
		var disabled store.Bool
		if err := rows.Scan(&name, &email, &disabled); err != nil {
			h.log.Error("schedule recipients error:", err)
			kit.FailText(w, r, http.StatusInternalServerError, "Failed to read the accounts")
			return
		}
		if !disabled.True() {
			out = append(out, recipientAccount{Username: name, HasEmail: strings.TrimSpace(email.String) != ""})
		}
	}
	if err := rows.Err(); err != nil {
		h.log.Error("schedule recipients error:", err)
		kit.FailText(w, r, http.StatusInternalServerError, "Failed to read the accounts")
		return
	}
	kit.JSON(w, r, http.StatusOK, out)
}
