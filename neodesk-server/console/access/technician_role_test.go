package access

import (
	"context"
	"slices"
	"sort"
	"strings"
	"testing"
)

// pageOfTab is the page a tab of the three areas belongs to: the tabs of
// Add computers, the audit log and Billing are one page each.
func pageOfTab(tab string) string {
	for _, page := range []string{"devices-add", "security-audit", "billing"} {
		if strings.HasPrefix(tab, page+":") {
			return page
		}
	}
	return tab
}

// navPages lists the pages of a navigation, each once, sorted.
func navPages(nav Nav) []string {
	seen := map[string]bool{}
	for _, area := range nav.Areas {
		for _, entry := range area.Entries {
			for _, tab := range entry.Tabs {
				seen[pageOfTab(tab.Page)] = true
			}
		}
	}
	return sortedKeys(seen)
}

// roleNavPages lists the pages a built-in role with its default
// permissions gets in its navigation: BuildNav with the role's checks and
// its resolved policy, as the bootstrap builds it.
func roleNavPages(t *testing.T, role string) string {
	t.Helper()
	return strings.Join(navPages(bootstrapNavForRole(t, role)), " ")
}

func sortedWords(s string) string {
	words := strings.Fields(s)
	sort.Strings(words)
	return strings.Join(words, " ")
}

// The default technician (operator) gets the daily support pages and
// nothing else (console menus M8, M9); the default viewer keeps its
// read-only pages without IoT devices and without any Settings tab. Every
// other built-in role is listed so that a change of a page's check shows
// here for each of them.
func TestBuiltInRoleNav(t *testing.T) {
	everything := "dashboard devices registrations devices-add remote inventory network sites address-books fleet cdap " +
		"help-requests quick-support-feedback tickets chat toolkit users organizations permissions " +
		"security-audit security-checks activity recordings reports billing " +
		"policies automation resource-control dataguard attestation " +
		"server-management:overview scaling server-backups server-updates server-config-files server-attestation " +
		"settings:general settings:auth settings:ldap settings:sso settings:joining settings:branding settings:brand " +
		"settings:email settings:time settings:meshcentral settings:quicksupport settings:recordings settings:integrations " +
		"settings:device-fields languages cdap-studio settings:wazuh"
	for role, want := range map[string]string{
		"super_admin": everything,
		"admin":       everything,
		"server_admin": "dashboard devices devices-add inventory network sites address-books help-requests tickets users " +
			"security-audit security-checks activity reports policies automation resource-control dataguard attestation " +
			"server-management:overview scaling server-backups server-updates server-config-files server-attestation " +
			"settings:general settings:auth settings:ldap settings:sso settings:joining settings:branding settings:brand " +
			"settings:email settings:time settings:meshcentral settings:quicksupport settings:recordings settings:integrations languages " +
			"settings:wazuh",
		// The Flow builder asks cdap.command now, which global admins hold
		"global_admin": "dashboard devices registrations devices-add remote inventory network sites address-books fleet cdap " +
			"help-requests quick-support-feedback tickets chat toolkit users organizations " +
			"security-audit security-checks activity recordings reports billing policies attestation " +
			"settings:general settings:branding settings:brand settings:recordings settings:device-fields cdap-studio",
		"operator": "dashboard devices remote sites address-books help-requests quick-support-feedback tickets chat toolkit",
		"viewer": "dashboard devices inventory network sites address-books help-requests tickets chat " +
			"security-audit security-checks activity reports",
		"guest_issuer": "dashboard devices sites address-books help-requests tickets",
		"pro":          "",
	} {
		if got := roleNavPages(t, role); got != sortedWords(want) {
			t.Errorf("%s:\n got  %s\n want %s", role, got, want)
		}
	}
}

