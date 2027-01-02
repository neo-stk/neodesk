package securityalerts

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/authn"
	"github.com/neo-stk/neodesk/neodesk-server/console/brandmail"
	"github.com/neo-stk/neodesk/neodesk-server/console/goapi"
	"github.com/neo-stk/neodesk/neodesk-server/console/i18n"
	"github.com/neo-stk/neodesk/neodesk-server/console/integrations"
	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
	"github.com/neo-stk/neodesk/neodesk-server/console/mail"
	"github.com/neo-stk/neodesk/neodesk-server/console/mail/mailtest"
	"github.com/neo-stk/neodesk/neodesk-server/console/securitymail"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// start is the time the tests begin at.
var start = time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)

// clock is a time the test moves.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

var (
	bundleOnce sync.Once
	bundle     *i18n.Bundle
)

// english is the console's English texts.
func english() brandmail.Translate {
	bundleOnce.Do(func() {
		bundle = i18n.New(filepath.Join("..", "static", "files", "lang"), "en")
		bundle.Logf = func(string, ...any) {}
		bundle.Load()
	})
	return securitymail.Translator(&kit.Deps{I18n: &i18n.Handlers{Bundle: bundle}}, "en")
}

type sentMail struct {
	to string
	m  brandmail.Mail
}

// fakeMail records the mails it is given.
type fakeMail struct {
	mu    sync.Mutex
	ready bool
	alert string
	sent  []sentMail
}

func (f *fakeMail) Ready(context.Context) bool { return f.ready }
func (f *fakeMail) Send(_ context.Context, to string, m brandmail.Mail) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, sentMail{to, m})
	return nil
}
func (f *fakeMail) BaseURL() string                   { return "https://desk.example.com" }
func (f *fakeMail) ServerName(context.Context) string { return "Acme Remote" }
func (f *fakeMail) AlertEmail(context.Context) string { return f.alert }
func (f *fakeMail) Reader(context.Context, int64) (brandmail.Translate, string) {
	return english(), "en"
}

// to returns the mails sent to an address.
func (f *fakeMail) to(address string) []brandmail.Mail {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []brandmail.Mail
	for _, s := range f.sent {
		if s.to == address {
			out = append(out, s.m)
		}
	}
	return out
}

func (f *fakeMail) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sent)
}

// logLines keeps the warnings and errors.
type logLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *logLines) Info(...any) {}
func (l *logLines) Warn(args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprint(args...))
}
func (l *logLines) Error(args ...any) { l.Warn(args...) }

// addUser adds an account.
func addUser(t *testing.T, db *store.DB, name, role, email string, disabled bool) {
	t.Helper()
	flag := db.Pick("0", "FALSE")
	if disabled {
		flag = db.Pick("1", "TRUE")
	}
	if _, err := db.Exec(context.Background(), `INSERT INTO users (username, password_hash, role, email, disabled) VALUES (?, 'x', ?, ?, `+flag+`)`,
		name, role, email); err != nil {
		t.Fatal(err)
	}
}

// admins adds the accounts of the tests: two admins with addresses, one
// disabled admin, an admin without an address and an operator.
func admins(t *testing.T, db *store.DB) {
	addUser(t, db, "root", "super_admin", "root@example.com", false)
	addUser(t, db, "ops", "admin", "ops@example.com", false)
	addUser(t, db, "gone", "admin", "gone@example.com", true)
	addUser(t, db, "noaddress", "server_admin", "", false)
	addUser(t, db, "helper", "operator", "helper@example.com", false)
}

// peersTable makes the server's peers table with the columns the sweep
// reads, as the server's own schema has them.
func peersTable(t *testing.T, db *store.DB) {
	t.Helper()
	_, err := db.Exec(context.Background(), db.Pick(
		`CREATE TABLE IF NOT EXISTS peers (id TEXT PRIMARY KEY, hostname TEXT DEFAULT '', created_at TEXT DEFAULT (datetime('now')),
			soft_deleted INTEGER DEFAULT 0, device_type TEXT DEFAULT '')`,
		`CREATE TABLE IF NOT EXISTS peers (id TEXT PRIMARY KEY, hostname TEXT NOT NULL DEFAULT '', created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			soft_deleted BOOLEAN NOT NULL DEFAULT FALSE, device_type TEXT NOT NULL DEFAULT '')`))
	if err != nil {
		t.Fatal(err)
	}
}

