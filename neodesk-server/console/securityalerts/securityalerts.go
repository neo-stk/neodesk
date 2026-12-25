// Package securityalerts raises the console's four security alerts: new
// devices registered with the server, devices waiting under Join requests,
// repeated failed sign-ins, and what NeoDesk detected itself (package
// detections, whose thresholds are settings). They are on for every
// installation and have no settings of their own.
//
// What happens is noted as an item (a row of security_alert_items): a new
// device by the sweep, which looks at the devices registered in the last
// hour; a join request by the sweep, which looks at the Join requests list;
// an account name or an address whose failed sign-ins reached the lockout
// limit by the sign-in service (FailedSignIns). Each item is noted once.
//
// A new device is one that got in without an admin's click: open
// enrollment, a token, an invite. A device an admin approved under Join
// requests was seen already, and a quick support session's temporary
// device is the helpdesk's own work; neither is a new device. The alerts
// begin with the console's first start that has them (Started): devices
// and join requests from before it are no news.
//
// The sweep (Run, once a minute, on the instance that holds the lease)
// sends the items of one kind as one digest: an alert on the Alerts tab of
// Automation and a mail to the admins. A digest waits FirstDelay after its
// first item, so a burst comes as one. The next digests of the kind wait
// longer the more there were in the last 24 hours (gaps), so a day of
// rollout gives five digests of a kind at most. Items and digests live in
// the database: a restart or another instance sends nothing twice.
//
// The mails go the way the security notices go (package securitymail):
// with the console's branded layout, in each reader's language, only when
// the console can send mail. They go to every admin account that has an
// address, else to the alert address of the mail settings, and carry the
// link that turns alert mails off for the address. Without mail the alerts
// still appear in the console.
package securityalerts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hash/fnv"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/alertreading"
	"github.com/neodeskapp/neodesk/neodesk-server/console/alerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/authn"
	"github.com/neodeskapp/neodesk/neodesk-server/console/brandmail"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/jsbind"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// The kinds of security alert, in the order the sweep sends them.
const (
	KindNewDevice    = "new_device"
	KindJoinRequest  = "join_request"
	KindFailedSignIn = "failed_signin"
	// KindDetection is a detection of package detections; the item's
	// Label is the account, its Detail what was detected (DetectionItem).
	KindDetection = "detection"
)

// Kinds are the kinds of security alert.
var Kinds = []string{KindNewDevice, KindJoinRequest, KindFailedSignIn, KindDetection}

// The timing of the digests.
const (
	// FirstDelay is how long a digest waits after its first item, so the
	// items of a burst go out together.
	FirstDelay = 2 * time.Minute
	// SweepInterval is how often Run sweeps.
	SweepInterval = time.Minute
	// DeviceLookback is how far back the sweep looks for new devices: a
	// sweep that did not run for a while (a restart, a lease that moved)
	// still finds them, and the items keep them from being noted twice.
	DeviceLookback = time.Hour
	// keep is how long items stay after their digest.
	keep = 30 * 24 * time.Hour
	// MaxListed is how many items a digest names; the mail says how many
	// more there are.
	MaxListed = 50
)

// gaps are the least time between two digests of a kind, by how many the
// kind had in the last 24 hours: none waits only FirstDelay, then an
// hour, three, six and twelve. Events all day long give digests at 0:02,
// 1:02, 4:02, 10:02 and 22:02, and two a day after that.
var gaps = []time.Duration{0, time.Hour, 3 * time.Hour, 6 * time.Hour, 12 * time.Hour}

// gapAfter is the least time after the last digest when n were sent in the
// last 24 hours.
func gapAfter(n int64) time.Duration {
	if n >= int64(len(gaps)) {
		return gaps[len(gaps)-1]
	}
	return gaps[n]
}

// Item is something an alert names.
type Item struct {
	// Key tells items of one kind apart: an item with a key that was noted
	// before is not noted again.
	Key string
	// Label names it for people: a device's name, an account name, an
	// address.
	Label string
	// Detail is a device's ID, or the number of failed sign-ins.
	Detail string
	// At is when it happened, zero when that is not known.
	At time.Time
}

// Logger takes the lines the service logs. *kit.Logger is one.
type Logger interface {
	Info(args ...any)
	Warn(args ...any)
	Error(args ...any)
}

