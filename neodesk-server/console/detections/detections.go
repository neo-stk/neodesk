// Package detections notices what takes a memory to notice, and what a
// SIEM's rules therefore can't: a raised role that is used at once, an
// operator who opens sessions to many devices in a short time, an account
// whose first fleet task goes to many devices, and an audit log whose
// hash chain is broken or went backwards. Each becomes one security.*
// event for the integrations and an item of the security alerts, which
// the admins get as a digest.
//
// The thresholds are settings (Settings, server_config key
// security_detections). They are chosen so that ordinary administration
// says nothing; a threshold of 0 switches its detection off.
//
// What was seen is in security_detection_marks, shared by the instances of
// a cluster and kept over a restart:
//
//	role     subject account     a raised role, until it is used or
//	                             RoleMinutes passed; data is raise
//	session  subject account,    the last session of the account to the
//	         item device         device, kept a day
//	sweep    subject account     when the account's last sweep was told
//	fleet    subject account     the account has started a fleet task
//	chain    subject head        the end of the audit log as last seen;
//	                             data is auditlog.Link
//	chain    subject checked     when the whole chain was last checked
//
// An event and the mark that keeps it from being told again go in one
// transaction, so two instances that notice the same tell it once.
package detections

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// SettingsKey is the server_config key of the thresholds.
const SettingsKey = "security_detections"

// Settings are the thresholds. 0 minutes or devices, or false, switches a
// detection off.
type Settings struct {
	// RoleMinutes is how long after a role was raised its use is told.
	RoleMinutes int `json:"raised_role_minutes"`
	// SweepDevices different devices within SweepMinutes are a sweep.
	SweepDevices int `json:"sweep_device_count"`
	SweepMinutes int `json:"sweep_minutes"`
	// FleetDevices is how many devices an account's first fleet task goes
	// to before it is told.
	FleetDevices int `json:"first_fleet_task_device_count"`
	// AuditChain checks the audit log's hash chain every day, and every
	// hour that it didn't go backwards.
	AuditChain bool `json:"audit_chain"`
}

// Defaults are the thresholds nobody changed.
var Defaults = Settings{RoleMinutes: 15, SweepDevices: 20, SweepMinutes: 15, FleetDevices: 25, AuditChain: true}

// The largest thresholds.
const (
	MaxMinutes = 1440
	MaxDevices = 10000
)

// ErrRange refuses a threshold outside its range.
var ErrRange = errors.New("a detection's minutes are 0 to 1440 (a sweep's 1 to 1440), its devices 0 to 10000")

func (s Settings) check() error {
	if s.RoleMinutes < 0 || s.RoleMinutes > MaxMinutes || s.SweepMinutes < 1 || s.SweepMinutes > MaxMinutes ||
		s.SweepDevices < 0 || s.SweepDevices > MaxDevices || s.FleetDevices < 0 || s.FleetDevices > MaxDevices {
		return ErrRange
	}
	return nil
}

// SettingsOf reads the thresholds; Defaults for what isn't saved.
func SettingsOf(ctx context.Context, q store.Querier) Settings {
	out := Defaults
	var raw string
	if q.QueryRow(ctx, `SELECT value FROM server_config WHERE key = ?`, SettingsKey).Scan(&raw) != nil {
		return out
	}
	if json.Unmarshal([]byte(raw), &out) != nil || out.check() != nil {
		return Defaults
	}
	return out
}

// Save saves the thresholds.
func Save(ctx context.Context, db *store.DB, s Settings) error {
	if err := s.check(); err != nil {
		return err
	}
	raw, _ := json.Marshal(s)
	_, err := db.Exec(ctx, `INSERT INTO server_config (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`,
		SettingsKey, string(raw))
	return err
}

const (
	// sweepAgain is how long an account's sweep that goes on is told once.
	sweepAgain = time.Hour
	// headEvery and chainEvery are how often the end of the audit log is
	// looked at and the whole chain checked.
	headEvery  = time.Hour
	chainEvery = 24 * time.Hour
	// raisesFor is how long the raised roles are answered from memory.
	raisesFor = 10 * time.Second
)

