package reports_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/mail/mailtest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/reportschedule"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/reports"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
)

// scheduleWorld is a console with the real language files, a public
// address and, with smtp, mail settings; its mails land in the outbox.
func scheduleWorld(t *testing.T, db *store.DB, api *routetest.API, smtp bool) (*routetest.World, *mailtest.Outbox) {
	t.Helper()
	lang, err := filepath.Abs(filepath.Join("..", "..", "static", "files", "lang"))
	if err != nil {
		t.Fatal(err)
	}
	o := routetest.Options{DB: db, Env: map[string]string{"PANEL_PUBLIC_URL": "https://desk.example"},
		Config: func(cfg *config.Config) { cfg.LangDir = lang }}
	if api != nil {
		o.API = api
	}
	w := routetest.New(t, o)
	box := &mailtest.Outbox{}
	w.Server.Deps().Mail.UseTransport(box)
	ctx := context.Background()
	if smtp {
		if _, err := w.DB.Exec(ctx, `INSERT INTO settings (key, value) VALUES ('smtp_config', '{"host":"smtp.example.test","port":25,"from":"desk@example.test"}')`); err != nil {
			t.Fatal(err)
		}
	}
	for _, statement := range []string{
		"UPDATE users SET email = 'viewer@example.test', preferred_language = 'de' WHERE username = 'e2e_viewer'",
		"UPDATE users SET email = 'operator@example.test' WHERE username = 'e2e_operator'",
	} {
		if _, err := w.DB.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	return w, box
}

// savedReport saves a report as the role and returns its id.
func savedReport(t *testing.T, a *routetest.Agent, typ, title string) int {
	t.Helper()
	got := a.Do("POST", "/api/reports/save", `{"type":"`+typ+`","title":"`+title+`"}`)
	if got.Status != 201 {
		t.Fatalf("save: %d %s", got.Status, got.Body)
	}
	var saved struct {
		ID int `json:"id"`
	}
	if err := json.Unmarshal([]byte(got.Body), &saved); err != nil || saved.ID == 0 {
		t.Fatalf("saved: %s", got.Body)
	}
	return saved.ID
}

// scheduleState is what GET .../schedule answers.
type scheduleState struct {
	Schedule *struct {
		Enabled    bool   `json:"enabled"`
		Frequency  string `json:"frequency"`
		TimeOfDay  string `json:"time_of_day"`
		Owner      string `json:"owner"`
		Recipients []struct {
			User  string `json:"user"`
			Email string `json:"email"`
		} `json:"recipients"`
	} `json:"schedule"`
	Status struct {
		LastSuccessAt *string `json:"last_success_at"`
		LastError     *string `json:"last_error"`
		LastSent      int     `json:"last_sent"`
		Stopped       string  `json:"stopped"`
	} `json:"status"`
	Next struct {
		At       *string `json:"at"`
		TimeZone string  `json:"time_zone"`
	} `json:"next"`
	MailReady bool     `json:"mail_ready"`
	Formats   []string `json:"formats"`
}

func scheduleOf(t *testing.T, a *routetest.Agent, id int) scheduleState {
	t.Helper()
	got := a.Do("GET", "/api/reports/saved/"+strconv.Itoa(id)+"/schedule", "")
	if got.Status != 200 {
		t.Fatalf("schedule: %d %s", got.Status, got.Body)
	}
	var state scheduleState
	if err := json.Unmarshal([]byte(got.Body), &state); err != nil {
		t.Fatalf("%v: %s", err, got.Body)
	}
	return state
}

// setSchedule saves a schedule and fails the test when the console
// refuses it.
func setSchedule(t *testing.T, a *routetest.Agent, id int, body string) {
	t.Helper()
	if got := a.Do("PUT", "/api/reports/saved/"+strconv.Itoa(id)+"/schedule", body); got.Status != 200 {
		t.Fatalf("set schedule: %d %s", got.Status, got.Body)
	}
}

// runDue is what the job does at a time, on the console of the world.
func runDue(t *testing.T, w *routetest.World, now time.Time, loc *time.Location) int {
	t.Helper()
	ran, err := reports.RunDue(context.Background(), w.Server.Deps(), now, loc)
	if err != nil {
		t.Fatalf("run at %v: %v", now, err)
	}
	return ran
}

// auditActions are the actions of the audit log that name a schedule, in
// order.
func auditActions(t *testing.T, w *routetest.World) []string {
	t.Helper()
	rows, err := w.DB.Query(context.Background(), `SELECT action FROM audit_log WHERE action LIKE 'report_schedule%' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var action string
		if err := rows.Scan(&action); err != nil {
			t.Fatal(err)
		}
		out = append(out, action)
	}
	return out
}

const dailyAtEight = `{"frequency":"daily","time_of_day":"08:00","recipients":[{"user":"e2e_viewer"},{"email":"extern@example.test"}]}`

// A daily schedule sends nothing before its first slot, then one mail per
// recipient with the report of the day before as a CSV file, in the
// recipient's language and with a link back to the report. Asked again in
// the same period it sends nothing.
func TestScheduleSendsTheReportOfThePeriod(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w, box := scheduleWorld(t, db, nil, true)
		admin := w.As("admin")
		id := savedReport(t, admin, "devices", "Fleet")
		setSchedule(t, admin, id, dailyAtEight)

		loc, err := time.LoadLocation("Europe/Berlin")
		if err != nil {
			t.Fatal(err)
		}
		timing := reportschedule.Timing{Frequency: reportschedule.Daily, TimeOfDay: "08:00"}
		slot := timing.NextSlot(time.Now(), loc)

		state := scheduleOf(t, admin, id)
		if state.Schedule == nil || !state.Schedule.Enabled || state.Schedule.Owner != "e2e_admin" || len(state.Schedule.Recipients) != 2 ||
			!state.MailReady || len(state.Formats) != 1 || state.Formats[0] != "csv" || state.Next.At == nil || state.Next.TimeZone == "" {
			t.Fatalf("saved schedule: %+v", state)
		}

		if ran := runDue(t, w, slot.Add(-time.Minute), loc); ran != 0 || len(box.Take()) != 0 {
			t.Fatalf("%d runs before the first slot", ran)
		}
		if ran := runDue(t, w, slot, loc); ran != 1 {
			t.Fatalf("%d runs at the slot", ran)
		}
		mails := box.Take()
		if len(mails) != 2 || len(mails["viewer@example.test"]) != 1 || len(mails["extern@example.test"]) != 1 {
			t.Fatalf("mails at the slot: %v", mails)
		}
		day := slot.In(loc).AddDate(0, 0, -1).Format(time.DateOnly)
		plain := mails["extern@example.test"][0]
		if !strings.HasPrefix(plain.Subject, "Report Fleet: ") || plain.Lang != "en" ||
			!strings.Contains(*plain.Text, "https://desk.example/reports?saved="+strconv.Itoa(id)) ||
			!strings.Contains(*plain.Text, "e2e_admin set up a schedule") {
			t.Errorf("mail to the address: %q %s\n%s", plain.Subject, plain.Lang, *plain.Text)
		}
		if len(plain.Attachments) != 1 || plain.Attachments[0].Filename != "devices-report-"+day+".csv" || plain.Attachments[0].ContentType != "text/csv" ||
			!strings.HasPrefix(string(plain.Attachments[0].Data), "\xef\xbb\xbftotal_devices,") {
			t.Errorf("attachment: %+v", plain.Attachments)
		}
		german := mails["viewer@example.test"][0]
		var de struct {
			Mail struct {
				Report struct {
					Heading string `json:"heading"`
				} `json:"report"`
			} `json:"mail"`
		}
		raw, err := os.ReadFile(filepath.Join("..", "..", "static", "files", "lang", "de.json"))
		if err != nil || json.Unmarshal(raw, &de) != nil {
			t.Fatal("de.json:", err)
		}
		if german.Lang != "de" || de.Mail.Report.Heading == "Your scheduled report" || !strings.Contains(*german.Text, de.Mail.Report.Heading) {
			t.Errorf("mail to the German account: %s\n%s", german.Lang, *german.Text)
		}

		if ran := runDue(t, w, slot.Add(time.Minute), loc); ran != 0 || len(box.Take()) != 0 {
			t.Fatalf("%d runs in the period that was sent", ran)
		}
		state = scheduleOf(t, admin, id)
		if state.Status.LastSuccessAt == nil || state.Status.LastError != nil || state.Status.LastSent != 2 {
			t.Errorf("status after the run: %+v", state.Status)
		}
		if got := auditActions(t, w); len(got) != 2 || got[0] != "report_schedule_saved" || got[1] != "report_schedule_sent" {
			t.Errorf("audit: %v", got)
		}
	})
}

// Two instances that share the database and find the same slot due send
// it once between them.
func TestTwoInstancesSendAPeriodOnce(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w, box := scheduleWorld(t, db, nil, true)
		admin := w.As("admin")
		id := savedReport(t, admin, "devices", "Fleet")
		setSchedule(t, admin, id, dailyAtEight)
		timing := reportschedule.Timing{Frequency: reportschedule.Daily, TimeOfDay: "08:00"}
		slot := timing.NextSlot(time.Now(), time.UTC)

		// the second instance: its own services on the same database and
		// the same mail server
		other := *w.Server.Deps()
		for day := 0; day < 3; day++ {
			now := slot.AddDate(0, 0, day).Add(30 * time.Second)
			var wg sync.WaitGroup
			var mu sync.Mutex
			total := 0
			for i := 0; i < 8; i++ {
				d := w.Server.Deps()
				if i%2 == 1 {
					d = &other
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					ran, err := reports.RunDue(context.Background(), d, now, time.UTC)
					if err != nil {
						t.Errorf("run: %v", err)
					}
					mu.Lock()
					total += ran
					mu.Unlock()
				}()
			}
			wg.Wait()
			mails := box.Take()
			if total != 1 || len(mails["viewer@example.test"]) != 1 || len(mails["extern@example.test"]) != 1 {
				t.Fatalf("day %d: %d runs, mails %v", day, total, mails)
			}
		}
	})
}

// After downtime the schedule sends one report, of the latest period, not
// one per slot it missed.
func TestScheduleCatchesUpOneRun(t *testing.T) {
	w, box := scheduleWorld(t, nil, nil, true)
	admin := w.As("admin")
	id := savedReport(t, admin, "devices", "Fleet")
	setSchedule(t, admin, id, `{"frequency":"daily","time_of_day":"08:00","emails":["extern@example.test"]}`)
	loc := time.UTC
	timing := reportschedule.Timing{Frequency: reportschedule.Daily, TimeOfDay: "08:00"}
	slot := timing.NextSlot(time.Now(), loc)
	if ran := runDue(t, w, slot, loc); ran != 1 || len(box.Take()["extern@example.test"]) != 1 {
		t.Fatalf("first run: %d", ran)
	}

	// down for four days, back in the afternoon of the fifth
	back := slot.AddDate(0, 0, 5).Add(6 * time.Hour)
	if ran := runDue(t, w, back, loc); ran != 1 {
		t.Fatalf("%d runs after the downtime", ran)
	}
	mails := box.Take()["extern@example.test"]
	if len(mails) != 1 {
		t.Fatalf("%d mails after the downtime", len(mails))
	}
	want := "devices-report-" + slot.AddDate(0, 0, 4).Format(time.DateOnly) + ".csv"
	if len(mails[0].Attachments) != 1 || mails[0].Attachments[0].Filename != want {
		t.Errorf("the catch-up carries %+v, want %s", mails[0].Attachments, want)
	}
	for _, later := range []time.Duration{time.Minute, time.Hour, 17 * time.Hour} {
		if ran := runDue(t, w, back.Add(later), loc); ran != 0 || len(box.Take()) != 0 {
			t.Fatalf("%d more runs %v after the catch-up", ran, later)
		}
	}
	if ran := runDue(t, w, slot.AddDate(0, 0, 6), loc); ran != 1 || len(box.Take()["extern@example.test"]) != 1 {
		t.Fatalf("the next day's run: %d", ran)
	}
}

// A monthly schedule on the 1st mails the last full month.
func TestMonthlyScheduleSendsTheLastFullMonth(t *testing.T) {
	w, box := scheduleWorld(t, nil, nil, true)
	admin := w.As("admin")
	id := savedReport(t, admin, "tickets", "Tickets")
	setSchedule(t, admin, id, `{"frequency":"monthly","day":1,"time_of_day":"06:30","emails":["extern@example.test"]}`)
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	timing := reportschedule.Timing{Frequency: reportschedule.Monthly, Day: 1, TimeOfDay: "06:30"}
	slot := timing.NextSlot(time.Now(), loc)
	if ran := runDue(t, w, slot, loc); ran != 1 {
		t.Fatalf("%d runs", ran)
	}
	mails := box.Take()["extern@example.test"]
	first := time.Date(slot.In(loc).Year(), slot.In(loc).Month()-1, 1, 0, 0, 0, 0, loc)
	last := time.Date(slot.In(loc).Year(), slot.In(loc).Month(), 0, 0, 0, 0, 0, loc)
	want := "tickets-report-" + first.Format(time.DateOnly) + "--" + last.Format(time.DateOnly) + ".csv"
	if len(mails) != 1 || len(mails[0].Attachments) != 1 || mails[0].Attachments[0].Filename != want {
		t.Fatalf("monthly mail: %+v, want %s", mails, want)
	}
}

// A send the mail server refuses shows on the schedule with the reason
// and goes into the audit log; the next period is sent again.
func TestAFailedSendShowsWithItsReason(t *testing.T) {
	w, box := scheduleWorld(t, nil, nil, true)
	admin := w.As("admin")
	id := savedReport(t, admin, "devices", "Fleet")
	setSchedule(t, admin, id, `{"frequency":"daily","time_of_day":"08:00","emails":["extern@example.test"]}`)
	slot := reportschedule.Timing{Frequency: reportschedule.Daily, TimeOfDay: "08:00"}.NextSlot(time.Now(), time.UTC)

	box.Refuse(errors.New("connection refused"))
	ran, err := reports.RunDue(context.Background(), w.Server.Deps(), slot, time.UTC)
	if ran != 1 || err == nil {
		t.Fatalf("refused run: %d %v", ran, err)
	}
	state := scheduleOf(t, admin, id)
	if state.Status.LastError == nil || *state.Status.LastError != "extern@example.test: connection refused" || state.Status.LastSuccessAt != nil {
		t.Errorf("status after the refused run: %+v", state.Status)
	}
	if got := auditActions(t, w); len(got) != 2 || got[1] != "report_schedule_failed" {
		t.Errorf("audit: %v", got)
	}
	var details string
	if err := w.DB.QueryRow(context.Background(), `SELECT details FROM audit_log WHERE action = 'report_schedule_failed'`).Scan(&details); err != nil ||
		!strings.Contains(details, `"Fleet"`) || !strings.Contains(details, "connection refused") {
		t.Errorf("audit details %q: %v", details, err)
	}
	// "Send now" fails the same way, with the reason in the answer
	if got := admin.Do("POST", "/api/reports/saved/"+strconv.Itoa(id)+"/schedule/send", "{}"); got.Status != 400 || got.Body != `{"error":"extern@example.test: connection refused"}` {
		t.Errorf("send now while refused: %d %s", got.Status, got.Body)
	}

	box.Refuse(nil)
	if ran := runDue(t, w, slot.Add(time.Hour), time.UTC); ran != 0 {
		t.Fatalf("the failed period ran again: %d", ran)
	}
	if ran := runDue(t, w, slot.AddDate(0, 0, 1), time.UTC); ran != 1 || len(box.Take()["extern@example.test"]) != 1 {
		t.Fatalf("the next period: %d", ran)
	}
	if state := scheduleOf(t, admin, id); state.Status.LastError != nil || state.Status.LastSuccessAt == nil {
		t.Errorf("status after the next period: %+v", state.Status)
	}
}

// "Send now" mails the report at once and leaves the period's own run to
// the schedule.
func TestSendNow(t *testing.T) {
	w, box := scheduleWorld(t, nil, nil, true)
	admin := w.As("admin")
	id := savedReport(t, admin, "devices", "Fleet")
	path := "/api/reports/saved/" + strconv.Itoa(id) + "/schedule"
	if got := admin.Do("POST", path+"/send", "{}"); got.Status != 404 || got.Body != `{"error":"This report has no schedule"}` {
		t.Fatalf("send without a schedule: %d %s", got.Status, got.Body)
	}
	// off: nothing runs by itself, "Send now" still sends
	setSchedule(t, admin, id, `{"enabled":false,"frequency":"daily","time_of_day":"08:00","emails":["extern@example.test"]}`)
	slot := reportschedule.Timing{Frequency: reportschedule.Daily, TimeOfDay: "08:00"}.NextSlot(time.Now(), time.UTC)
	if ran := runDue(t, w, slot, time.UTC); ran != 0 {
		t.Fatalf("a schedule that is off ran")
	}
	got := admin.Do("POST", path+"/send", "{}")
	if got.Status != 200 || !strings.HasPrefix(got.Body, `{"ok":true,"sent":1,"from":"`) {
		t.Fatalf("send now: %d %s", got.Status, got.Body)
	}
	if mails := box.Take(); len(mails["extern@example.test"]) != 1 {
		t.Fatalf("mails of send now: %v", mails)
	}
	setSchedule(t, admin, id, `{"frequency":"daily","time_of_day":"08:00","emails":["extern@example.test"]}`)
	if got := admin.Do("POST", path+"/send", "{}"); got.Status != 200 {
		t.Fatalf("send now: %d %s", got.Status, got.Body)
	}
	box.Take()
	slot = reportschedule.Timing{Frequency: reportschedule.Daily, TimeOfDay: "08:00"}.NextSlot(time.Now(), time.UTC)
	if ran := runDue(t, w, slot, time.UTC); ran != 1 || len(box.Take()["extern@example.test"]) != 1 {
		t.Fatalf("the period's run after send now: %d", ran)
	}
}

// Only the roles that save and delete reports read and change schedules.
func TestSchedulesNeedTheReportAdmins(t *testing.T) {
	storetest.EachMigrated(t, schedulesNeedTheReportAdmins)
}

func schedulesNeedTheReportAdmins(t *testing.T, db *store.DB) {
	w, box := scheduleWorld(t, db, nil, true)
	admin := w.As("admin")
	id := savedReport(t, admin, "devices", "Fleet")
	setSchedule(t, admin, id, dailyAtEight)
	path := "/api/reports/saved/" + strconv.Itoa(id) + "/schedule"
	routes := []struct{ method, path, body string }{
		{"GET", "/api/reports/schedules", ""},
		{"GET", "/api/reports/schedule-recipients", ""},
		{"GET", path, ""},
		{"PUT", path, `{"frequency":"daily","time_of_day":"09:00","emails":["thief@example.test"]}`},
		{"POST", path + "/send", "{}"},
		{"DELETE", path, ""},
	}
	signedOut := w.SignedOut()
	for _, r := range routes {
		if got := signedOut.Do(r.method, r.path, r.body); got.Status != 401 {
			t.Errorf("%s %s signed out: %d %s", r.method, r.path, got.Status, got.Body)
		}
		for _, role := range []string{"viewer", "operator", "server_admin", "guest_issuer", "pro"} {
			if got := w.As(role).Do(r.method, r.path, r.body); got.Status != 403 {
				t.Errorf("%s %s as %s: %d %s", r.method, r.path, role, got.Status, got.Body)
			}
		}
	}
	if mails := box.Take(); len(mails) != 0 {
		t.Fatalf("the refused requests sent %v", mails)
	}
	state := scheduleOf(t, admin, id)
	if state.Schedule == nil || state.Schedule.TimeOfDay != "08:00" || len(state.Schedule.Recipients) != 2 {
		t.Fatalf("the refused requests changed the schedule: %+v", state.Schedule)
	}
	// the admins may
	for _, role := range []string{"super_admin", "global_admin"} {
		a := w.As(role)
		if got := a.Do("GET", path, ""); got.Status != 200 {
			t.Errorf("read as %s: %d %s", role, got.Status, got.Body)
		}
		if got := a.Do("GET", "/api/reports/schedules", ""); got.Status != 200 || !strings.Contains(got.Body, `"report_id":`+strconv.Itoa(id)) {
			t.Errorf("list as %s: %d %s", role, got.Status, got.Body)
		}
	}
	if got := admin.Do("GET", "/api/reports/schedule-recipients", ""); got.Status != 200 ||
		!strings.Contains(got.Body, `{"username":"e2e_viewer","has_email":true}`) || !strings.Contains(got.Body, `{"username":"e2e_admin","has_email":false}`) ||
		strings.Contains(got.Body, "viewer@example.test") {
		t.Errorf("recipients: %d %s", got.Status, got.Body)
	}
	// saving makes the account the owner
	setSchedule(t, w.As("super_admin"), id, dailyAtEight)
	if state := scheduleOf(t, admin, id); state.Schedule.Owner != "e2e_super_admin" {
		t.Errorf("owner after another admin saved: %s", state.Schedule.Owner)
	}
	if got := admin.Do("DELETE", path, ""); got.Status != 200 {
		t.Fatalf("delete: %d %s", got.Status, got.Body)
	}
	if state := scheduleOf(t, admin, id); state.Schedule != nil {
		t.Errorf("schedule after its delete: %+v", state.Schedule)
	}
	if got := admin.Do("DELETE", path, ""); got.Status != 404 {
		t.Errorf("delete again: %d %s", got.Status, got.Body)
	}
	if got := admin.Do("GET", "/api/reports/saved/999/schedule", ""); got.Status != 404 {
		t.Errorf("schedule of no report: %d %s", got.Status, got.Body)
	}
}

// setOwner makes another account the owner of a schedule, as when the
// account that saved it was given another role since.
func setOwner(t *testing.T, w *routetest.World, id int, role string) {
	t.Helper()
	ctx := context.Background()
	key := "report_schedule:" + strconv.Itoa(id)
	var raw string
	if err := w.DB.QueryRow(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatal(err)
	}
	s["owner"], s["owner_id"] = "e2e_"+role, routetest.RoleIDs[role]
	out, _ := json.Marshal(s)
	if _, err := w.DB.Exec(ctx, `UPDATE settings SET value = ? WHERE key = ?`, string(out), key); err != nil {
		t.Fatal(err)
	}
}

// The report a schedule mails is the one its owner would see: an owner
// limited to some devices sends a report of those devices.
func TestRecipientsGetWhatTheOwnerMaySee(t *testing.T) {
	api := routetest.NewAPI()
	api.On("GET /api/peers", 200, `[{"id":"a"},{"id":"b"},{"id":"c"}]`)
	w, box := scheduleWorld(t, nil, api, true)
	ctx := context.Background()
	for _, statement := range []string{
		"INSERT INTO device_groups (id, guid, name) VALUES (90, 'closed', 'Closed')",
		"INSERT INTO device_group_members (device_group_id, peer_id) VALUES (90, 'a'), (90, 'c')",
		"INSERT INTO device_group_user_access (device_group_id, user_id) VALUES (90, 5)",
		`INSERT INTO peer (id, note, info, status_online, is_banned, banned_reason, is_deleted) VALUES
			('a', 'Alpha box', '{"os":"Windows"}', TRUE, FALSE, '', FALSE),
			('b', 'Beta box', '{"os":"Linux"}', TRUE, FALSE, '', FALSE),
			('c', 'Gamma box', '{"os":"macOS"}', FALSE, FALSE, '', FALSE)`,
		`INSERT INTO saved_reports (id, title, report_type, payload, created_by) VALUES
			(1, 'Everyone''s', 'devices', '{}', 'e2e_admin'), (2, 'Viewer''s', 'devices', '{}', 'e2e_viewer')`,
	} {
		if _, err := w.DB.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	admin := w.As("admin")
	body := `{"frequency":"daily","time_of_day":"08:00","emails":["extern@example.test"]}`
	setSchedule(t, admin, 1, body)
	setSchedule(t, admin, 2, body)
	// the viewer sees device b alone; it owns the schedule of its report
	setOwner(t, w, 2, "viewer")
	slot := reportschedule.Timing{Frequency: reportschedule.Daily, TimeOfDay: "08:00"}.NextSlot(time.Now(), time.UTC)
	if ran := runDue(t, w, slot, time.UTC); ran != 2 {
		t.Fatalf("%d runs", ran)
	}
	total := map[string]string{}
	for _, m := range box.Take()["extern@example.test"] {
		if len(m.Attachments) != 1 {
			t.Fatalf("mail without its file: %s", m.Subject)
		}
		lines := strings.Split(strings.TrimSuffix(string(m.Attachments[0].Data), "\r\n"), "\r\n")
		if len(lines) != 2 || !strings.HasPrefix(lines[0], "\xef\xbb\xbftotal_devices,") {
			t.Fatalf("file: %q", m.Attachments[0].Data)
		}
		total[strings.SplitN(m.Subject, ":", 2)[0]] = strings.SplitN(lines[1], ",", 2)[0]
	}
	if total["Report Everyone's"] != "3" || total["Report Viewer's"] != "1" {
		t.Errorf("devices in the mailed reports: %v", total)
	}

	// a limited owner reads the reports it saved alone: the schedule of
	// another account's report stops
	setOwner(t, w, 1, "viewer")
	if ran, err := reports.RunDue(ctx, w.Server.Deps(), slot.AddDate(0, 0, 1), time.UTC); ran != 2 || err == nil {
		t.Fatalf("%d runs on the second day: %v", ran, err)
	}
	if mails := box.Take()["extern@example.test"]; len(mails) != 1 || !strings.HasPrefix(mails[0].Subject, "Report Viewer's") {
		t.Errorf("mails on the second day: %v", mails)
	}
	if state := scheduleOf(t, admin, 1); state.Schedule.Enabled || state.Status.Stopped != "owner_no_access" {
		t.Errorf("the schedule of a report its owner may not read: %+v %+v", state.Schedule, state.Status)
	}
}

// A schedule stops when its owner is disabled, deleted or loses access to
// Reports: nothing is sent, the schedule is off and says why, and the
// audit log has it. Saving it again runs it as the account that saved.
func TestScheduleStopsWithItsOwner(t *testing.T) {
	for _, c := range []struct {
		name, statement, reason string
	}{
		{"disabled", "UPDATE users SET disabled = TRUE WHERE username = 'e2e_global_admin'", "owner_disabled"},
		{"deleted", "DELETE FROM users WHERE username = 'e2e_global_admin'", "owner_missing"},
		// a guest link issuer has no audit.view
		{"no access", "UPDATE users SET role = 'guest_issuer' WHERE username = 'e2e_global_admin'", "owner_no_access"},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, box := scheduleWorld(t, nil, nil, true)
			admin := w.As("admin")
			id := savedReport(t, admin, "devices", "Fleet")
			setSchedule(t, w.As("global_admin"), id, dailyAtEight)
			slot := reportschedule.Timing{Frequency: reportschedule.Daily, TimeOfDay: "08:00"}.NextSlot(time.Now(), time.UTC)
			if ran := runDue(t, w, slot, time.UTC); ran != 1 || len(box.Take()) != 2 {
				t.Fatalf("run as the owner: %d", ran)
			}
			if _, err := w.DB.Exec(context.Background(), c.statement); err != nil {
				t.Fatal(err)
			}
			ran, err := reports.RunDue(context.Background(), w.Server.Deps(), slot.AddDate(0, 0, 1), time.UTC)
			if ran != 1 || err == nil {
				t.Fatalf("run without the owner: %d %v", ran, err)
			}
			if mails := box.Take(); len(mails) != 0 {
				t.Fatalf("mails without the owner: %v", mails)
			}
			state := scheduleOf(t, admin, id)
			if state.Schedule == nil || state.Schedule.Enabled || state.Status.Stopped != c.reason || state.Status.LastError == nil || state.Next.At != nil {
				t.Errorf("stopped schedule: %+v %+v", state.Schedule, state.Status)
			}
			if got := auditActions(t, w); got[len(got)-1] != "report_schedule_stopped" {
				t.Errorf("audit: %v", got)
			}
			// off for good: the days after send nothing either
			if ran := runDue(t, w, slot.AddDate(0, 0, 2), time.UTC); ran != 0 || len(box.Take()) != 0 {
				t.Fatalf("a stopped schedule ran: %d", ran)
			}
			// "Send now" is refused for the same reason
			if got := admin.Do("POST", "/api/reports/saved/"+strconv.Itoa(id)+"/schedule/send", "{}"); got.Status != 400 || len(box.Take()) != 0 {
				t.Errorf("send now without the owner: %d %s", got.Status, got.Body)
			}
			setSchedule(t, admin, id, dailyAtEight)
			state = scheduleOf(t, admin, id)
			if !state.Schedule.Enabled || state.Schedule.Owner != "e2e_admin" || state.Status.Stopped != "" {
				t.Errorf("saved again: %+v %+v", state.Schedule, state.Status)
			}
			next := reportschedule.Timing{Frequency: reportschedule.Daily, TimeOfDay: "08:00"}.NextSlot(time.Now(), time.UTC)
			if ran := runDue(t, w, next.AddDate(0, 0, 3), time.UTC); ran != 1 || len(box.Take()) != 2 {
				t.Fatalf("run as the new owner: %d", ran)
			}
		})
	}
}

// An account recipient that is disabled, gone or without an address gets
// nothing; the others get the report and the schedule says who did not.
func TestRecipientsThatCannotBeMailed(t *testing.T) {
	w, box := scheduleWorld(t, nil, nil, true)
	admin := w.As("admin")
	id := savedReport(t, admin, "devices", "Fleet")
	setSchedule(t, admin, id, `{"frequency":"daily","time_of_day":"08:00","users":["e2e_viewer","e2e_operator","e2e_server_admin"],"emails":["viewer@example.test"]}`)
	if _, err := w.DB.Exec(context.Background(), "UPDATE users SET disabled = TRUE WHERE username = 'e2e_operator'"); err != nil {
		t.Fatal(err)
	}
	slot := reportschedule.Timing{Frequency: reportschedule.Daily, TimeOfDay: "08:00"}.NextSlot(time.Now(), time.UTC)
	ran, err := reports.RunDue(context.Background(), w.Server.Deps(), slot, time.UTC)
	if ran != 1 || err == nil {
		t.Fatalf("run: %d %v", ran, err)
	}
	// the viewer's address is there twice and mailed once
	mails := box.Take()
	if len(mails) != 1 || len(mails["viewer@example.test"]) != 1 {
		t.Fatalf("mails: %v", mails)
	}
	state := scheduleOf(t, admin, id)
	want := "e2e_operator: the account is disabled; e2e_server_admin: the account has no email address"
	if state.Status.LastError == nil || *state.Status.LastError != want || state.Status.LastSent != 1 || state.Status.LastSuccessAt == nil {
		t.Errorf("status: %+v", state.Status)
	}
}

// What a save refuses, and what it does without mail settings.
func TestScheduleSaveChecks(t *testing.T) {
	w, box := scheduleWorld(t, nil, nil, false)
	admin := w.As("admin")
	id := savedReport(t, admin, "devices", "Fleet")
	path := "/api/reports/saved/" + strconv.Itoa(id) + "/schedule"
	for body, want := range map[string]string{
		`{"frequency":"hourly","time_of_day":"08:00","emails":["a@example.test"]}`:                `frequency must be daily, weekly or monthly`,
		`{"frequency":"daily","time_of_day":"8 am","emails":["a@example.test"]}`:                  `time_of_day must be a time like 08:00`,
		`{"frequency":"weekly","time_of_day":"08:00","emails":["a@example.test"]}`:                `weekday is required`,
		`{"frequency":"weekly","weekday":7,"time_of_day":"08:00","emails":["a@example.test"]}`:    `weekday must be 0 (Sunday) to 6`,
		`{"frequency":"monthly","day":32,"time_of_day":"08:00","emails":["a@example.test"]}`:      `day must be 1 to 31`,
		`{"frequency":"daily","time_of_day":"08:00"}`:                                             `at least one recipient`,
		`{"frequency":"daily","time_of_day":"08:00","emails":["a@example.test, b@example.test"]}`: `is not an email address`,
		`{"frequency":"daily","time_of_day":"08:00","emails":["Mallory <m@example.test>"]}`:       `is not an email address`,
		`{"frequency":"daily","time_of_day":"08:00","users":["nobody"]}`:                          `There is no account \"nobody\"`,
		`{"frequency":"daily","time_of_day":"08:00","emails":["a@example.test"],"format":"pdf"}`:  `This report has no PDF`,
	} {
		if got := admin.Do("PUT", path, body); got.Status != 400 || !strings.Contains(got.Body, want) {
			t.Errorf("%s: %d %s", body, got.Status, got.Body)
		}
	}
	if state := scheduleOf(t, admin, id); state.Schedule != nil || state.MailReady {
		t.Fatalf("after the refused saves: %+v", state)
	}
	// without mail settings a run fails and says so
	setSchedule(t, admin, id, `{"frequency":"weekly","weekday":1,"time_of_day":"08:00","emails":["a@example.test"]}`)
	if got := admin.Do("POST", path+"/send", "{}"); got.Status != 400 || got.Body != `{"error":"email is not set up"}` || len(box.Take()) != 0 {
		t.Errorf("send without mail settings: %d %s", got.Status, got.Body)
	}
	// deleting the report takes its schedule along
	if got := admin.Do("DELETE", "/api/reports/saved/"+strconv.Itoa(id), ""); got.Status != 200 {
		t.Fatalf("delete the report: %d %s", got.Status, got.Body)
	}
	var left int
	if err := w.DB.QueryRow(context.Background(), `SELECT COUNT(*) FROM settings WHERE key LIKE 'report_schedule%'`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d schedule rows after the report was deleted: %v", left, err)
	}
}

// TestScheduleSaveBlamesTheServerForADatabaseError: when the stored
// schedule can't be read, the save answers 500 without the database's
// text, not 400 as if the schedule were wrong.
func TestScheduleSaveBlamesTheServerForADatabaseError(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w, _ := scheduleWorld(t, db, nil, true)
		admin := w.As("admin")
		id := savedReport(t, admin, "devices", "Fleet")
		if _, err := db.Exec(t.Context(), `ALTER TABLE settings RENAME TO settings_away`); err != nil {
			t.Fatal(err)
		}
		got := admin.Do("PUT", "/api/reports/saved/"+strconv.Itoa(id)+"/schedule", dailyAtEight)
		if got.Status != 500 || strings.Contains(got.Body, "settings") {
			t.Fatalf("save with the settings unreadable: %d %s", got.Status, got.Body)
		}
	})
}