// Options are the settings of a Service.
type Options struct {
	// DB holds the items, the alerts (alert_history) and the accounts.
	DB *store.DB
	// Mail sends the digests. Nil sends none.
	Mail Mailer
	// Texts gives the texts of the console's default language and its
	// code, which the alerts in the console are written in.
	Texts func() (brandmail.Translate, string)
	// NewDevices returns the devices registered since a time. Nil looks
	// for none.
	NewDevices func(ctx context.Context, since time.Time) ([]Item, error)
	// JoinRequests returns the devices waiting under Join requests. Nil
	// looks for none.
	JoinRequests func(ctx context.Context) ([]Item, error)
	// ApprovedJoin reports whether an admin approved the device's join
	// request; such a device raises no new device alert. Nil approves
	// none.
	ApprovedJoin func(ctx context.Context, deviceID string) bool
	// Since is when the alerts began (Started): devices registered and
	// join requests made before it are not noted. Zero leaves none out.
	Since time.Time
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
	// Logger takes what the service logs.
	Logger Logger
	// Lease reports whether this instance sweeps for the installation; a
	// tick while it is false sweeps nothing. Nil always sweeps.
	Lease func() bool
	// SweepEvery is the time between two sweeps of Run. Zero means
	// SweepInterval.
	SweepEvery time.Duration
	// Tell queues the integrations' security event of an item (Security)
	// in tx, the transaction that marks the item told: a new device once
	// it is noted, a join request once it has waited
	// integrations.JoinRequestWaitingAfter and still waits. An item counts
	// as told only when Tell returns nil and the transaction commits;
	// until then every sweep tries again. Nil tells nobody.
	Tell func(ctx context.Context, tx *store.Tx, kind string, it Item, waited time.Duration) error
}

// Service notes items and sends the digests. It is safe for concurrent
// use.
type Service struct {
	opts     Options
	now      func() time.Time
	log      Logger
	sweeping atomic.Bool
	// cleaned is when the sweep last removed old items
	cleaned time.Time
}

// New returns a service. It starts nothing.
func New(opts Options) *Service {
	s := &Service{opts: opts, now: opts.Now, log: opts.Logger}
	if s.now == nil {
		s.now = time.Now
	}
	if s.log == nil {
		s.log = nopLogger{}
	}
	if s.opts.SweepEvery <= 0 {
		s.opts.SweepEvery = SweepInterval
	}
	return s
}

type nopLogger struct{}

func (nopLogger) Info(...any)  {}
func (nopLogger) Warn(...any)  {}
func (nopLogger) Error(...any) {}

