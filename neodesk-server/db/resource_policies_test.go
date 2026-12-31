package db

import (
	"strings"
	"testing"
)

func resourceKinds(t *testing.T, database Database, scope, id string) string {
	t.Helper()
	list, err := database.ResourcePolicies(scope, id)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range list {
		out = append(out, p.Kind+"="+p.Settings+" by "+p.UpdatedBy)
	}
	return strings.Join(out, "; ")
}

// TestResourcePoliciesFollowTheDevice (#384): a device's rules are saved
// per kind and replaced in place, the default's are replaced as a whole,
// a device's rules move with an ID change and go with a permanent delete,
// and the default's stay, on SQLite and PostgreSQL.
func TestResourcePoliciesFollowTheDevice(t *testing.T) {
	freshStores(t, func(t *testing.T, database Database) {
		for _, id := range []string{"RULES001", "RULES002", "RULES003"} {
			if err := database.UpsertPeer(&Peer{ID: id, UUID: "u-" + id}); err != nil {
				t.Fatal(err)
			}
		}
		save := func(id, kind, settings, by string) {
			t.Helper()
			if err := database.SaveResourcePolicy(&ResourcePolicy{Scope: ResourceScopeDevice, ScopeID: id, Kind: kind,
				Settings: settings, UpdatedAt: "2026-12-02T10:00:00Z", UpdatedBy: by}); err != nil {
				t.Fatal(err)
			}
		}
		if got := resourceKinds(t, database, ResourceScopeDevice, "RULES001"); got != "" {
			t.Fatalf("before a save: %q", got)
		}
		save("RULES001", "usb", `{"storage_policy":"allowed"}`, "admin")
		save("RULES001", "usb", `{"storage_policy":"blocked"}`, "ops")
		save("RULES001", "optical", `{"policy":"blocked"}`, "admin")
		save("RULES002", "quotas", `{"cpu_limit":50}`, "admin")
		save("RULES003", "disks", `{"readonly":true}`, "admin")
		if got, want := resourceKinds(t, database, ResourceScopeDevice, "RULES001"),
			`optical={"policy":"blocked"} by admin; usb={"storage_policy":"blocked"} by ops`; got != want {
			t.Fatalf("after a replace: %q, want %q", got, want)
		}

		if err := database.ReplaceResourcePolicies(ResourceScopeDefault, "", []*ResourcePolicy{
			{Kind: "usb", Settings: `{"storage_policy":"whitelist"}`, UpdatedBy: "admin"},
			{Kind: "monitors", Settings: `{"max_count":2}`, UpdatedBy: "admin"},
		}); err != nil {
			t.Fatal(err)
		}
		if err := database.ReplaceResourcePolicies(ResourceScopeDefault, "", []*ResourcePolicy{
			{Kind: "disks", Settings: `{"readonly":true}`, UpdatedBy: "ops"},
		}); err != nil {
			t.Fatal(err)
		}
		if got, want := resourceKinds(t, database, ResourceScopeDefault, ""), `disks={"readonly":true} by ops`; got != want {
			t.Fatalf("the default after a replace: %q, want %q", got, want)
		}

		if err := database.HardDeletePeer("RULES002"); err != nil {
			t.Fatal(err)
		}
		if got := resourceKinds(t, database, ResourceScopeDevice, "RULES002"); got != "" {
			t.Errorf("a permanently deleted device keeps its rules %q", got)
		}
		if err := database.ChangePeerID("RULES003", "RULES009", "test"); err != nil {
			t.Fatal(err)
		}
		if got, want := resourceKinds(t, database, ResourceScopeDevice, "RULES009"), `disks={"readonly":true} by admin`; got != want {
			t.Errorf("after an ID change the new ID has %q, want %q", got, want)
		}
		if got := resourceKinds(t, database, ResourceScopeDevice, "RULES003"); got != "" {
			t.Errorf("after an ID change the old ID keeps %q", got)
		}
		all, err := database.ListResourcePolicies()
		if err != nil {
			t.Fatal(err)
		}
		if len(all) != 4 {
			t.Errorf("%d rules in all, want 4 (two of RULES001, one of RULES009, one default): %+v", len(all), all)
		}
		if got := resourceKinds(t, database, ResourceScopeDefault, ""); got == "" {
			t.Error("a device's delete or ID change took the default's rules")
		}
	})
}

// TestResourcePolicyDeleteOneKind (#519): removing one kind of a device's
// rules leaves its other kinds, other devices and the default alone, and
// says whether there was a rule, on SQLite and PostgreSQL.
func TestResourcePolicyDeleteOneKind(t *testing.T) {
	freshStores(t, func(t *testing.T, database Database) {
		for _, p := range []*ResourcePolicy{
			{Scope: ResourceScopeDevice, ScopeID: "RULES001", Kind: "usb", Settings: `{"u":1}`, UpdatedBy: "a"},
			{Scope: ResourceScopeDevice, ScopeID: "RULES001", Kind: "disks", Settings: `{"d":1}`, UpdatedBy: "a"},
			{Scope: ResourceScopeDevice, ScopeID: "RULES002", Kind: "usb", Settings: `{"u":2}`, UpdatedBy: "a"},
			{Scope: ResourceScopeDefault, ScopeID: "", Kind: "usb", Settings: `{"u":0}`, UpdatedBy: "a"},
		} {
			if err := database.SaveResourcePolicy(p); err != nil {
				t.Fatal(err)
			}
		}
		if removed, err := database.DeleteResourcePolicy(ResourceScopeDevice, "RULES001", "usb"); err != nil || !removed {
			t.Fatalf("remove: %v %v, want true", removed, err)
		}
		if removed, err := database.DeleteResourcePolicy(ResourceScopeDevice, "RULES001", "usb"); err != nil || removed {
			t.Errorf("remove again: %v %v, want false", removed, err)
		}
		if got, want := resourceKinds(t, database, ResourceScopeDevice, "RULES001"), `disks={"d":1} by a`; got != want {
			t.Errorf("RULES001 keeps %q, want %q", got, want)
		}
		if got, want := resourceKinds(t, database, ResourceScopeDevice, "RULES002"), `usb={"u":2} by a`; got != want {
			t.Errorf("RULES002 has %q, want %q", got, want)
		}
		if got, want := resourceKinds(t, database, ResourceScopeDefault, ""), `usb={"u":0} by a`; got != want {
			t.Errorf("the default has %q, want %q", got, want)
		}
	})
}