// Without a zone of its own the job reads schedules in the server's time
// zone: a daily report at 00:15 in Auckland runs at 11:15 UTC the day
// before, covers Auckland's day before, and the page names the zone.
func TestScheduleRunsInTheServerZone(t *testing.T) {
	auckland, err := time.LoadLocation("Pacific/Auckland")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(serverzone.Swap(auckland))
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w, box := scheduleWorld(t, db, nil, true)
		admin := w.As("admin")
		id := savedReport(t, admin, "devices", "Fleet")
		setSchedule(t, admin, id, `{"frequency":"daily","time_of_day":"00:15","recipients":[{"email":"extern@example.test"}]}`)
		if state := scheduleOf(t, admin, id); state.Next.TimeZone != "Pacific/Auckland" {
			t.Errorf("the page names the zone %q, want Pacific/Auckland", state.Next.TimeZone)
		}
		slot := reportschedule.Timing{Frequency: reportschedule.Daily, TimeOfDay: "00:15"}.NextSlot(time.Now(), auckland)
		if slot.UTC().Hour() != 11 || slot.UTC().Minute() != 15 {
			t.Fatalf("slot %v is not 11:15 UTC", slot.UTC())
		}
		if ran := runDue(t, w, slot.Add(-time.Minute), nil); ran != 0 {
			t.Fatalf("%d runs before 00:15 in Auckland", ran)
		}
		if ran := runDue(t, w, slot, nil); ran != 1 {
			t.Fatalf("%d runs at 00:15 in Auckland", ran)
		}
		day := slot.In(auckland).AddDate(0, 0, -1).Format(time.DateOnly)
		mails := box.Take()["extern@example.test"]
		if len(mails) != 1 || len(mails[0].Attachments) != 1 || mails[0].Attachments[0].Filename != "devices-report-"+day+".csv" {
			t.Errorf("mails %+v, want one with the report of %s", mails, day)
		}
	})
}