var tables = []struct{ sqlite, postgres string }{
	{`CREATE TABLE IF NOT EXISTS security_alert_items (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			kind TEXT NOT NULL,
			item_key TEXT NOT NULL,
			label TEXT NOT NULL DEFAULT '',
			detail TEXT NOT NULL DEFAULT '',
			created_ms INTEGER NOT NULL,
			sent_ms INTEGER,
			told_ms INTEGER
		)`,
		`CREATE TABLE IF NOT EXISTS security_alert_items (
			id BIGSERIAL PRIMARY KEY,
			kind TEXT NOT NULL,
			item_key TEXT NOT NULL,
			label TEXT NOT NULL DEFAULT '',
			detail TEXT NOT NULL DEFAULT '',
			created_ms BIGINT NOT NULL,
			sent_ms BIGINT,
			told_ms BIGINT
		)`},
	{`CREATE UNIQUE INDEX IF NOT EXISTS idx_security_alert_items_key ON security_alert_items(kind, item_key)`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_security_alert_items_key ON security_alert_items(kind, item_key)`},
	{`CREATE INDEX IF NOT EXISTS idx_security_alert_items_sent ON security_alert_items(kind, sent_ms)`,
		`CREATE INDEX IF NOT EXISTS idx_security_alert_items_sent ON security_alert_items(kind, sent_ms)`},
}

// Ensure creates the table when it is missing. Running it again changes
// nothing.
func Ensure(ctx context.Context, db *store.DB) error {
	for _, t := range tables {
		if _, err := db.Exec(ctx, db.Pick(t.sqlite, t.postgres)); err != nil {
			return fmt.Errorf("security alerts: %w", err)
		}
	}
	// told_ms: when the item's integrations event was queued. Items from
	// before the column count as told, so an upgrade tells nothing old.
	if !hasColumn(ctx, db, "security_alert_items", "told_ms") {
		if _, err := db.Exec(ctx, `ALTER TABLE security_alert_items ADD COLUMN told_ms `+db.Pick("INTEGER", "BIGINT")); err != nil {
			return fmt.Errorf("security alerts: %w", err)
		}
		if _, err := db.Exec(ctx, `UPDATE security_alert_items SET told_ms = created_ms`); err != nil {
			return fmt.Errorf("security alerts: %w", err)
		}
	}
	return nil
}

func hasColumn(ctx context.Context, db *store.DB, table, column string) bool {
	var n int
	var err error
	if db.IsPostgres() {
		err = db.QueryRow(ctx, `SELECT COUNT(*) FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = ? AND column_name = ?`, table, column).Scan(&n)
	} else {
		err = db.QueryRow(ctx, `SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?`, table, column).Scan(&n)
	}
	return err == nil && n > 0
}

// startedKey is the settings row that holds when the alerts began, in
// milliseconds since 1970.
const startedKey = "security_alerts_started_ms"

// Started returns when the security alerts began on this installation:
// the time of the first start that called it, stored then, so a later
// start keeps it. A failure to read or store it gives now.
func Started(ctx context.Context, db *store.DB, now time.Time) time.Time {
	read := func() (time.Time, bool) {
		var value string
		if err := db.QueryRow(ctx, `SELECT value FROM settings WHERE key = ?`, startedKey).Scan(&value); err != nil {
			return time.Time{}, false
		}
		ms, err := strconv.ParseInt(value, 10, 64)
		return time.UnixMilli(ms), err == nil
	}
	if at, ok := read(); ok {
		return at
	}
	if _, err := db.Exec(ctx, `INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO NOTHING`,
		startedKey, strconv.FormatInt(now.UnixMilli(), 10)); err != nil {
		return now
	}
	if at, ok := read(); ok {
		return at
	}
	return now
}

// Note notes an item of a kind for the next digest. An item whose key was
// noted before is not noted again; while it waits for its digest, its
// label and detail change to the new ones (a growing count of failures).
// Whether it is new is what the insert says, so two instances that note it
// at once note it once.
func (s *Service) Note(ctx context.Context, kind string, it Item) error {
	if it.Key == "" {
		return nil
	}
	res, err := s.opts.DB.Exec(ctx, `INSERT INTO security_alert_items (kind, item_key, label, detail, created_ms)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT (kind, item_key) DO NOTHING`,
		kind, it.Key, it.Label, it.Detail, s.now().UnixMilli())
	if err != nil {
		return fmt.Errorf("note a security alert: %w", err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	if _, err := s.opts.DB.Exec(ctx, `UPDATE security_alert_items SET label = ?, detail = ?
		WHERE kind = ? AND item_key = ? AND sent_ms IS NULL`, it.Label, it.Detail, kind, it.Key); err != nil {
		return fmt.Errorf("note a security alert: %w", err)
	}
	return nil
}

// Security is the integrations' security event of an item:
// security.new_device names the device that got in (one the server
// registered), security.join_request_waiting the ID the request names
// (claimed: nobody approved it) and how long it has waited. A failed
// sign-in has none: signin.locked_out says it.
func Security(kind string, it Item, waited time.Duration) (integrations.Security, bool) {
	switch kind {
	case KindNewDevice:
		return integrations.Security{Type: integrations.SecurityNewDevice, DeviceID: it.Detail, Subject: it.Label,
			Reason: "new_device", At: it.At, Key: "security.new_device:" + it.Key}, true
	case KindJoinRequest:
		return integrations.Security{Type: integrations.SecurityJoinRequestWaiting, ClaimedID: it.Detail, Subject: it.Label,
			Reason: "join_request", WaitingS: int64(waited / time.Second), Key: "security.join_request_waiting:" + it.Key}, true
	}
	return integrations.Security{}, false
}

// tell tells the integrations about the items of a kind that are due and
// not told yet (told_ms): the event and the mark go in one transaction.
// only, when not nil, are the keys that may be due (the join requests
// that still wait): the batch is taken from them alone, so requests
// decided long ago never fill it. keep says whether an item is due, with
// how long it has waited.
func (s *Service) tell(ctx context.Context, kind string, now time.Time, only []string, keep func(it Item, created time.Time) (bool, time.Duration)) {
	if s.opts.Tell == nil {
		return
	}
	if only != nil {
		for len(only) > 0 {
			n := min(len(only), 200)
			s.tellBatch(ctx, kind, now, only[:n], keep)
			only = only[n:]
		}
		return
	}
	s.tellBatch(ctx, kind, now, nil, keep)
}

// tellBatch is tell for up to 500 items, of the keys only when not nil.
func (s *Service) tellBatch(ctx context.Context, kind string, now time.Time, only []string, keep func(it Item, created time.Time) (bool, time.Duration)) {
	q := `SELECT item_key, label, detail, created_ms FROM security_alert_items WHERE kind = ? AND told_ms IS NULL`
	args := []any{kind}
	if only != nil {
		q += ` AND item_key IN (?` + strings.Repeat(", ?", len(only)-1) + `)`
		for _, k := range only {
			args = append(args, k)
		}
	}
	rows, err := s.opts.DB.Query(ctx, q+` ORDER BY id LIMIT 500`, args...)
	if err != nil {
		s.log.Warn("Reading the security alert items to tell failed:", err.Error())
		return
	}
	type pending struct {
		it      Item
		created time.Time
	}
	var due []pending
	for rows.Next() {
		var it Item
		var created int64
		if err := rows.Scan(&it.Key, &it.Label, &it.Detail, &created); err != nil {
			s.log.Warn("Reading the security alert items to tell failed:", err.Error())
			break
		}
		due = append(due, pending{it, time.UnixMilli(created)})
	}
	rows.Close()
	for _, p := range due {
		ok, waited := keep(p.it, p.created)
		if !ok {
			continue
		}
		err := s.opts.DB.InTx(ctx, func(tx *store.Tx) error {
			if err := s.opts.Tell(ctx, tx, kind, p.it, waited); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE security_alert_items SET told_ms = ? WHERE kind = ? AND item_key = ? AND told_ms IS NULL`,
				now.UnixMilli(), kind, p.it.Key)
			return err
		})
		if err != nil {
			s.log.Warn("Telling the integrations about a security alert failed:", err.Error())
		}
	}
}