// TestResourceReportsFollowTheDevice (#481, #1464): what a device reported
// about its resource rules and the Data protection rules goes with a permanent delete and moves with an ID change,
// replacing what the new ID had, on SQLite and PostgreSQL.
func TestResourceReportsFollowTheDevice(t *testing.T) {
	for _, scope := range []string{ResourceScopeReport, ResourceScopeDLPReport} {
		freshStores(t, func(t *testing.T, database Database) {
			for _, id := range []string{"RULES001", "RULES002", "RULES003"} {
				if err := database.UpsertPeer(&Peer{ID: id, UUID: "u-" + id}); err != nil {
					t.Fatal(err)
				}
			}
			for id, state := range map[string]string{"RULES001": "a", "RULES002": "b", "RULES003": "c", "RULES009": "left over"} {
				if err := database.ReplaceResourcePolicies(scope, id, []*ResourcePolicy{
					{Kind: "usb", Settings: `{"state":"` + state + `"}`},
				}); err != nil {
					t.Fatal(err)
				}
			}
			if err := database.HardDeletePeer("RULES001"); err != nil {
				t.Fatal(err)
			}
			if got := resourceKinds(t, database, scope, "RULES001"); got != "" {
				t.Errorf("a permanently deleted device keeps its report %q", got)
			}
			if err := database.ChangePeerID("RULES002", "RULES009", "test"); err != nil {
				t.Fatal(err)
			}
			if got, want := resourceKinds(t, database, scope, "RULES009"), `usb={"state":"b"} by `; got != want {
				t.Errorf("after an ID change the new ID has %q, want %q", got, want)
			}
			if got := resourceKinds(t, database, scope, "RULES002"); got != "" {
				t.Errorf("after an ID change the old ID keeps %q", got)
			}
			if got, want := resourceKinds(t, database, scope, "RULES003"), `usb={"state":"c"} by `; got != want {
				t.Errorf("another device's report is %q, want %q", got, want)
			}
		})
	}
}

// TestResourcePolicyUnitsAreRenamed: rules stored before the field names
// carried their unit get the new names at the next start, bandwidth from
// Mbit/s to bit/s and disk space from GB to bytes, on SQLite and
// PostgreSQL. Renamed rules and the devices' reports stay as they are.
func TestResourcePolicyUnitsAreRenamed(t *testing.T) {
	freshStores(t, func(t *testing.T, database Database) {
		for _, id := range []string{"RULES001", "RULES002"} {
			if err := database.UpsertPeer(&Peer{ID: id, UUID: "u-" + id}); err != nil {
				t.Fatal(err)
			}
		}
		save := func(scope, id, kind, settings string) {
			t.Helper()
			if err := database.SaveResourcePolicy(&ResourcePolicy{Scope: scope, ScopeID: id, Kind: kind,
				Settings: settings, UpdatedAt: "2026-12-02T10:00:00Z", UpdatedBy: "admin"}); err != nil {
				t.Fatal(err)
			}
		}
		save(ResourceScopeDevice, "RULES001", "quotas",
			`{"cpu_limit":50,"ram_limit":100,"bandwidth_limit":20,"disk_quota":10,"process_whitelist":["a.exe"]}`)
		save(ResourceScopeDevice, "RULES002", "quotas", `{"cpu_limit_percent":40,"disk_quota":2000000}`)
		save(ResourceScopeDefault, "", "monitors", `{"max_count":2,"resolution":"any","brightness":80,"power_schedule":""}`)
		save(ResourceScopeDefault, "", "usb", `{"storage_policy":"blocked"}`)
		save(ResourceScopeReport, "RULES001", "quotas", `{"state":"followed","cpu_limit":1}`)
		for range 2 {
			if err := database.Migrate(); err != nil {
				t.Fatal(err)
			}
		}
		for _, c := range []struct{ scope, id, want string }{
			{ResourceScopeDevice, "RULES001", `quotas={"bandwidth_limit_bps":20000000,"cpu_limit_percent":50,"disk_quota_bytes":10000000000,"process_whitelist":["a.exe"],"ram_limit_percent":100} by admin`},
			// 2,000,000 GB is over the highest quota of 1 PB
			{ResourceScopeDevice, "RULES002", `quotas={"cpu_limit_percent":40,"disk_quota_bytes":1000000000000000} by admin`},
			{ResourceScopeDefault, "", `monitors={"brightness_percent":80,"max_count":2,"power_schedule":"","resolution":"any"} by admin; usb={"storage_policy":"blocked"} by admin`},
			{ResourceScopeReport, "RULES001", `quotas={"state":"followed","cpu_limit":1} by admin`},
		} {
			if got := resourceKinds(t, database, c.scope, c.id); got != c.want {
				t.Errorf("%s %s: %s, want %s", c.scope, c.id, got, c.want)
			}
		}
	})
}
