package detections

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

var roles = map[string][]string{
	"viewer": {"device.view"},
	"helper": {"device.view", "device.edit"},
	"admin":  {"device.view", "device.edit", "server.config", "user.create"},
}

// site is a service on a database with the accounts olga (1) and max (2),
// a clock the test moves and what was told.
type site struct {
	*Service
	db    *store.DB
	at    time.Time
	told  []integrations.Security
	keys  map[string]bool
	alert int
	// failing makes the write of the next alert fail
	failing bool
}

func newSite(t *testing.T, db *store.DB) *site {
	t.Helper()
	ctx := context.Background()
	s := &site{db: db, keys: map[string]bool{}, at: time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)}
	exec(t, db, `CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT DEFAULT '')`)
	exec(t, db, `INSERT INTO users (id, username, password_hash, role) VALUES (1, 'olga', 'x', 'viewer'), (2, 'max', 'x', 'admin')`)
	if err := auditlog.Ensure(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := Ensure(ctx, db); err != nil {
		t.Fatal(err)
	}
	s.Service = s.instance()
	return s
}

// instance is one more console instance on the same database.
func (s *site) instance() *Service {
	return New(Options{
		DB: s.db,
		Emit: func(_ context.Context, _ *store.Tx, sec integrations.Security) (bool, error) {
			if s.failing {
				s.failing = false
				return false, errors.New("the database is busy")
			}
			if s.keys[sec.Key] {
				return false, nil
			}
			s.keys[sec.Key] = true
			s.told = append(s.told, sec)
			return true, nil
		},
		Alert: func(context.Context, integrations.Security) { s.alert++ },
		Permissions: func(_ context.Context, role string) (access.PermissionSet, error) {
			out := access.PermissionSet{}
			for _, p := range roles[role] {
				out[p] = struct{}{}
			}
			return out, nil
		},
		Now: func() time.Time { return s.at },
	})
}

func (s *site) wait(d time.Duration) { s.at = s.at.Add(d) }

// want checks what was told since the last call, and that the admins got
// an alert for each.
func (s *site) want(t *testing.T, when string, types ...integrations.Type) []integrations.Security {
	t.Helper()
	got := make([]string, len(s.told))
	for i, sec := range s.told {
		got[i] = string(sec.Type)
	}
	want := make([]string, len(types))
	for i, typ := range types {
		want[i] = string(typ)
	}
	if strings.Join(got, " ") != strings.Join(want, " ") || s.alert != len(types) {
		t.Fatalf("%s: told %+v with %d alerts, want %v", when, s.told, s.alert, want)
	}
	told := s.told
	s.told, s.alert = nil, 0
	return told
}

func exec(t *testing.T, db *store.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(context.Background(), q, args...); err != nil {
		t.Fatal(q, err)
	}
}

func TestARaisedRoleUsedAtOnce(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := newSite(t, db)

		s.PermissionUsed(ctx, 2, []string{"server.config"})
		s.want(t, "an admin whose role wasn't touched")

		s.RoleChanged(ctx, 1, "olga", "viewer", "helper")
		s.wait(time.Minute)
		s.RoleChanged(ctx, 1, "olga", "helper", "admin")
		s.PermissionUsed(ctx, 1, []string{"device.view", "user.create"})
		s.want(t, "a route the old role reached too")
		s.wait(time.Minute)
		// the second raise keeps the role from before both
		s.instance().PermissionUsed(ctx, 1, []string{"device.edit"})
		sec := s.want(t, "a new permission on another instance", integrations.SecurityRaisedRoleUsed)[0]
		if sec.UserID != 1 || sec.Username != "olga" || sec.FromRole != "viewer" || sec.ToRole != "admin" || sec.Reason != "device.edit" {
			t.Fatalf("told %+v", sec)
		}
		s.PermissionUsed(ctx, 1, []string{"server.config"})
		s.wait(time.Minute)
		s.PermissionUsed(ctx, 1, []string{"server.config"})
		s.want(t, "the same raise again")

		s.RoleChanged(ctx, 1, "olga", "viewer", "admin")
		s.wait(16 * time.Minute)
		s.PermissionUsed(ctx, 1, []string{"server.config"})
		s.want(t, "a quarter of an hour later")

		s.RoleChanged(ctx, 1, "olga", "viewer", "admin")
		s.RoleChanged(ctx, 1, "olga", "admin", "viewer")
		s.wait(time.Minute)
		s.PermissionUsed(ctx, 1, []string{"server.config"})
		s.want(t, "a role taken back")

		off := Defaults
		off.RoleMinutes = 0
		if err := Save(ctx, db, off); err != nil {
			t.Fatal(err)
		}
		s.RoleChanged(ctx, 1, "olga", "viewer", "admin")
		s.wait(time.Minute)
		s.PermissionUsed(ctx, 1, []string{"server.config"})
		s.want(t, "switched off")
	})
}