// addPeer registers a device at a time.
func addPeer(t *testing.T, db *store.DB, id, hostname string, at time.Time) {
	t.Helper()
	addPeerOfType(t, db, id, hostname, "", at)
}

// addPeerOfType registers a device of a device_type at a time.
func addPeerOfType(t *testing.T, db *store.DB, id, hostname, deviceType string, at time.Time) {
	t.Helper()
	text := at.UTC().Format("2006-01-02 15:04:05")
	if db.IsPostgres() {
		text += "+00"
	}
	if _, err := db.Exec(context.Background(), `INSERT INTO peers (id, hostname, device_type, created_at) VALUES (?, ?, ?, `+db.Pick("?", "CAST(? AS TIMESTAMPTZ)")+`)`,
		id, hostname, deviceType, text); err != nil {
		t.Fatal(err)
	}
}

func newService(db *store.DB, c *clock, m Mailer, log Logger, mutate func(*Options)) *Service {
	opts := Options{DB: db, Mail: m, Now: c.now, Logger: log, Texts: func() (brandmail.Translate, string) { return english(), "en" }}
	if mutate != nil {
		mutate(&opts)
	}
	return New(opts)
}

func prepare(t *testing.T, db *store.DB) {
	t.Helper()
	if err := Ensure(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	admins(t, db)
}

// sweepUntil sweeps once a minute from the clock's time up to end.
func sweepUntil(s *Service, c *clock, end time.Time) {
	for at := c.now(); !at.After(end); at = at.Add(time.Minute) {
		c.set(at)
		s.Sweep(context.Background())
	}
}

// alertMessages are the messages of the security alerts in alert_history
// of a condition type, oldest first.
func alertMessages(t *testing.T, db *store.DB, conditionType string) []string {
	t.Helper()
	rows, err := db.Query(context.Background(), `SELECT h.message FROM alert_history h JOIN alert_rules r ON r.id = h.rule_id
		WHERE r.condition_type = ? ORDER BY h.id`, conditionType)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

func factLabels(m brandmail.Mail) []string {
	var out []string
	for _, f := range m.Facts {
		out = append(out, f.Label)
	}
	return out
}

// TestAdminsReadHalfwayAddTheAlertAddress: when the list of admins ends
// before its last one, the alert address gets the mail too, so an alert
// doesn't miss whoever was left out.
func TestAdminsReadHalfwayAddTheAlertAddress(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		prepare(t, db)
		for _, stmt := range []string{
			`ALTER TABLE users RENAME TO kept_users`,
			`CREATE VIEW users AS SELECT id, username, role, disabled, CASE WHEN username = 'ops' THEN CAST(` + db.Pick(
				`abs(id - id - 9223372036854775807 - 1)`, `1 / (id - id)`) + ` AS TEXT) ELSE email END AS email FROM kept_users`,
		} {
			if _, err := db.Exec(t.Context(), stmt); err != nil {
				t.Fatalf("%s: %v", stmt, err)
			}
		}
		log := &logLines{}
		s := newService(db, &clock{t: start}, &fakeMail{ready: true, alert: "alerts@example.com"}, log, nil)
		to := s.recipients(t.Context())
		if !slices.ContainsFunc(to, func(r recipient) bool { return r.email == "alerts@example.com" }) {
			t.Errorf("the alert address isn't among %+v", to)
		}
		if len(log.lines) != 1 {
			t.Errorf("logged %q, want one line", log.lines)
		}
	})
}