// An owner or admin of an organization who defines its device fields gets
// the Organizations page without user.view (#983); a stored row that closes
// the section keeps it closed.
func TestOrganizationManagersSeeOrganizations(t *testing.T) {
	sees := func(manages bool, permissions []string, rows ...SectionRow) bool {
		s := fakeService(&fakeData{manages: manages, sections: map[string][]SectionRow{"user:7": rows}}, &fakeRoles{permissions: map[string][]string{"operator": permissions}})
		policy, err := s.ResolveForUser(context.Background(), PolicyUser{ID: 7, Role: "operator"})
		if err != nil {
			t.Fatal(err)
		}
		return slices.Contains(navPages(BuildNav(NavInput{Role: "operator", OrgFields: manages, Allows: PageAllowed(policy)})), "organizations")
	}
	edit := []string{"device.view", "device.fields_edit"}
	if !sees(true, edit) {
		t.Error("an organization's admin doesn't see Organizations")
	}
	if sees(false, edit) {
		t.Error("a technician who manages no organization sees Organizations")
	}
	if sees(true, []string{"device.view"}) {
		t.Error("an organization's admin without device.fields_edit sees Organizations")
	}
	if sees(true, edit, SectionRow{ResourceKey: "organizations", AccessLevel: "none"}) {
		t.Error("a row that closes Organizations doesn't close it")
	}
}

// Settings › General shows the server information to the admin roles and
// the settings to server.config; defining device fields needs
// device.fields_edit with an admin role or server.config; Inventory needs
// metrics.view on a page of the devices section (device.view), Network
// monitoring metrics.view. The menu is built as the bootstrap builds it:
// the role's checks and its resolved policy.
func TestNavSettingsRulesWithRoles(t *testing.T) {
	sees := func(role string, permissions ...string) map[string]bool {
		s := fakeService(&fakeData{}, &fakeRoles{permissions: map[string][]string{role: permissions}})
		policy, err := s.ResolveForUser(context.Background(), PolicyUser{ID: 7, Role: role})
		if err != nil {
			t.Fatalf("policy of %s: %v", role, err)
		}
		c := &Context{UserID: 7, HasUser: true, Role: role, Loaded: true, Permissions: newPermissionSet(permissions), Policy: policy}
		out := map[string]bool{}
		for _, page := range navPages(BuildNav(NavInput{Can: c.HasPermission, Role: role, Allows: PageAllowed(c.Policy)})) {
			out[page] = true
		}
		return out
	}
	for _, c := range []struct {
		role        string
		permissions []string
		page        string
		want        bool
	}{
		{"global_admin", nil, "settings:general", true},
		{"server_admin", nil, "settings:general", true},
		{"custom_helpdesk", []string{"server.config"}, "settings:general", true},
		{"operator", []string{"device.view", "device.fields_edit", "branding.edit"}, "settings:general", false},
		{"viewer", []string{"device.view"}, "settings:general", false},
		{"global_admin", []string{"device.fields_edit"}, "settings:device-fields", true},
		{"global_admin", nil, "settings:device-fields", false},
		{"operator", []string{"device.fields_edit"}, "settings:device-fields", false},
		{"custom_helpdesk", []string{"device.fields_edit", "server.config"}, "settings:device-fields", true},
		{"custom_helpdesk", []string{"server.config"}, "settings:device-fields", false},
		{"operator", []string{"branding.edit"}, "settings:brand", true},
		{"operator", []string{"branding.edit"}, "settings:branding", true},
		{"global_admin", nil, "settings:brand", false},
		{"operator", []string{"cdap.command"}, "cdap-studio", true},
		{"operator", []string{"cdap.view"}, "cdap-studio", false},
		{"viewer", []string{"enrollment.manage"}, "devices-add", true},
		{"global_admin", []string{"device.view"}, "devices-add", false},
		{"viewer", []string{"device.view", "metrics.view"}, "inventory", true},
		{"viewer", []string{"metrics.view"}, "inventory", false},
		{"viewer", []string{"device.view"}, "inventory", false},
		{"operator", []string{"device.view"}, "inventory", false},
		{"viewer", []string{"metrics.view"}, "network", true},
		{"operator", []string{"device.view", "device.connect"}, "network", false},
	} {
		if got := sees(c.role, c.permissions...)[c.page]; got != c.want {
			t.Errorf("%s with %v sees %s: %v, want %v", c.role, c.permissions, c.page, got, c.want)
		}
	}
}
