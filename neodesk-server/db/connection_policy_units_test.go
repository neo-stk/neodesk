package db

import (
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// TestConnectionPolicyNamesItsMinutes: a connection policy stored before
// the formats standard names its session length and idle lock with their
// unit after the next start, keeps the values and its other settings, and
// a second start changes nothing.
func TestConnectionPolicyNamesItsMinutes(t *testing.T) {
	panelGroupStores(t, func(t *testing.T, database Database) {
		id := "units-" + strings.ReplaceAll(t.Name(), "/", "-")
		if err := database.CreateOrganization(&Organization{ID: id, Name: id, Slug: id, Settings: "{}", CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = database.DeleteOrganization(id)
		})
		// PUT /api/org/{id}/settings stores the text as the caller sent it,
		// spaces too
		if err := database.SetOrgSetting(id, "policy_connection", `{"idle_lock_timeout":30, "max_session_duration" : 480,"mode":"unattended"}`); err != nil {
			t.Fatal(err)
		}
		// another group with a member of the same name stays as it is
		if err := database.SetOrgSetting(id, "policy_security", `{"idle_lock_timeout":1}`); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := database.Migrate(); err != nil {
				t.Fatal(err)
			}
		}
		got, err := database.GetOrgSetting(id, "policy_connection")
		if err != nil {
			t.Fatal(err)
		}
		if want := `{"idle_lock_timeout_minutes":30,"max_session_duration_minutes":480,"mode":"unattended"}`; got != want {
			t.Errorf("connection policy %s, want %s", got, want)
		}
		other, err := database.GetOrgSetting(id, "policy_security")
		if err != nil {
			t.Fatal(err)
		}
		if other != `{"idle_lock_timeout":1}` {
			t.Errorf("security policy %s, want it unchanged", other)
		}
	})
}

// TestStoredCDAPManifestNamesItsHeartbeat: a manifest a CDAP agent
// registered with before the formats standard has its heartbeat interval
// as heartbeat_interval_seconds after the next start, so the API answers
// one name for a device that is offline.
func TestStoredCDAPManifestNamesItsHeartbeat(t *testing.T) {
	panelGroupStores(t, func(t *testing.T, database Database) {
		key := "cdap_manifest_units-" + strings.ReplaceAll(t.Name(), "/", "-")
		t.Cleanup(func() { _ = database.DeleteConfig(key) })
		if err := database.SetConfig(key, `{"manifest_version":"1.0","device":{"name":"Pump"},"heartbeat_interval" : 120}`); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := database.Migrate(); err != nil {
				t.Fatal(err)
			}
		}
		got, err := database.GetConfig(key)
		if err != nil {
			t.Fatal(err)
		}
		if want := `{"manifest_version":"1.0","device":{"name":"Pump"},"heartbeat_interval_seconds":120}`; got != want {
			t.Errorf("manifest %s, want %s", got, want)
		}
	})
}