// TestNewDevicesBurstIsOneDigest: 50 devices that register within a
// minute give one mail to each admin with an address, naming all 50, and
// one alert on the Alerts tab; nothing follows while no new device comes.
// The admins are the accounts with an admin role that can sign in: not the
// disabled one, not the operator.
func TestNewDevicesBurstIsOneDigest(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		prepare(t, db)
		peersTable(t, db)
		c := &clock{t: start}
		m := &fakeMail{ready: true}
		log := &logLines{}
		s := newService(db, c, m, log, func(o *Options) { o.NewDevices = PeersSince(db) })

		addPeer(t, db, "100000000", "OLD-PC", start.Add(-2*time.Hour))
		var ids []string
		for i := 0; i < 50; i++ {
			id := fmt.Sprintf("2000000%02d", i)
			ids = append(ids, id)
			addPeer(t, db, id, fmt.Sprintf("ROLLOUT-%02d", i), start.Add(time.Duration(i)*time.Second))
		}
		c.set(start.Add(time.Minute))
		s.Sweep(context.Background())
		if n := m.count(); n != 0 {
			t.Fatalf("a minute after the burst: %d mails, want none yet", n)
		}
		sweepUntil(s, c, start.Add(3*time.Hour))

		if n := m.count(); n != 2 {
			t.Fatalf("%d mails, want one to each of the two admins with an address", n)
		}
		for _, address := range []string{"root@example.com", "ops@example.com"} {
			got := m.to(address)
			if len(got) != 1 {
				t.Fatalf("%s got %d mails", address, len(got))
			}
			mail := got[0]
			if mail.Subject != "New devices on Acme Remote (50)" || mail.Heading != "New devices joined Acme Remote" {
				t.Errorf("subject %q, heading %q", mail.Subject, mail.Heading)
			}
			if len(mail.Facts) != 50 || mail.Facts[0] != (brandmail.Fact{Label: "ROLLOUT-00", Value: "200000000"}) {
				t.Errorf("%d rows, first %+v", len(mail.Facts), mail.Facts)
			}
			if mail.Link != "https://desk.example.com/devices" || mail.Unsubscribe != "alert" || !strings.Contains(mail.Why, "admin of Acme Remote") {
				t.Errorf("link %q, unsubscribe %q, why %q", mail.Link, mail.Unsubscribe, mail.Why)
			}
		}
		for _, f := range m.to("root@example.com")[0].Facts {
			if f.Value == "100000000" {
				t.Error("the device registered two hours before is in the digest")
			}
		}
		msgs := alertMessages(t, db, "security_new_device")
		if len(msgs) != 1 || !strings.HasPrefix(msgs[0], "New devices (50): ROLLOUT-00 (200000000), ROLLOUT-01 (200000001)") {
			t.Fatalf("alerts %q", msgs)
		}
		for _, id := range ids {
			if !strings.Contains(msgs[0], "("+id+")") {
				t.Errorf("the alert does not name %s", id)
			}
		}
		var enabled int
		if err := db.QueryRow(context.Background(), `SELECT COUNT(*) FROM alert_rules WHERE condition_type = 'security_new_device' AND `+
			db.Pick("enabled = 0", "NOT enabled")).Scan(&enabled); err != nil || enabled != 1 {
			t.Errorf("rows of the new device alert in alert_rules that are off: %d (%v)", enabled, err)
		}
		if len(log.lines) != 0 {
			t.Errorf("logged %q", log.lines)
		}
	})
}

