package reports

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/brandmail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jobs"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/lifecycle"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mail"
	engine "github.com/neodeskapp/neodesk/neodesk-server/console/reports"
	fieldroutes "github.com/neodeskapp/neodesk/neodesk-server/console/routes/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/accountmail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/securitymail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/exportfile"
)

// The job: every minute it sends the reports whose schedule is due, as the
// scheduled backup runs. In a cluster the instance that holds the lease
// looks, and whichever instance looks, a slot is sent once (claimSlot).

// runSchedules is the job, until ctx ends.
func (h *handlers) runSchedules(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if !h.d.Held(kit.LeaseReportSchedules) {
			continue
		}
		ran, err := h.runDue(ctx)
		if ctx.Err() != nil {
			return
		}
		if ran > 0 || err != nil {
			jobs.Ran(ctx, err)
		}
		if err != nil {
			h.log.Error("Scheduled report failed:", err.Error())
		}
	}
}

// RunDue sends the reports whose schedule is due at now on a clock in loc
// (nil: the server's time zone),
// and returns how many schedules ran and the first failure. It is what the
// job does every minute.
func RunDue(ctx context.Context, d *kit.Deps, now time.Time, loc *time.Location) (int, error) {
	h := newHandlers(d)
	h.now, h.loc = func() time.Time { return now }, loc
	return h.runDue(ctx)
}

// runDue runs every schedule that is on and has a slot due: the latest
// slot since its timing was set that it has not run yet. A schedule that
// missed several slots runs once.
func (h *handlers) runDue(ctx context.Context) (ran int, first error) {
	list, err := allSchedules(ctx, h.db)
	if err != nil {
		return 0, err
	}
	keep := func(err error) {
		if err != nil && first == nil {
			first = err
		}
	}
	now := h.now()
	for _, s := range list {
		if !s.Enabled || !s.timing().Valid() {
			continue
		}
		since, _ := store.ParseTime(s.ChangedAt)
		last, err := lastRunSlot(ctx, h.db, s.ReportID)
		if err != nil {
			keep(err)
			continue
		}
		slot, due := s.timing().Due(now, since, last, h.location())
		if !due {
			continue
		}
		mine, err := claimSlot(ctx, h.db, s.ReportID, slot)
		if err != nil || !mine {
			keep(err)
			continue
		}
		ran++
		_, err = h.runSchedule(ctx, s.ReportID, s.Schedule, slot, true, func(action, details string) error {
			return h.d.Audit.Write(ctx, 0, action, details, "")
		})
		keep(err)
	}
	return ran, first
}

// stopError is why a schedule cannot run for its owner any more.
type stopError struct {
	reason, text string
}

func (e *stopError) Error() string { return e.text }

// errReportGone is the error of a schedule whose saved report was deleted.
var errReportGone = errors.New("the saved report no longer exists")

// runSchedule sends the report of a slot, notes how it went in the
// schedule's status and writes the audit entry (sent or failed). A
// scheduled run whose owner may no longer read reports turns the schedule
// off. It returns how many recipients got the mail, and why the others did
// not.
func (h *handlers) runSchedule(ctx context.Context, id int64, s Schedule, slot time.Time, scheduled bool, audit func(action, details string) error) (int, error) {
	from, to := s.timing().Period(slot, h.location())
	title := "#" + strconv.FormatInt(id, 10) // formatscan:ok an ID, never grouped
	sent, err := h.sendReport(ctx, id, s, from, to, &title)
	if errors.Is(err, errReportGone) {
		return 0, errors.Join(err, forgetSchedule(ctx, h.db, id))
	}
	st, statusErr := loadStatus(ctx, h.db, id)
	if statusErr != nil {
		return sent, errors.Join(err, statusErr)
	}
	attempt, fromText, toText := httpx.ISOTime(h.now()), httpx.ISOTime(from), httpx.ISOTime(to)
	st.LastAttemptAt, st.LastFrom, st.LastTo, st.LastSent, st.LastError = &attempt, &fromText, &toText, sent, nil
	if sent > 0 {
		st.LastSuccessAt = &attempt
	}
	name := fmt.Sprintf("%q (saved report %d)", title, id)
	var auditErr error
	var stop *stopError
	switch {
	case errors.As(err, &stop) && scheduled:
		s.Enabled = false
		st.Stopped = stop.reason
		text := err.Error()
		st.LastError = &text
		if storeErr := storeSchedule(ctx, h.db, id, s); storeErr != nil {
			err = errors.Join(err, storeErr)
		}
		auditErr = audit("report_schedule_stopped", "Schedule of report "+name+" stopped: "+text)
	case err != nil:
		text := err.Error()
		st.LastError = &text
		auditErr = audit("report_schedule_failed", "Scheduled report "+name+" was not sent to everyone: "+text)
	default:
		auditErr = audit("report_schedule_sent", fmt.Sprintf("Scheduled report %s sent to %d recipients", name, sent))
	}
	return sent, errors.Join(err, storeStatus(ctx, h.db, id, st), auditErr)
}