func TestASweepOfSessions(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := newSite(t, db)
		// A day of support: a session every five minutes, and twenty to
		// the same device
		for i := range 40 {
			s.SessionStarted(ctx, "max", fmt.Sprintf("day-%d", i), s.at)
			s.wait(5 * time.Minute)
		}
		for range 20 {
			s.SessionStarted(ctx, "max", "one", s.at)
		}
		s.SessionStarted(ctx, "", "nobody", s.at)
		s.want(t, "ordinary support")

		for i := range 19 {
			s.SessionStarted(ctx, "olga", fmt.Sprintf("d%d", i), s.at)
			s.wait(30 * time.Second)
		}
		s.want(t, "19 devices")
		s.SessionStarted(ctx, "olga", "d19", s.at)
		sec := s.want(t, "20 devices", integrations.SecuritySessionSweep)[0]
		if sec.UserID != 1 || sec.Count != 20 || sec.Minutes != 15 {
			t.Fatalf("told %+v", sec)
		}
		for i := range 100 {
			s.SessionStarted(ctx, "olga", fmt.Sprintf("e%d", i), s.at)
			s.wait(30 * time.Second)
		}
		s.want(t, "it goes on for 50 minutes")
		for i := range 30 {
			s.SessionStarted(ctx, "olga", fmt.Sprintf("f%d", i), s.at)
			s.wait(30 * time.Second)
		}
		s.want(t, "it goes on for more than an hour", integrations.SecuritySessionSweep)
	})
}

func TestAFirstFleetTaskToManyDevices(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := newSite(t, db)
		s.FleetTaskStarted(ctx, "schedule:olga", FleetTask{"1", "Nightly", 400})
		s.want(t, "a schedule's run")
		s.FleetTaskStarted(ctx, "olga", FleetTask{"2", "Clean up", 25})
		sec := s.want(t, "olga's first", integrations.SecurityFirstFleetTask)[0]
		if sec.UserID != 1 || sec.TaskID != "2" || sec.Task != "Clean up" || sec.Count != 25 {
			t.Fatalf("told %+v", sec)
		}
		s.FleetTaskStarted(ctx, "olga", FleetTask{"3", "Clean up", 400})
		s.FleetTaskStarted(ctx, "max", FleetTask{"4", "Trial", 2})
		s.FleetTaskStarted(ctx, "max", FleetTask{"4", "Trial", 400})
		s.want(t, "a second task, and one tried on two devices first")
	})
}

// An update tells nothing about the accounts that worked with fleet tasks
// before it.
func TestAccountsWithFleetTasksBeforeTheUpdate(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		exec(t, db, `DROP TABLE IF EXISTS security_detection_marks`)
		exec(t, db, `DROP TABLE IF EXISTS fleet_tasks`)
		exec(t, db, `CREATE TABLE fleet_tasks (id TEXT, created_by TEXT, updated_by TEXT)`)
		exec(t, db, `INSERT INTO fleet_tasks VALUES ('1', 'max', 'max')`)
		s := newSite(t, db)
		s.FleetTaskStarted(context.Background(), "max", FleetTask{"5", "Patch", 400})
		s.want(t, "max has run them for years")
		s.FleetTaskStarted(context.Background(), "olga", FleetTask{"6", "Patch", 400})
		s.want(t, "olga hasn't", integrations.SecurityFirstFleetTask)
	})
}