// TestRolloutDayIsAHandfulOfMails: 50 devices that register one every ten
// minutes over eight hours give four digests to an admin over the day
// (at 0:02, 1:02, 4:02 and 10:02), which together name every device once.
func TestRolloutDayIsAHandfulOfMails(t *testing.T) {
	db := storetest.Migrated(t)
	prepare(t, db)
	c := &clock{t: start}
	m := &fakeMail{ready: true}
	var mu sync.Mutex
	var registered []Item
	var times []time.Time
	s := newService(db, c, m, nil, func(o *Options) {
		// The devices registered since the time, as the peers table has them
		o.NewDevices = func(_ context.Context, since time.Time) ([]Item, error) {
			mu.Lock()
			defer mu.Unlock()
			var out []Item
			for i, it := range registered {
				if !times[i].Before(since) {
					out = append(out, it)
				}
			}
			return out, nil
		}
	})
	for i := 0; i < 50; i++ {
		at := start.Add(time.Duration(i) * 10 * time.Minute)
		c.set(at)
		mu.Lock()
		registered = append(registered, Item{Key: fmt.Sprintf("dev%02d", i), Label: fmt.Sprintf("PC-%02d", i), Detail: fmt.Sprintf("3000000%02d", i)})
		times = append(times, at)
		mu.Unlock()
		sweepUntil(s, c, at.Add(9*time.Minute))
	}
	sweepUntil(s, c, start.Add(24*time.Hour))

	got := m.to("root@example.com")
	if len(got) > 5 {
		t.Fatalf("%d mails in a day of rollout, want a handful at most", len(got))
	}
	if len(got) != 4 {
		t.Errorf("%d mails, want 4 (0:02, 1:02, 4:02, 10:02)", len(got))
	}
	seen := map[string]int{}
	for _, mail := range got {
		for _, label := range factLabels(mail) {
			seen[label]++
		}
	}
	for i := 0; i < 50; i++ {
		if label := fmt.Sprintf("PC-%02d", i); seen[label] != 1 {
			t.Errorf("%s is in %d digests", label, seen[label])
		}
	}
	if n := len(alertMessages(t, db, "security_new_device")); n != len(got) {
		t.Errorf("%d alerts in the console for %d digests", n, len(got))
	}
}

// TestJoinRequestsBatch: join requests that come together are one mail,
// requests that keep waiting are not mailed again, and a later request
// waits for the gap after the last digest and comes alone.
func TestJoinRequestsBatch(t *testing.T) {
	db := storetest.Migrated(t)
	prepare(t, db)
	c := &clock{t: start}
	m := &fakeMail{ready: true}
	var mu sync.Mutex
	waiting := []*goapi.Object{
		goapi.NewObject("id", "registration:enrollment:400000001", "device_id", "400000001", "hostname", "WAREHOUSE-1"),
		goapi.NewObject("id", "registration:enrollment:400000002", "device_id", "400000002", "hostname", "WAREHOUSE-2"),
		goapi.NewObject("id", "registration:lan:7", "device_id", "400000003", "hostname", ""),
	}
	s := newService(db, c, m, nil, func(o *Options) {
		o.JoinRequests = JoinRequestsOf(func(context.Context) []*goapi.Object {
			mu.Lock()
			defer mu.Unlock()
			return append([]*goapi.Object(nil), waiting...)
		})
	})
	sweepUntil(s, c, start.Add(30*time.Minute))
	got := m.to("ops@example.com")
	if len(got) != 1 {
		t.Fatalf("%d mails for three requests, want one", len(got))
	}
	if got[0].Subject != "Devices are waiting to join Acme Remote (3)" || got[0].Link != "https://desk.example.com/registrations" {
		t.Errorf("subject %q, link %q", got[0].Subject, got[0].Link)
	}
	if labels := factLabels(got[0]); strings.Join(labels, ",") != "WAREHOUSE-1,WAREHOUSE-2,400000003" {
		t.Errorf("rows %q", labels)
	}

	mu.Lock()
	waiting = append(waiting, goapi.NewObject("id", "registration:enrollment:400000004", "device_id", "400000004", "hostname", "LAB-9"))
	mu.Unlock()
	sweepUntil(s, c, start.Add(61*time.Minute))
	if got := m.to("ops@example.com"); len(got) != 1 {
		t.Fatalf("%d mails before the hour after the first digest is over", len(got))
	}
	sweepUntil(s, c, start.Add(6*time.Hour))
	got = m.to("ops@example.com")
	if len(got) != 2 {
		t.Fatalf("%d mails, want the second digest an hour after the first", len(got))
	}
	if got[1].Subject != "LAB-9 is waiting to join Acme Remote" || len(got[1].Facts) != 1 {
		t.Errorf("second digest %q with %d rows", got[1].Subject, len(got[1].Facts))
	}
}