// ownerOf is the account a schedule runs as. A stopError says why it can
// not: the account is gone, disabled or past its end date, or it may no
// longer read reports (audit.view at the level the Reports section asks).
func (h *handlers) ownerOf(ctx context.Context, s Schedule) (*session.User, error) {
	account, err := h.d.Authn.UserByID(ctx, s.OwnerID)
	if err != nil {
		return nil, err
	}
	if account == nil {
		return nil, &stopError{"owner_missing", "the account that set up the schedule (" + s.Owner + ") no longer exists"}
	}
	gone, err := lifecycle.Expired(ctx, h.db, s.OwnerID, h.now())
	if err != nil {
		return nil, err
	}
	if account.Disabled.True() || gone {
		return nil, &stopError{"owner_disabled", "the account that set up the schedule (" + account.Username + ") is disabled"}
	}
	role := account.Role.String
	c := h.d.Access.Load(ctx, access.Session{UserID: s.OwnerID, HasUser: true, Role: role})
	c.Section = "reports"
	if !c.HasPermission("audit.view") {
		return nil, &stopError{"owner_no_access", "the account that set up the schedule (" + account.Username + ") may no longer read reports"}
	}
	return &session.User{ID: s.OwnerID, Username: account.Username, Role: role, PreferredLanguage: account.PreferredLanguage.String}, nil
}

// mainSections are the lists a report's CSV holds, the first that has
// rows: the report's main table, as the Reports page downloads it.
var mainSections = []string{"top_applications", "targets", "banned_devices", "recent_alerts", "devices"}

// csvOf is the CSV of a report: its main table, else its one row of
// values; "" for a report without either.
func (h *handlers) csvOf(report *engine.Report) string {
	section := jsbind.Undefined
	for _, key := range mainSections {
		if list, ok := report.Data.Get(key).([]any); ok && len(list) > 0 {
			section = jsbind.String(key)
			break
		}
	}
	return h.engine.ToCSV(report.CSVRows(section))
}

// fileNamePart is what a report type gives a file name.
var fileNamePart = regexp.MustCompile(`[^a-z0-9-]+`)

// reportFileName is the start of the file name of a report's CSV: its
// type and "report" ("devices-report", "data-guard-report").
func reportFileName(typ string) string {
	return fileNamePart.ReplaceAllString(strings.ReplaceAll(strings.ToLower(typ), "_", "-"), "") + "-report"
}

// sendReport makes the saved report id for the period as the schedule's
// owner sees it and mails it to the recipients, each in their language.
// It returns how many got it; the error lists who did not and why.
func (h *handlers) sendReport(ctx context.Context, id int64, s Schedule, from, to time.Time, title *string) (int, error) {
	row, err := savedReportByID(ctx, h.db, jsbind.Number(float64(id)))
	if err != nil {
		return 0, err
	}
	if row == nil {
		return 0, errReportGone
	}
	if text := row.Str("title"); text != "" {
		*title = text
	}
	owner, err := h.ownerOf(ctx, s)
	if err != nil {
		return 0, err
	}
	scope, err := h.scope(ctx, owner)
	if err != nil {
		return 0, err
	}
	if !scope.Unlimited() && row.Str("created_by") != owner.Username {
		// an account limited to some devices reads the reports it saved
		return 0, &stopError{"owner_no_access", "the account that set up the schedule (" + owner.Username + ") may no longer read this report"}
	}
	if !h.d.Mail.Ready(ctx) {
		return 0, mail.ErrNoSMTP
	}
	typ := row.Str("report_type")
	filters := engine.Filters{
		From: jsbind.String(httpx.ISOTime(from)),
		To:   jsbind.String(httpx.ISOTime(to.Add(-time.Millisecond))),
	}
	if len(s.Fields) > 0 || s.GroupBy != "" {
		// the fields the owner sees now: one it lost is left out
		filters.Fields, err = h.pickFields(ctx, fieldroutes.ViewerOfUser(ctx, h.d, owner), typ, s.Fields, s.GroupBy, false)
		if err != nil {
			return 0, fmt.Errorf("the report could not be made: %w", err)
		}
	}
	report, err := h.reportFor(ctx, owner, jsbind.String(typ), filters)
	if err != nil {
		return 0, fmt.Errorf("the report could not be made: %w", err)
	}
	var files []mail.Attachment
	if csv := h.csvOf(report); csv != "" {
		name := exportfile.PeriodName(reportFileName(typ), "csv", from, to.Add(-time.Second), h.location())
		files = []mail.Attachment{{Filename: name, ContentType: "text/csv", Data: []byte(csv)}}
	}

	base := accountmail.Base(h.d, "")
	sent, seen := 0, map[string]bool{}
	var failed []string
	for _, recipient := range s.Recipients {
		reader, err := h.readerOf(ctx, recipient)
		if err != nil {
			failed = append(failed, err.Error())
			continue
		}
		if key := strings.ToLower(reader.address); seen[key] {
			continue
		} else {
			seen[key] = true
		}
		// The period's days are the server's; the reader's Formats and Clock write them
		r := brandmail.Reader{Zone: h.location(), Formats: reader.formats, Clock: reader.clock}
		m := ScheduledReportMail(reader.t, reader.lang, r, base, *title, owner.Username, id, from, to, len(files) > 0)
		if err := h.d.Mail.SendWithFiles(ctx, reader.address, m, files); err != nil {
			failed = append(failed, reader.address+": "+err.Error())
			continue
		}
		sent++
	}
	if len(failed) > 0 {
		return sent, errors.New(strings.Join(failed, "; "))
	}
	if sent == 0 {
		return 0, errors.New("the schedule has no recipients")
	}
	return sent, nil
}

