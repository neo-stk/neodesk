package integrations

import (
	"context"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/auditlog"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// unreadable makes every read of a table that looks at column fail, and
// returns what puts the table back. other is the table's other column.
func unreadable(t *testing.T, db *store.DB, table, column, other string) (repair func()) {
	t.Helper()
	zero := `(length(` + column + `) - length(` + column + `))`
	mustExec(t, db, `ALTER TABLE `+table+` RENAME TO kept_`+table)
	mustExec(t, db, `CREATE VIEW `+table+` AS SELECT `+other+`, CAST(`+db.Pick(`abs(`+zero+` - 9223372036854775807 - 1)`, `1 / `+zero)+
		` AS TEXT) AS `+column+` FROM kept_`+table)
	return func() {
		mustExec(t, db, `DROP VIEW `+table)
		mustExec(t, db, `ALTER TABLE kept_`+table+` RENAME TO `+table)
	}
}

// An event for the channel of a device group waits while the group's
// devices can't be read, and goes out once they can.
func TestAnEventWaitsUntilTheGroupCanBeRead(t *testing.T) {
	eachWithServer(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		s := newService(t, db, c, &audit{})
		group, err := db.Insert(ctx, `INSERT INTO device_groups (guid, name, note) VALUES ('g1', 'Lab', '')`)
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, `INSERT INTO device_group_members (device_group_id, peer_id) VALUES (?, 'D1')`, group)
		got := newReceiver(t, 200)
		if _, _, err := s.Create(ctx, Input{Kind: KindWebhook, Name: new("Lab"), URL: new(got.srv.URL), Events: &[]Type{DeviceOffline},
			ScopeType: new(ScopeDeviceGroup), ScopeID: new(itoa(group))}, "a"); err != nil {
			t.Fatal(err)
		}
		repair := unreadable(t, db, "device_group_members", "peer_id", "device_group_id")
		s.Emit(ctx, Event{Type: DeviceOffline, Device: &Device{ID: "D1"}})
		step(s)
		if n := got.count(); n != 0 {
			t.Fatalf("sent %d times without knowing the group", n)
		}
		repair()
		c.add(claimStale + time.Second)
		step(s)
		step(s)
		if n := got.count(); n != 1 {
			t.Errorf("sent %d times once the group could be read, want once", n)
		}
	})
}

// An event whose device's organizations can't be read goes to the targets
// of the whole console; a caller that tries again queues it then.
func TestAnEventWhoseOrganizationsCantBeRead(t *testing.T) {
	eachWithServer(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := newService(t, db, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		mustExec(t, db, `INSERT INTO organizations (id, name, slug) VALUES ('org1', 'Org 1', 'org1')`)
		mustExec(t, db, `CREATE TABLE IF NOT EXISTS org_devices (org_id TEXT NOT NULL, device_id TEXT NOT NULL)`)
		mustExec(t, db, `INSERT INTO org_devices (org_id, device_id) VALUES ('org1', 'D1')`)
		all, org := newReceiver(t, 200), newReceiver(t, 200)
		webhook(t, s, all.srv.URL, DeviceOffline)
		if _, _, err := s.Create(ctx, Input{Kind: KindWebhook, Name: new("Org 1"), URL: new(org.srv.URL), Events: &[]Type{DeviceOffline},
			ScopeType: new(ScopeOrganization), ScopeID: new("org1")}, "a"); err != nil {
			t.Fatal(err)
		}
		repair := unreadable(t, db, "org_devices", "device_id", "org_id")
		ev := Event{Type: DeviceOffline, Device: &Device{ID: "D1"}}
		if err := s.EmitChecked(ctx, ev); err == nil {
			t.Error("an event without its organizations counts as queued")
		}
		s.Emit(ctx, ev)
		step(s)
		step(s)
		if all.count() != 1 || org.count() != 0 {
			t.Errorf("unreadable: the whole console's target got %d, the organization's %d, want 1 and 0", all.count(), org.count())
		}
		repair()
		if err := s.EmitChecked(ctx, ev); err != nil {
			t.Error(err)
		}
		step(s)
		step(s)
		if all.count() != 2 || org.count() != 1 {
			t.Errorf("readable: the whole console's target got %d, the organization's %d, want 2 and 1", all.count(), org.count())
		}
	})
}

// A delivery of what came from Wazuh is made again when its scope can't
// be read as it goes out, and doesn't end as one that no longer fits.
func TestADeliveryFromWazuhWaitsForItsScope(t *testing.T) {
	eachWithServer(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		c := &clock{t: time.Unix(1_800_000_000, 0)}
		s := newService(t, db, c, &audit{})
		mustExec(t, db, `INSERT INTO organizations (id, name, slug) VALUES ('org1', 'Org 1', 'org1')`)
		mustExec(t, db, `CREATE TABLE IF NOT EXISTS org_devices (org_id TEXT NOT NULL, device_id TEXT NOT NULL)`)
		mustExec(t, db, `INSERT INTO org_devices (org_id, device_id) VALUES ('org1', 'D1')`)
		got := newReceiver(t, 200)
		if _, _, err := s.Create(ctx, Input{Kind: KindWebhook, Name: new("Org 1"), URL: new(got.srv.URL), Events: &[]Type{DeviceOffline},
			ScopeType: new(ScopeOrganization), ScopeID: new("org1")}, "a"); err != nil {
			t.Fatal(err)
		}
		s.Emit(auditlog.WithSource(ctx, SourceWazuh), Event{Type: DeviceOffline, OrganizationID: "org1", Device: &Device{ID: "D1"}})
		if _, err := s.FanOut(ctx); err != nil {
			t.Fatal(err)
		}
		repair := unreadable(t, db, "org_devices", "device_id", "org_id")
		step(s)
		if n := got.count(); n != 0 {
			t.Fatalf("sent %d times without knowing the scope", n)
		}
		repair()
		c.add(time.Hour)
		step(s)
		if n := got.count(); n != 1 {
			var status, reason string
			_ = db.QueryRow(ctx, `SELECT status, last_error FROM integration_deliveries`).Scan(&status, &reason)
			t.Errorf("sent %d times once the scope could be read, want once: %s, %s", n, status, reason)
		}
	})
}