// TestFailedSignInsThreshold: with the sign-in service, failed sign-ins
// of an account below the lockout limit raise nothing; at the limit one
// digest goes out, and failures that go on in the same window add none.
// Once the window has passed they are noted again, and the digest after
// it waits for the gap. A name no account has is left to its address.
func TestFailedSignInsThreshold(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		prepare(t, db)
		addUser(t, db, "alice", "viewer", "alice@example.com", false)
		ctx := context.Background()
		c := &clock{t: start}
		m := &fakeMail{ready: true}
		s := newService(db, c, m, nil, nil)
		signIn, err := authn.New(authn.Options{DB: db, GoAPI: goapi.New(http.NotFoundHandler()),
			Settings: authn.Settings{MaxFailedAttempts: 5, LockoutMinutes: 15, IPRateLimit: 100, AttemptWindowMinutes: 15}})
		if err != nil {
			t.Fatal(err)
		}
		signIn.OnFailureLimit(s.FailedSignIns)
		fail := func(name string, n int) {
			t.Helper()
			for i := 0; i < n; i++ {
				if err := signIn.RecordAttempt(ctx, name, fmt.Sprintf("198.51.100.%d", i+1), false); err != nil {
					t.Fatal(err)
				}
			}
		}

		fail("alice", 4)
		fail("nobody", 7)
		sweepUntil(s, c, start.Add(10*time.Minute))
		if n := m.count(); n != 0 {
			t.Fatalf("below the limit: %d mails", n)
		}
		fail("alice", 4) // 8 now, the limit is 5
		sweepUntil(s, c, start.Add(14*time.Minute))
		got := m.to("root@example.com")
		if len(got) != 1 {
			t.Fatalf("at the limit: %d mails, want one", len(got))
		}
		if got[0].Subject != "Repeated failed sign-ins on Acme Remote" || len(got[0].Facts) != 1 ||
			got[0].Facts[0] != (brandmail.Fact{Label: "alice", Value: "8 failed sign-ins to this account"}) {
			t.Errorf("subject %q, rows %+v", got[0].Subject, got[0].Facts)
		}
		if m.to("alice@example.com") != nil {
			t.Error("the digest went to the account's owner, who is no admin")
		}

		// Still in the window of the first: nothing more
		fail("alice", 3)
		sweepUntil(s, c, start.Add(14*time.Minute+59*time.Second))
		if n := len(m.to("root@example.com")); n != 1 {
			t.Fatalf("failures in the same window: %d mails", n)
		}
		// The next window: noted again, sent an hour after the first digest
		c.set(start.Add(16 * time.Minute))
		fail("alice", 1)
		sweepUntil(s, c, start.Add(70*time.Minute))
		if n := len(m.to("root@example.com")); n != 1 {
			t.Fatalf("before the gap: %d mails", n)
		}
		sweepUntil(s, c, start.Add(80*time.Minute))
		if got := m.to("root@example.com"); len(got) != 2 {
			t.Fatalf("after the gap: %d mails, want 2", len(got))
		}
		if msgs := alertMessages(t, db, "security_failed_signin"); len(msgs) != 2 || msgs[0] != "Failed sign-ins at the lockout limit (1): alice (8)" {
			t.Errorf("alerts %q", msgs)
		}
	})
}