// Options are what a Service works with.
type Options struct {
	DB *store.DB
	// Emit queues a security event in tx; false when it was queued before.
	Emit func(ctx context.Context, tx *store.Tx, sec integrations.Security) (bool, error)
	// Alert notes an event for the admins' security alerts.
	Alert func(ctx context.Context, sec integrations.Security)
	// Permissions are what a role may do.
	Permissions func(ctx context.Context, role string) (access.PermissionSet, error)
	// Lease reports whether this instance runs the checks of Run; nil
	// always does.
	Lease func() bool
	// Warn logs what failed.
	Warn func(args ...any)
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// Service notices. A nil Service notices nothing. It is safe for
// concurrent use.
type Service struct {
	o Options

	mu       sync.Mutex
	raises   map[int64]raise
	raisesAt time.Time
}

// New returns a service. It starts nothing.
func New(o Options) *Service {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Warn == nil {
		o.Warn = func(...any) {}
	}
	return &Service{o: o}
}

var tables = []struct{ sqlite, postgres string }{
	{`CREATE TABLE IF NOT EXISTS security_detection_marks (
			kind TEXT NOT NULL,
			subject TEXT NOT NULL,
			item TEXT NOT NULL DEFAULT '',
			at_ms INTEGER NOT NULL,
			data TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (kind, subject, item)
		)`,
		`CREATE TABLE IF NOT EXISTS security_detection_marks (
			kind TEXT NOT NULL,
			subject TEXT NOT NULL,
			item TEXT NOT NULL DEFAULT '',
			at_ms BIGINT NOT NULL,
			data TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (kind, subject, item)
		)`},
	{`CREATE INDEX IF NOT EXISTS idx_security_detection_marks_at ON security_detection_marks(kind, at_ms)`,
		`CREATE INDEX IF NOT EXISTS idx_security_detection_marks_at ON security_detection_marks(kind, at_ms)`},
}

// Ensure creates the table. On a database that has none yet, the accounts
// that made or changed a fleet task before count as having started one, so
// an update tells nothing about them.
func Ensure(ctx context.Context, db *store.DB) error {
	var there bool
	if err := db.QueryRow(ctx, db.Pick(
		`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'security_detection_marks')`,
		`SELECT to_regclass('security_detection_marks') IS NOT NULL`)).Scan(&there); err != nil {
		return fmt.Errorf("security detections: %w", err)
	}
	for _, t := range tables {
		if _, err := db.Exec(ctx, db.Pick(t.sqlite, t.postgres)); err != nil {
			return fmt.Errorf("security detections: %w", err)
		}
	}
	if !there {
		// without the fleet's tables there is nobody to remember
		_, _ = db.Exec(ctx, `INSERT INTO security_detection_marks (kind, subject, at_ms)
			SELECT 'fleet', CAST(u.id AS TEXT), 0 FROM users u WHERE EXISTS (SELECT 1 FROM fleet_tasks t WHERE t.created_by = u.username OR t.updated_by = u.username)
			ON CONFLICT DO NOTHING`)
	}
	return nil
}

func subjectOf(id int64) string { return strconv.FormatInt(id, 10) }

// mark writes a mark's time and data.
func mark(ctx context.Context, q store.Querier, kind, subject, item string, at time.Time, data string) error {
	_, err := q.Exec(ctx, `INSERT INTO security_detection_marks (kind, subject, item, at_ms, data) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (kind, subject, item) DO UPDATE SET at_ms = excluded.at_ms, data = excluded.data`, kind, subject, item, at.UnixMilli(), data)
	return err
}

// account is the account of a user name, 0 for none (a schedule, a name
// of the server's own, an account that is gone).
func (s *Service) account(ctx context.Context, name string) int64 {
	var id int64
	if name == "" || s.o.DB.QueryRow(ctx, `SELECT id FROM users WHERE username = ?`, name).Scan(&id) != nil {
		return 0
	}
	return id
}

// tell runs take in a transaction and, when it says so, queues sec with
// it; the alert is noted once both are written.
func (s *Service) tell(ctx context.Context, sec integrations.Security, take func(tx *store.Tx) (bool, error)) {
	queued := false
	err := s.o.DB.InTx(ctx, func(tx *store.Tx) error {
		queued = false
		ok, err := take(tx)
		if err != nil || !ok {
			return err
		}
		queued, err = s.o.Emit(ctx, tx, sec)
		return err
	})
	if err != nil {
		s.o.Warn("Security detection "+string(sec.Type)+" not told:", err.Error())
		return
	}
	if queued && s.o.Alert != nil {
		s.o.Alert(ctx, sec)
	}
}

// changed reports whether a write changed a row.
func changed(res sql.Result, err error) (bool, error) {
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ---- a raised role used

// raise is a raised role that wasn't used yet.
type raise struct {
	Name string `json:"name"`
	From string `json:"from"`
	To   string `json:"to"`
	// Before are the permissions of the old role
	Before []string `json:"before"`
	AtMS   int64    `json:"at_ms"`
}

// RoleChanged takes a changed role of an account. One that adds no
// permission is no raise. A second raise soon after the first keeps the
// role from before both.
func (s *Service) RoleChanged(ctx context.Context, id int64, name, from, to string) {
	if s == nil || id == 0 || from == to {
		return
	}
	settings := SettingsOf(ctx, s.o.DB)
	if settings.RoleMinutes == 0 {
		return
	}
	now := s.o.Now()
	if last, ok := s.pending(ctx, id); ok && now.UnixMilli()-last.AtMS <= int64(settings.RoleMinutes)*60_000 {
		from = last.From
	}
	before, err := s.o.Permissions(ctx, from)
	if err != nil {
		s.o.Warn("The permissions of a role can't be read:", err.Error())
		return
	}
	after, err := s.o.Permissions(ctx, to)
	if err != nil {
		s.o.Warn("The permissions of a role can't be read:", err.Error())
		return
	}
	r := raise{Name: name, From: from, To: to, AtMS: now.UnixMilli(), Before: []string{}}
	raised := false
	for p := range after {
		raised = raised || !before.Has(p)
	}
	for p := range before {
		r.Before = append(r.Before, p)
	}
	if raised {
		raw, _ := json.Marshal(r)
		err = mark(ctx, s.o.DB, "role", subjectOf(id), "", now, string(raw))
	} else {
		_, err = s.o.DB.Exec(ctx, `DELETE FROM security_detection_marks WHERE kind = 'role' AND subject = ?`, subjectOf(id))
	}
	if err != nil {
		s.o.Warn("A changed role can't be noted:", err.Error())
	}
	s.mu.Lock()
	s.raisesAt = time.Time{}
	s.mu.Unlock()
}

// pending is the raise of an account that wasn't used yet, read from the
// database at most every raisesFor.
func (s *Service) pending(ctx context.Context, id int64) (raise, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now := s.o.Now(); s.raises == nil || now.Sub(s.raisesAt) >= raisesFor || now.Before(s.raisesAt) {
		rows, err := s.o.DB.Query(ctx, `SELECT subject, data FROM security_detection_marks WHERE kind = 'role' AND at_ms > ?`,
			now.Add(-MaxMinutes*time.Minute).UnixMilli())
		if err != nil {
			return raise{}, false
		}
		defer rows.Close()
		raises := map[int64]raise{}
		for rows.Next() {
			var subject, data string
			var r raise
			if rows.Scan(&subject, &data) != nil || json.Unmarshal([]byte(data), &r) != nil {
				continue
			}
			if n, err := strconv.ParseInt(subject, 10, 64); err == nil {
				raises[n] = r
			}
		}
		if rows.Err() != nil {
			return raise{}, false
		}
		s.raises, s.raisesAt = raises, now
	}
	r, ok := s.raises[id]
	return r, ok
}

// PermissionUsed takes a change an account made through a route that asks
// for one of permissions. It is told when the account's role was raised
// within RoleMinutes and the old role had none of them, once per raise.
func (s *Service) PermissionUsed(ctx context.Context, id int64, permissions []string) {
	if s == nil || id == 0 || len(permissions) == 0 {
		return
	}
	r, ok := s.pending(ctx, id)
	if !ok {
		return
	}
	for _, p := range permissions {
		for _, had := range r.Before {
			if p == had {
				return
			}
		}
	}
	settings := SettingsOf(ctx, s.o.DB)
	if settings.RoleMinutes == 0 || s.o.Now().UnixMilli()-r.AtMS > int64(settings.RoleMinutes)*60_000 {
		return
	}
	s.tell(ctx, integrations.Security{Type: integrations.SecurityRaisedRoleUsed, UserID: id, Username: r.Name, FromRole: r.From, ToRole: r.To,
		Reason: permissions[0], Subject: r.Name, At: s.o.Now(), Key: fmt.Sprintf("%s:%d:%d", integrations.SecurityRaisedRoleUsed, id, r.AtMS)},
		func(tx *store.Tx) (bool, error) {
			return changed(tx.Exec(ctx, `DELETE FROM security_detection_marks WHERE kind = 'role' AND subject = ?`, subjectOf(id)))
		})
	s.mu.Lock()
	delete(s.raises, id)
	s.mu.Unlock()
}

// ---- a sweep of sessions

// SessionStarted takes the start of a remote session an account opened to
// a device.
func (s *Service) SessionStarted(ctx context.Context, username, device string, at time.Time) {
	if s == nil || username == "" || device == "" {
		return
	}
	settings := SettingsOf(ctx, s.o.DB)
	if settings.SweepDevices == 0 {
		return
	}
	id := s.account(ctx, username)
	if id == 0 {
		return
	}
	subject, window := subjectOf(id), time.Duration(settings.SweepMinutes)*time.Minute
	if err := mark(ctx, s.o.DB, "session", subject, device, at, ""); err != nil {
		s.o.Warn("A session can't be noted:", err.Error())
		return
	}
	var devices int64
	if err := s.o.DB.QueryRow(ctx, `SELECT COUNT(*) FROM security_detection_marks WHERE kind = 'session' AND subject = ? AND at_ms > ? AND at_ms <= ?`,
		subject, at.Add(-window).UnixMilli(), at.UnixMilli()).Scan(&devices); err != nil || devices < int64(settings.SweepDevices) {
		return
	}
	s.tell(ctx, integrations.Security{Type: integrations.SecuritySessionSweep, UserID: id, Username: username, Subject: username, Reason: "many_devices",
		Count: devices, Minutes: int64(settings.SweepMinutes), At: at, Key: fmt.Sprintf("%s:%d:%d", integrations.SecuritySessionSweep, id, at.UnixMilli())},
		func(tx *store.Tx) (bool, error) {
			// Told once while it goes on, again after sweepAgain
			return changed(tx.Exec(ctx, `INSERT INTO security_detection_marks (kind, subject, at_ms) VALUES ('sweep', ?, ?)
				ON CONFLICT (kind, subject, item) DO UPDATE SET at_ms = excluded.at_ms WHERE security_detection_marks.at_ms <= ?`,
				subject, at.UnixMilli(), at.Add(-max(window, sweepAgain)).UnixMilli()))
		})
}

// ---- a first fleet task

// FleetTask is a fleet task that started.
type FleetTask struct {
	ID, Name string
	Devices  int64
}

// FleetTaskStarted takes a fleet task an account started. A schedule's
// run ("schedule:<owner>") is nobody's start.
func (s *Service) FleetTaskStarted(ctx context.Context, username string, task FleetTask) {
	if s == nil {
		return
	}
	id := s.account(ctx, username)
	if id == 0 {
		return
	}
	settings, now := SettingsOf(ctx, s.o.DB), s.o.Now()
	first := func(q store.Querier) (bool, error) {
		return changed(q.Exec(ctx, `INSERT INTO security_detection_marks (kind, subject, at_ms) VALUES ('fleet', ?, ?) ON CONFLICT DO NOTHING`,
			subjectOf(id), now.UnixMilli()))
	}
	if settings.FleetDevices == 0 || task.Devices < int64(settings.FleetDevices) {
		if _, err := first(s.o.DB); err != nil {
			s.o.Warn("A fleet task's start can't be noted:", err.Error())
		}
		return
	}
	s.tell(ctx, integrations.Security{Type: integrations.SecurityFirstFleetTask, UserID: id, Username: username, Subject: username, Reason: "first_task",
		TaskID: task.ID, Task: task.Name, Count: task.Devices, At: now, Key: fmt.Sprintf("%s:%d:%s", integrations.SecurityFirstFleetTask, id, task.ID)},
		func(tx *store.Tx) (bool, error) { return first(tx) })
}

// ---- the audit log's chain

// CheckChain looks whether the end of the audit log went backwards since
// the last look, and once a day checks the whole chain.
func (s *Service) CheckChain(ctx context.Context) {
	if s == nil || !SettingsOf(ctx, s.o.DB).AuditChain {
		return
	}
	now := s.o.Now()
	var seen auditlog.Link
	var raw string
	var at int64
	err := s.o.DB.QueryRow(ctx, `SELECT at_ms, data FROM security_detection_marks WHERE kind = 'chain' AND subject = 'head'`).Scan(&at, &raw)
	if err == nil {
		_ = json.Unmarshal([]byte(raw), &seen)
	} else if !errors.Is(err, sql.ErrNoRows) {
		s.o.Warn("The last end of the audit log can't be read:", err.Error())
		return
	}
	if now.Sub(time.UnixMilli(at)) >= headEvery || now.UnixMilli() < at {
		s.checkHead(ctx, now, seen)
	}
	var checked int64
	if err := s.o.DB.QueryRow(ctx, `SELECT at_ms FROM security_detection_marks WHERE kind = 'chain' AND subject = 'checked'`).Scan(&checked); err != nil &&
		!errors.Is(err, sql.ErrNoRows) {
		return
	}
	if now.Sub(time.UnixMilli(checked)) < chainEvery && now.UnixMilli() >= checked {
		return
	}
	rep, err := auditlog.Verify(ctx, s.o.DB)
	if errors.Is(err, auditlog.ErrNotChained) {
		return
	}
	if err != nil {
		s.o.Warn("The audit log's chain can't be checked:", err.Error())
		return
	}
	noted := func(q store.Querier) error { return mark(ctx, q, "chain", "checked", "", now, "") }
	if rep.Problem != nil {
		// The same break is found every day and told once
		s.chainBroken(ctx, rep.Problem.Reason, rep.Problem.Seq, "", noted)
	} else if err := noted(s.o.DB); err != nil {
		s.o.Warn("The check of the audit log can't be noted:", err.Error())
	}
}

// checkHead compares the end of the log with the one last seen: the log
// only grows, and the entry seen last stays what it was until the
// retention deletes it. The new end is noted with the alert, if there is
// one: when either can't be written, the next look compares with the same
// end again.
func (s *Service) checkHead(ctx context.Context, now time.Time, seen auditlog.Link) {
	head, err := auditlog.Head(ctx, s.o.DB)
	if err != nil {
		return // a log without a chain
	}
	raw, _ := json.Marshal(head)
	noted := func(q store.Querier) error { return mark(ctx, q, "chain", "head", "", now, string(raw)) }
	// Each break after another end is one of its own
	since := fmt.Sprintf(":%d:%s", seen.Seq, seen.Hash)
	switch {
	case head.Seq < seen.Seq:
		s.chainBroken(ctx, "went_back", head.Seq, since, noted)
		return
	case seen.Seq > 0:
		var hash string
		err := s.o.DB.QueryRow(ctx, `SELECT COALESCE(entry_hash, '') FROM audit_log WHERE chain_seq = ?`, seen.Seq).Scan(&hash)
		switch {
		case err == nil && hash != seen.Hash:
			s.chainBroken(ctx, "changed", seen.Seq, since, noted)
			return
		case err != nil && !errors.Is(err, sql.ErrNoRows):
			s.o.Warn("The audit log's entry seen last can't be read:", err.Error())
			return
		}
	}
	if err := noted(s.o.DB); err != nil {
		s.o.Warn("The end of the audit log can't be noted:", err.Error())
	}
}

// chainBroken tells that the chain is broken and notes what was looked at
// (noted) with it, both or neither. It is told once per reason, entry and
// since.
func (s *Service) chainBroken(ctx context.Context, reason string, seq int64, since string, noted func(q store.Querier) error) {
	s.tell(ctx, integrations.Security{Type: integrations.SecurityAuditChainBroken, Reason: reason, Seq: seq, At: s.o.Now(),
		Key: fmt.Sprintf("%s:%d:%s%s", integrations.SecurityAuditChainBroken, seq, reason, since)},
		func(tx *store.Tx) (bool, error) { return true, noted(tx) })
}

// Run checks the audit log and forgets old marks, every minute until ctx
// ends, on the instance that holds the lease.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	var cleaned time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if s.o.Lease != nil && !s.o.Lease() {
			continue
		}
		s.CheckChain(ctx)
		if now := s.o.Now(); now.Sub(cleaned) >= time.Hour {
			cleaned = now
			s.forget(ctx, now)
		}
	}
}

// forget deletes the marks that say nothing any more, and those of
// accounts that are gone.
func (s *Service) forget(ctx context.Context, now time.Time) {
	const old = ` FROM security_detection_marks WHERE (kind IN ('role', 'session', 'sweep') AND at_ms < ?)
		OR (kind = 'fleet' AND NOT EXISTS (SELECT 1 FROM users u WHERE CAST(u.id AS TEXT) = security_detection_marks.subject))`
	cutoff := now.Add(-(MaxMinutes*time.Minute + sweepAgain)).UnixMilli()
	if found, err := s.o.DB.WorthWriting(ctx, `SELECT 1`+old+` LIMIT 1`, cutoff); err != nil || !found {
		return
	}
	if _, err := s.o.DB.Exec(ctx, `DELETE`+old, cutoff); err != nil {
		s.o.Warn("Old detection marks can't be deleted:", err.Error())
	}
}