// FailedSignIns notes an account name or an address whose failed sign-ins
// reached the lockout limit (authn.Service.OnFailureLimit). An account name
// counts only when an account has it: names nobody has are covered by the
// limit of their address. Each name and each address is noted once per
// window of the limit, so an attack that goes on is noted again once the
// window has passed.
func (s *Service) FailedSignIns(ctx context.Context, l authn.FailureLimit) {
	window := l.WindowMinutes
	if window <= 0 {
		window = 15
	}
	bucket := strconv.FormatInt(s.now().Unix()/int64(window*60), 10)
	var it Item
	switch {
	case l.Account != "":
		var name string
		d := s.opts.DB.Dialect()
		err := s.opts.DB.QueryRow(ctx, `SELECT username FROM users WHERE `+
			store.FoldCaseSQL(d, `username`)+` = `+store.FoldCaseSQL(d, `?`)+` LIMIT 1`, l.Account).Scan(&name)
		if err != nil {
			if err != sql.ErrNoRows {
				s.log.Warn("Looking up the account of failed sign-ins failed:", err.Error())
			}
			return
		}
		it = Item{Key: "account:" + strings.ToLower(name) + "@" + bucket, Label: name}
	case l.Address != "":
		it = Item{Key: "address:" + l.Address + "@" + bucket, Label: l.Address}
	default:
		return
	}
	it.Detail = strconv.FormatInt(l.Failures, 10)
	if err := s.Note(ctx, KindFailedSignIn, it); err != nil {
		s.log.Warn(err.Error())
	}
}

// Run sweeps once every SweepEvery until ctx ends, the first after one
// interval.
func (s *Service) Run(ctx context.Context) {
	ticker := time.NewTicker(s.opts.SweepEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if s.opts.Lease != nil && !s.opts.Lease() {
				continue
			}
			s.Sweep(ctx)
		}
	}
}