func TestABreakOfTheAuditChain(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := newSite(t, db)
		log := auditlog.New(db)
		write := func(details string) {
			t.Helper()
			if err := log.Write(ctx, 0, "test_action", details, ""); err != nil {
				t.Fatal(err)
			}
		}
		for _, d := range []string{"one", "two", "three"} {
			write(d)
		}
		s.CheckChain(ctx)
		s.wait(2 * time.Hour)
		write("four")
		s.CheckChain(ctx)
		s.want(t, "a log that grows")

		// the end cut off: the chain of what is left is whole
		exec(t, db, `DELETE FROM audit_log WHERE details = 'four'`)
		s.CheckChain(ctx)
		s.want(t, "within the hour")
		s.wait(time.Hour)
		s.CheckChain(ctx)
		if sec := s.want(t, "went back", integrations.SecurityAuditChainBroken)[0]; sec.Reason != "went_back" {
			t.Fatalf("told %+v", sec)
		}
		s.wait(time.Hour)
		s.CheckChain(ctx)
		s.want(t, "told once")

		// an entry in the middle changed: found by the daily check, told
		// once however often it is found
		exec(t, db, `UPDATE audit_log SET details = 'nothing' WHERE details = 'two'`)
		s.wait(24 * time.Hour)
		s.CheckChain(ctx)
		if sec := s.want(t, "changed", integrations.SecurityAuditChainBroken)[0]; sec.Reason != "changed" || sec.Seq == 0 {
			t.Fatalf("told %+v", sec)
		}
		s.wait(24 * time.Hour)
		s.CheckChain(ctx)
		s.want(t, "found again")
	})
}

// Each break after another end is told, also one at an entry told before.
func TestEachBreakOfTheAuditChainIsTold(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := newSite(t, db)
		log := auditlog.New(db)
		write := func(details string) {
			t.Helper()
			if err := log.Write(ctx, 0, "test_action", details, ""); err != nil {
				t.Fatal(err)
			}
		}
		look := func() {
			s.wait(time.Hour)
			s.CheckChain(ctx)
		}
		write("one")
		write("two")
		for range 2 {
			write("three")
			look()
			s.want(t, "a log that grows")
			exec(t, db, `DELETE FROM audit_log WHERE details = 'three'`)
			look()
			if sec := s.want(t, "went back", integrations.SecurityAuditChainBroken)[0]; sec.Reason != "went_back" {
				t.Fatalf("told %+v", sec)
			}
		}
		// The last entry replaced by another one
		for _, d := range []string{"four", "five"} {
			exec(t, db, `DELETE FROM audit_log WHERE details IN ('two', 'four')`)
			write(d)
			look()
			if sec := s.want(t, "changed", integrations.SecurityAuditChainBroken)[0]; sec.Reason != "changed" {
				t.Fatalf("told %+v", sec)
			}
		}
	})
}

// An alert about the chain that couldn't be saved is told by the next look.
func TestABreakIsToldAfterAFailedWrite(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := newSite(t, db)
		log := auditlog.New(db)
		for _, d := range []string{"one", "two", "three"} {
			if err := log.Write(ctx, 0, "test_action", d, ""); err != nil {
				t.Fatal(err)
			}
		}
		s.CheckChain(ctx)
		exec(t, db, `DELETE FROM audit_log WHERE details = 'three'`)
		s.wait(time.Hour)
		s.failing = true
		s.CheckChain(ctx)
		s.want(t, "the write failed")
		s.wait(time.Minute)
		s.CheckChain(ctx)
		if sec := s.want(t, "went back", integrations.SecurityAuditChainBroken)[0]; sec.Reason != "went_back" {
			t.Fatalf("told %+v", sec)
		}

		// The daily check of the whole chain
		exec(t, db, `UPDATE audit_log SET details = 'nothing' WHERE details = 'one'`)
		s.wait(24 * time.Hour)
		s.failing = true
		s.CheckChain(ctx)
		s.want(t, "the write failed")
		s.wait(time.Minute)
		s.CheckChain(ctx)
		if sec := s.want(t, "changed", integrations.SecurityAuditChainBroken)[0]; sec.Reason != "changed" {
			t.Fatalf("told %+v", sec)
		}
		s.wait(time.Hour)
		s.CheckChain(ctx)
		s.want(t, "told once")
	})
}

func TestOldMarksAreForgotten(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := newSite(t, db)
		s.SessionStarted(ctx, "olga", "d1", s.at)
		s.RoleChanged(ctx, 1, "olga", "viewer", "admin")
		s.FleetTaskStarted(ctx, "olga", FleetTask{"1", "Trial", 1})
		s.FleetTaskStarted(ctx, "max", FleetTask{"1", "Trial", 1})
		s.wait(26 * time.Hour)
		exec(t, db, `DELETE FROM users WHERE id = 1`)
		s.forget(ctx, s.at)
		var left int
		var kind, subject string
		if err := db.QueryRow(ctx, `SELECT COUNT(*), MIN(kind), MIN(subject) FROM security_detection_marks`).Scan(&left, &kind, &subject); err != nil {
			t.Fatal(err)
		}
		if left != 1 || kind != "fleet" || subject != "2" {
			t.Fatalf("%d marks left (%s of %s), want max's fleet task", left, kind, subject)
		}
	})
}