// A scheduled report names its period in the recipient account's Formats:
// with en-US its German mail reads "November 30, 2026", where German's own
// region writes "30. November 2026". The day stays the server's.
func TestScheduledReportFollowsTheRecipientsFormats(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		w, box := scheduleWorld(t, db, nil, true)
		admin := w.As("admin")
		var viewer int64
		if err := db.QueryRow(context.Background(), `SELECT id FROM users WHERE username = 'e2e_viewer'`).Scan(&viewer); err != nil {
			t.Fatal(err)
		}
		if res := admin.Do("PUT", "/api/users/"+strconv.FormatInt(viewer, 10)+"/profile", `{"formats":"en-US"}`); res.Status != 200 {
			t.Fatalf("formats: %d %s", res.Status, res.Body)
		}
		id := savedReport(t, admin, "devices", "Fleet")
		setSchedule(t, admin, id, dailyAtEight)
		loc, err := time.LoadLocation("Europe/Berlin")
		if err != nil {
			t.Fatal(err)
		}
		slot := reportschedule.Timing{Frequency: reportschedule.Daily, TimeOfDay: "08:00"}.NextSlot(time.Now(), loc)
		if ran := runDue(t, w, slot, loc); ran != 1 {
			t.Fatalf("%d runs at the slot", ran)
		}
		got := box.Take()["viewer@example.test"]
		day := slot.In(loc).AddDate(0, 0, -1)
		want := day.Format("January 2, 2006")
		if len(got) != 1 || !strings.Contains(*got[0].Text, want) {
			t.Errorf("the period is not %q in the recipient's formats: %d mails", want, len(got))
			if len(got) == 1 {
				t.Log(*got[0].Text)
			}
		}
	})
}