// Sweep notes the new devices and join requests and sends the digests
// that are due. A call that finds a sweep running does nothing. Failures
// are logged. A sweep that finds nothing new and nothing due only reads.
func (s *Service) Sweep(ctx context.Context) {
	if !s.sweeping.CompareAndSwap(false, true) {
		return
	}
	defer s.sweeping.Store(false)
	now := s.now()
	s.scan(ctx, now)
	for _, kind := range Kinds {
		d, err := s.flush(ctx, kind, now)
		if err != nil {
			s.log.Error("Security alert failed: " + err.Error())
			continue
		}
		if d != nil {
			s.mailDigest(ctx, d)
		}
	}
	// Old items go once an hour
	if now.Sub(s.cleaned) < time.Hour && !s.cleaned.After(now) {
		return
	}
	s.cleaned = now
	const old = ` FROM security_alert_items WHERE sent_ms IS NOT NULL AND sent_ms < ?`
	cutoff := now.Add(-keep).UnixMilli()
	// looked for on a read connection first: the delete would hold the
	// console's one write connection on SQLite while it scans
	if found, err := s.opts.DB.WorthWriting(ctx, `SELECT 1`+old+` LIMIT 1`, cutoff); err != nil || !found {
		if err != nil {
			s.log.Warn("Removing old security alert items failed:", err.Error())
		}
		return
	}
	if _, err := s.opts.DB.Exec(ctx, `DELETE`+old, cutoff); err != nil {
		s.log.Warn("Removing old security alert items failed:", err.Error())
	}
}

// scan notes the devices registered within DeviceLookback and the join
// requests that were not noted before, leaving out what came before
// Options.Since and the devices an admin approved.
func (s *Service) scan(ctx context.Context, now time.Time) {
	if s.opts.NewDevices != nil {
		since := now.Add(-DeviceLookback)
		if s.opts.Since.After(since) {
			since = s.opts.Since
		}
		devices, err := s.opts.NewDevices(ctx, since)
		if err != nil {
			s.log.Warn("Looking for new devices failed:", err.Error())
		}
		// A device of the last hour was noted within the last two, if at all
		s.noteNew(ctx, KindNewDevice, devices, now.Add(-2*DeviceLookback), func(it Item) bool {
			return s.opts.ApprovedJoin == nil || !s.opts.ApprovedJoin(ctx, it.Detail)
		})
		s.tell(ctx, KindNewDevice, now, nil, func(Item, time.Time) (bool, time.Duration) { return true, 0 })
	}
	if s.opts.JoinRequests != nil {
		requests, err := s.opts.JoinRequests(ctx)
		if err != nil {
			s.log.Warn("Looking for join requests failed:", err.Error())
		}
		s.noteNew(ctx, KindJoinRequest, requests, time.Time{}, func(it Item) bool {
			return it.At.IsZero() || !it.At.Before(s.opts.Since)
		})
		// a request that still waits, an hour after it was made
		waiting := map[string]time.Time{}
		keys := []string{}
		for _, it := range requests {
			waiting[it.Key] = it.At
			keys = append(keys, it.Key)
		}
		if err != nil {
			keys = nil
		}
		s.tell(ctx, KindJoinRequest, now, keys, func(it Item, created time.Time) (bool, time.Duration) {
			at, still := waiting[it.Key]
			if !still || err != nil {
				return false, 0
			}
			if at.IsZero() || at.After(created) {
				at = created
			}
			waited := now.Sub(at)
			return waited >= integrations.JoinRequestWaitingAfter, waited
		})
	}
}

// noteNew notes the items whose keys no item of the kind noted since a
// time has and that news keeps; the sweep finds the same devices and
// requests every minute, and writes only for the new ones.
func (s *Service) noteNew(ctx context.Context, kind string, items []Item, since time.Time, news func(Item) bool) {
	if len(items) == 0 {
		return
	}
	var sinceMS int64
	if !since.IsZero() {
		sinceMS = since.UnixMilli()
	}
	known := map[string]bool{}
	rows, err := s.opts.DB.Query(ctx, `SELECT item_key FROM security_alert_items WHERE kind = ? AND created_ms >= ?`, kind, sinceMS)
	if err != nil {
		s.log.Warn("Reading the security alert items failed:", err.Error())
		return
	}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			s.log.Warn("Reading the security alert items failed:", err.Error())
			return
		}
		known[key] = true
	}
	rows.Close()
	for _, it := range items {
		if known[it.Key] || !news(it) {
			continue
		}
		known[it.Key] = true
		if err := s.Note(ctx, kind, it); err != nil {
			s.log.Warn(err.Error())
		}
	}
}

// digest is the items of one kind sent at one time.
type digest struct {
	kind  string
	items []Item
	at    time.Time
}