// TestFailedSignInsOfAnAddress: failures for many names from one address
// reach the address's limit and name the address.
func TestFailedSignInsOfAnAddress(t *testing.T) {
	db := storetest.Migrated(t)
	prepare(t, db)
	ctx := context.Background()
	c := &clock{t: start}
	m := &fakeMail{ready: true}
	s := newService(db, c, m, nil, nil)
	signIn, err := authn.New(authn.Options{DB: db, GoAPI: goapi.New(http.NotFoundHandler()),
		Settings: authn.Settings{MaxFailedAttempts: 50, LockoutMinutes: 15, IPRateLimit: 6, AttemptWindowMinutes: 15}})
	if err != nil {
		t.Fatal(err)
	}
	signIn.OnFailureLimit(s.FailedSignIns)
	for i := 0; i < 5; i++ {
		_ = signIn.RecordAttempt(ctx, fmt.Sprintf("guess%d", i), "203.0.113.24", false)
	}
	sweepUntil(s, c, start.Add(5*time.Minute))
	if m.count() != 0 {
		t.Fatal("five failures from the address, below its limit of six, sent a mail")
	}
	_ = signIn.RecordAttempt(ctx, "guess5", "203.0.113.24", false)
	sweepUntil(s, c, start.Add(10*time.Minute))
	got := m.to("ops@example.com")
	if len(got) != 1 || len(got[0].Facts) != 1 || got[0].Facts[0] != (brandmail.Fact{Label: "203.0.113.24", Value: "6 failed sign-ins from this address"}) {
		t.Fatalf("mails %+v", got)
	}
}

// TestWithoutMailNothingIsSent: with the console's mail service and no
// mail settings, a digest sends nothing and logs nothing, and the alert
// still appears in the console. With mail settings the same digest goes
// out through the mail service, rendered, to each admin in their language.
func TestWithoutMailNothingIsSent(t *testing.T) {
	db := storetest.Migrated(t)
	prepare(t, db)
	if _, err := db.Exec(context.Background(), `UPDATE users SET preferred_language = 'de' WHERE username = 'ops'`); err != nil {
		t.Fatal(err)
	}
	english() // loads the bundle
	transport, mailLog := &mailtest.Outbox{}, &logLines{}
	svc := mail.New(mail.Options{DB: db, Transport: transport, Getenv: func(string) string { return "" },
		Texts: func() *i18n.Bundle { return bundle }, Logger: mailLog})
	d := &kit.Deps{Store: db, Mail: svc, I18n: &i18n.Handlers{Bundle: bundle}}
	c := &clock{t: start}
	log := &logLines{}
	devices := []Item{{Key: "a", Label: "KIOSK-1", Detail: "500000001"}}
	s := newService(db, c, DepsMailer(d), log, func(o *Options) {
		o.Texts = DefaultTexts(d)
		o.NewDevices = func(context.Context, time.Time) ([]Item, error) { return devices, nil }
	})
	sweepUntil(s, c, start.Add(10*time.Minute))
	if len(transport.Sent()) != 0 {
		t.Fatalf("without mail settings %d mails went out", len(transport.Sent()))
	}
	if len(log.lines) != 0 || len(mailLog.lines) != 0 {
		t.Errorf("without mail settings the service logged %q, the mail service %q", log.lines, mailLog.lines)
	}
	if msgs := alertMessages(t, db, "security_new_device"); len(msgs) != 1 || msgs[0] != "New devices (1): KIOSK-1 (500000001)" {
		t.Fatalf("alerts %q", msgs)
	}

	// With mail settings
	if _, err := db.Exec(context.Background(), `INSERT INTO settings (key, value) VALUES ('smtp_config', '{"host":"smtp.example.com","from":"neodesk@example.com"}')`); err != nil {
		t.Fatal(err)
	}
	devices = append(devices, Item{Key: "b", Label: "KIOSK-2", Detail: "500000002"})
	sweepUntil(s, c, start.Add(2*time.Hour))
	if len(transport.Sent()) != 2 {
		t.Fatalf("with mail settings %d mails went out, want 2", len(transport.Sent()))
	}
	byAddress := map[string]mail.Outgoing{}
	for _, o := range transport.Sent() {
		byAddress[strings.Join(o.To, ",")] = o
	}
	root, ops := byAddress["root@example.com"], byAddress["ops@example.com"]
	if root.Subject != "New device on NeoDesk: KIOSK-2" || root.Text == nil || !strings.Contains(*root.Text, "KIOSK-2") {
		t.Errorf("mail to root: %q", root.Subject)
	}
	if ops.Subject != "Neues Gerät auf NeoDesk: KIOSK-2" || ops.Lang != "de" {
		t.Errorf("mail to ops: %q in %q", ops.Subject, ops.Lang)
	}
	if len(log.lines) != 0 {
		t.Errorf("logged %q", log.lines)
	}
}