// reader is a recipient as a mail is written for it.
type reader struct {
	address string
	t       brandmail.Translate
	lang    string
	// formats and clock are the account's ("" for a plain address no
	// account has)
	formats, clock string
}

// readerOf is the address and the language of a recipient: an account's
// own, or for a plain address those of the account that has it, else the
// console's default language. An account that is gone, disabled or has no
// address gets nothing, and the error says so.
func (h *handlers) readerOf(ctx context.Context, recipient Recipient) (reader, error) {
	if recipient.User == "" {
		address := strings.TrimSpace(recipient.Email)
		known := h.d.Mail.ReaderOf(ctx, address)
		t, lang := h.d.Mail.Translator(known.Lang)
		return reader{address: address, t: t, lang: lang, formats: known.Formats, clock: known.Clock}, nil
	}
	var id int64
	var email sql.NullString
	var disabled store.Bool
	err := h.db.QueryRow(ctx, `SELECT id, email, disabled FROM users WHERE username = ?`, recipient.User).Scan(&id, &email, &disabled)
	if errors.Is(err, sql.ErrNoRows) {
		return reader{}, errors.New(recipient.User + ": the account no longer exists")
	}
	if err != nil {
		return reader{}, err
	}
	if disabled.True() {
		return reader{}, errors.New(recipient.User + ": the account is disabled")
	}
	address := strings.TrimSpace(email.String)
	if address == "" {
		return reader{}, errors.New(recipient.User + ": the account has no email address")
	}
	t, lang, mr := securitymail.ReaderOf(ctx, h.d, id)
	return reader{address: address, t: t, lang: lang, formats: mr.Formats, clock: mr.Clock}, nil
}

// ScheduledReportMail is the mail a schedule sends: the saved report title
// for the period from up to to, which are read on a clock in r.Zone and
// written in r's Formats, with a link back to the report when the console has a public address. owner is
// the account whose schedule it is; attached says the mail carries the
// report as a file (a report without rows has none).
func ScheduledReportMail(t brandmail.Translate, lang string, r brandmail.Reader, base, title, owner string, id int64, from, to time.Time, attached bool) brandmail.Mail {
	loc := r.For(lang).Zone()
	period := brandmail.Date(from, lang, r)
	if last := to.Add(-time.Second); last.In(loc).Format(time.DateOnly) != from.In(loc).Format(time.DateOnly) {
		period = t("mail.report.period_range", map[string]any{"from": period, "to": brandmail.Date(last, lang, r)})
	}
	vars := map[string]any{"title": title, "period": period, "owner": owner, "host": brandmail.HostOf(base)}
	lead := "mail.report.lead"
	if !attached {
		lead = "mail.report.lead_empty"
	}
	m := brandmail.Mail{
		Kind: "scheduled-report", T: t, Lang: lang, Automatic: true, Host: brandmail.HostOf(base),
		Subject: t("mail.report.subject", vars), Preheader: t("mail.report.preheader", vars),
		Heading: t("mail.report.heading", vars), Lead: t(lead, vars),
		Facts: []brandmail.Fact{{Label: t("mail.report.period", vars), Value: period}},
		Why:   t("mail.report.why", vars),
	}
	if base != "" {
		m.Button, m.Link = t("mail.report.button", vars), base+"/reports?saved="+strconv.FormatInt(id, 10) // formatscan:ok an ID in a link
	}
	return m
}