// flush writes the digest of a kind when one is due: it marks the waiting
// items sent and writes the alert, in one transaction. On PostgreSQL the
// transaction holds a lock for the kind, so two instances never send the
// same items.
func (s *Service) flush(ctx context.Context, kind string, now time.Time) (*digest, error) {
	// Whether a digest is due is asked on a read connection first: items
	// wait for minutes to hours, the flush runs every minute for every
	// kind, and the transaction takes the console's one write connection on
	// SQLite. The transaction asks again.
	var firstMS int64
	err := s.opts.DB.QueryRow(ctx, `SELECT created_ms FROM security_alert_items WHERE kind = ? AND sent_ms IS NULL ORDER BY id LIMIT 1`, kind).Scan(&firstMS)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the security alert items: %w", err)
	}
	if due, err := dueAt(ctx, s.opts.DB, kind, firstMS, now); err != nil || now.Before(due) {
		return nil, err
	}
	var out *digest
	err = s.opts.DB.InTx(ctx, func(tx *store.Tx) error {
		if tx.Dialect() == store.Postgres {
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(?)", lockKey(kind)); err != nil {
				return fmt.Errorf("lock the security alerts: %w", err)
			}
		}
		rows, err := tx.Query(ctx, `SELECT id, item_key, label, detail, created_ms FROM security_alert_items
			WHERE kind = ? AND sent_ms IS NULL ORDER BY id`, kind)
		if err != nil {
			return fmt.Errorf("read the security alert items: %w", err)
		}
		var items []Item
		var lastID, firstMS int64
		for rows.Next() {
			var it Item
			var id, created int64
			if err := rows.Scan(&id, &it.Key, &it.Label, &it.Detail, &created); err != nil {
				rows.Close()
				return fmt.Errorf("read a security alert item: %w", err)
			}
			if len(items) == 0 {
				firstMS = created
			}
			items, lastID = append(items, it), id
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read the security alert items: %w", err)
		}
		if len(items) == 0 {
			return nil
		}

		if due, err := dueAt(ctx, tx, kind, firstMS, now); err != nil || now.Before(due) {
			return err
		}

		if _, err := tx.Exec(ctx, `UPDATE security_alert_items SET sent_ms = ? WHERE kind = ? AND sent_ms IS NULL AND id <= ?`,
			now.UnixMilli(), kind, lastID); err != nil {
			return fmt.Errorf("mark the security alert items sent: %w", err)
		}
		if err := s.writeAlert(ctx, tx, kind, items, now); err != nil {
			return err
		}
		out = &digest{kind: kind, items: items, at: now}
		return nil
	})
	return out, err
}

// dueAt is when the digest of a kind is due whose first waiting item came
// at firstMS: FirstDelay after it, and no sooner than the gap after the
// digests of the last 24 hours.
func dueAt(ctx context.Context, q store.Querier, kind string, firstMS int64, now time.Time) (time.Time, error) {
	var sent int64
	var last sql.NullInt64
	if err := q.QueryRow(ctx, `SELECT COUNT(DISTINCT sent_ms), MAX(sent_ms) FROM security_alert_items
		WHERE kind = ? AND sent_ms > ?`, kind, now.Add(-24*time.Hour).UnixMilli()).Scan(&sent, &last); err != nil {
		return time.Time{}, fmt.Errorf("read the last security alerts: %w", err)
	}
	due := time.UnixMilli(firstMS).Add(FirstDelay)
	if last.Valid {
		if next := time.UnixMilli(last.Int64).Add(gapAfter(sent)); next.After(due) {
			due = next
		}
	}
	return due, nil
}

// lockKey is the advisory lock of a kind's digests.
func lockKey(kind string) int64 {
	h := fnv.New64a()
	h.Write([]byte("neodesk security alerts\x00" + kind))
	return int64(h.Sum64())
}

// RuleTypes are the condition types of the rows in alert_rules the
// security alerts are written under, by kind (alerts.SecurityRuleTypes).
var RuleTypes = map[string]string{
	KindNewDevice:    alerts.RuleTypeNewDevice,
	KindJoinRequest:  alerts.RuleTypeJoinRequest,
	KindFailedSignIn: alerts.RuleTypeFailedSignIn,
	KindDetection:    alerts.RuleTypeDetection,
}

// severities are the severities of the kinds' alerts.
var severities = map[string]string{
	KindNewDevice:    "info",
	KindJoinRequest:  "warning",
	KindFailedSignIn: "warning",
	KindDetection:    "warning",
}

