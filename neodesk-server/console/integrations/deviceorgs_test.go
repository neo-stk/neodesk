package integrations

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// An event about a device in several organizations reaches the targets of
// each, and the copy a target gets names only its own organization. A
// target of the whole console gets it once, with the first by ID.
func TestADeviceInSeveralOrganizationsReachesEachOnesTargets(t *testing.T) {
	eachWithServer(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := newService(t, db, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		mustExec(t, db, `INSERT INTO organizations (id, name, slug) VALUES ('org1', 'Org 1', 'org1'), ('org2', 'Org 2', 'org2'), ('org3', 'Org 3', 'org3')`)
		mustExec(t, db, `CREATE TABLE IF NOT EXISTS org_devices (org_id TEXT NOT NULL, device_id TEXT NOT NULL)`)
		mustExec(t, db, `INSERT INTO org_devices (org_id, device_id) VALUES ('org2', 'D1'), ('org1', 'D1')`)
		got := map[string]*receiver{}
		for _, org := range []string{"", "org1", "org2", "org3"} {
			got[org] = newReceiver(t, 200)
			in := Input{Kind: KindWebhook, Name: ptr("Hook " + org), URL: ptr(got[org].srv.URL), Events: &[]Type{DeviceOffline, FleetRunFinished}}
			if org != "" {
				in.ScopeType, in.ScopeID = ptr(ScopeOrganization), ptr(org)
			}
			if _, _, err := s.Create(ctx, in, "a"); err != nil {
				t.Fatal(err)
			}
		}
		s.Emit(ctx, Event{Type: DeviceOffline, Device: &Device{ID: "D1"}})
		// a run of org2's own task stays org2's
		s.Emit(ctx, Event{Type: FleetRunFinished, OrganizationID: "org2", Device: &Device{ID: "D1"}})
		step(s)
		step(s)
		for org, want := range map[string]string{"": "device.offline org1, fleet.run_finished org2", "org1": "device.offline org1",
			"org2": "device.offline org2, fleet.run_finished org2", "org3": ""} {
			var lines []string
			for _, ev := range got[org].events(t) {
				lines = append(lines, string(ev.Type)+" "+ev.OrganizationID)
			}
			if strings.Join(lines, ", ") != want {
				t.Errorf("the target of %q got %v, want %s", org, lines, want)
			}
			for _, body := range got[org].bodies {
				if strings.Contains(string(body), "other_organization") {
					t.Errorf("the target of %q reads that there are other organizations: %s", org, body)
				}
			}
		}
	})
}

// What a Wazuh connection of the device's second organization raised goes
// to that organization's targets and to no other's.
func TestAnEventFromWazuhKeepsItsOneOrganization(t *testing.T) {
	eachWithServer(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		s := newService(t, db, &clock{t: time.Unix(1_800_000_000, 0)}, &audit{})
		mustExec(t, db, `INSERT INTO organizations (id, name, slug) VALUES ('org1', 'Org 1', 'org1'), ('org2', 'Org 2', 'org2')`)
		mustExec(t, db, `CREATE TABLE IF NOT EXISTS org_devices (org_id TEXT NOT NULL, device_id TEXT NOT NULL)`)
		mustExec(t, db, `INSERT INTO org_devices (org_id, device_id) VALUES ('org2', 'D1'), ('org1', 'D1')`)
		first, second := newReceiver(t, 200), newReceiver(t, 200)
		for org, r := range map[string]*receiver{"org1": first, "org2": second} {
			if _, _, err := s.Create(ctx, Input{Kind: KindWebhook, Name: ptr(org), URL: ptr(r.srv.URL), Events: &[]Type{AlertRaised},
				ScopeType: ptr(ScopeOrganization), ScopeID: ptr(org)}, "a"); err != nil {
				t.Fatal(err)
			}
		}
		s.Emit(ctx, Event{Type: AlertRaised, Source: SourceWazuh, OrganizationID: "org2", Device: &Device{ID: "D1"}})
		step(s)
		if first.count() != 0 || second.count() != 1 {
			t.Fatalf("org1 got %d, org2 got %d", first.count(), second.count())
		}
	})
}