// TestNoFloodAfterRestart: a console that starts again (a new service on
// the same database) sends the devices it finds again in the last hour no
// second time, and keeps to the gap after the digest the one before it
// sent.
func TestNoFloodAfterRestart(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		prepare(t, db)
		peersTable(t, db)
		c := &clock{t: start}
		before := &fakeMail{ready: true}
		first := newService(db, c, before, nil, func(o *Options) { o.NewDevices = PeersSince(db) })
		for i := 0; i < 5; i++ {
			addPeer(t, db, fmt.Sprintf("60000000%d", i), fmt.Sprintf("DESK-%d", i), start)
		}
		sweepUntil(first, c, start.Add(5*time.Minute))
		if n := len(before.to("root@example.com")); n != 1 {
			t.Fatalf("before the restart: %d mails", n)
		}

		after := &fakeMail{ready: true}
		second := newService(db, c, after, nil, func(o *Options) { o.NewDevices = PeersSince(db) })
		sweepUntil(second, c, start.Add(20*time.Minute))
		if n := after.count(); n != 0 {
			t.Fatalf("after the restart the same devices went out again: %d mails", n)
		}
		addPeer(t, db, "699999999", "DESK-NEW", start.Add(21*time.Minute))
		sweepUntil(second, c, start.Add(61*time.Minute))
		if n := after.count(); n != 0 {
			t.Fatalf("a new device after the restart went out %d times before the gap", n)
		}
		sweepUntil(second, c, start.Add(70*time.Minute))
		got := after.to("root@example.com")
		if len(got) != 1 || strings.Join(factLabels(got[0]), ",") != "DESK-NEW" {
			t.Fatalf("after the gap: %d mails", len(got))
		}
	})
}

// TestGaps pins the least time between digests of a kind.
func TestGaps(t *testing.T) {
	want := map[int64]time.Duration{0: 0, 1: time.Hour, 2: 3 * time.Hour, 3: 6 * time.Hour, 4: 12 * time.Hour, 9: 12 * time.Hour}
	keys := make([]int, 0, len(want))
	for n := range want {
		keys = append(keys, int(n))
	}
	sort.Ints(keys)
	for _, n := range keys {
		if got := gapAfter(int64(n)); got != want[int64(n)] {
			t.Errorf("gapAfter(%d) = %v, want %v", n, got, want[int64(n)])
		}
	}
}

// TestDetectionsReachTheAdmins: what NeoDesk detected itself comes as a
// digest that names it and the account, and as an alert.
func TestDetectionsReachTheAdmins(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		prepare(t, db)
		c := &clock{t: start}
		m := &fakeMail{ready: true}
		s := newService(db, c, m, nil, nil)
		for _, sec := range []integrations.Security{
			{Type: integrations.SecuritySessionSweep, Key: "k1", UserID: 7, Username: "olga", At: start},
			{Type: integrations.SecurityAuditChainBroken, Key: "k2", At: start},
		} {
			if err := s.Note(context.Background(), KindDetection, DetectionItem(sec)); err != nil {
				t.Fatal(err)
			}
		}
		sweepUntil(s, c, start.Add(10*time.Minute))
		got := m.to("root@example.com")
		if len(got) != 1 || got[0].Subject != "Unusual activity on Acme Remote" || len(got[0].Facts) != 2 ||
			got[0].Facts[0] != (brandmail.Fact{Label: "Sessions to many devices in a short time", Value: "olga opened sessions to many devices"}) ||
			got[0].Facts[1].Value != "The audit log's hash chain is broken" {
			t.Fatalf("mails %+v", got)
		}
		if msgs := alertMessages(t, db, "security_detection"); len(msgs) != 1 ||
			msgs[0] != "Unusual activity (2): olga opened sessions to many devices, The audit log's hash chain is broken" {
			t.Errorf("alerts %q", msgs)
		}
	})
}