// texts returns the default language's texts; without any, keys.
func (s *Service) texts() brandmail.Translate {
	if s.opts.Texts != nil {
		if t, _ := s.opts.Texts(); t != nil {
			return t
		}
	}
	return func(key string, _ map[string]any) string { return key }
}

// writeAlert writes the digest to alert_history, in the console's default
// language, under the kind's row of alert_rules: an alert needs a rule,
// and the rule's name is what the Alerts tab shows. The row is made the
// first time, kept out of the rules list, and renamed when the default
// language changed.
func (s *Service) writeAlert(ctx context.Context, tx *store.Tx, kind string, items []Item, now time.Time) error {
	t := s.texts()
	name := t("security_alerts.rule_"+kind, nil)
	ruleID, err := ruleOf(ctx, tx, RuleTypes[kind], name, severities[kind])
	if err != nil {
		return err
	}
	message := t("security_alerts.message_"+kind, map[string]any{"count": len(items), "list": listText(t, kind, items)})
	// The Alerts tab writes it in the reader's language from this
	reading := alertreading.SecurityReading{About: kind, Count: len(items)}
	for _, it := range items[:min(len(items), MaxListed)] {
		if kind == KindDetection {
			reading.Items = append(reading.Items, alertreading.Detection(it.Detail, it.Label))
			continue
		}
		reading.Items = append(reading.Items, itemText(it))
	}
	_, err = alerts.CreateAlert(ctx, tx, alerts.NewAlert{
		RuleID:      jsbind.Number(float64(ruleID)),
		Severity:    jsbind.String(severities[kind]),
		Message:     jsbind.String(message),
		Reading:     reading.Store(),
		TriggeredAt: jsbind.String(now.UTC().Format("2006-01-02T15:04:05.000Z")),
	})
	return err
}

// ruleOf is the id of the row of alert_rules with the condition type,
// made when there is none. It is off: the alert engine never checks it.
func ruleOf(ctx context.Context, tx *store.Tx, conditionType, name, severity string) (int64, error) {
	var id sql.NullInt64
	if err := tx.QueryRow(ctx, `SELECT MIN(id) FROM alert_rules WHERE condition_type = ?`, conditionType).Scan(&id); err != nil {
		return 0, fmt.Errorf("read the security alert rule: %w", err)
	}
	if id.Valid {
		if _, err := tx.Exec(ctx, `UPDATE alert_rules SET name = ? WHERE id = ? AND name <> ?`, name, id.Int64, name); err != nil {
			return 0, fmt.Errorf("rename the security alert rule: %w", err)
		}
		return id.Int64, nil
	}
	newID, err := tx.Insert(ctx, `INSERT INTO alert_rules (name, description, enabled, condition_type, condition_op,
		condition_value, severity, cooldown_secs, notify_emails, created_by)
		VALUES (?, '', `+tx.Pick("0", "FALSE")+`, ?, 'gt', 0, ?, 300, '', 'system')`, name, conditionType, severity)
	if err != nil {
		return 0, fmt.Errorf("make the security alert rule: %w", err)
	}
	return newID, nil
}

// listText names the items for the alert in the console: up to MaxListed,
// then how many more.
func listText(t brandmail.Translate, kind string, items []Item) string {
	shown := items
	if len(shown) > MaxListed {
		shown = shown[:MaxListed]
	}
	parts := make([]string, len(shown))
	for i, it := range shown {
		parts[i] = itemText(it)
		if kind == KindDetection {
			parts[i] = detectionText(t, it)
		}
	}
	text := strings.Join(parts, ", ")
	if more := len(items) - len(shown); more > 0 {
		text += " " + t("security_alerts.more", map[string]any{"count": more})
	}
	return text
}

// itemText is one item in the console's list: "PC-07 (123456789)", an
// ID alone, "alice (12)".
func itemText(it Item) string {
	switch {
	case it.Label == "" || it.Label == it.Detail:
		return it.Detail
	case it.Detail == "":
		return it.Label
	}
	return it.Label + " (" + it.Detail + ")"
}

// DetectionItem is the item of a detection.
func DetectionItem(sec integrations.Security) Item {
	return Item{Key: sec.Key, Label: sec.Username, Detail: strings.TrimPrefix(string(sec.Type), "security."), At: sec.At}
}

// detectionText is a detection in words, in the reader's language.
func detectionText(t brandmail.Translate, it Item) string {
	return t("channels.msg.security_"+it.Detail, map[string]any{"subject": it.Label})
}
