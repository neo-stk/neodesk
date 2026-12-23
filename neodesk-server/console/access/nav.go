package access

import "strings"

// The console's navigation: three rail areas (Support, Manage, Settings),
// each with flat entries, each entry with its tabs. A tab is one of the
// console's pages, or one tab of a page, and is shown to exactly the
// accounts its route lets in. One tab narrows that: Log forwarding is the
// audit log's page (audit.view), but the menu shows it only with
// server.config as well, the permission that changes it, so that a viewer
// gets no Settings area for a read-only page; its address answers as
// before. The account's panel access policy then hides the tabs whose
// section it may not read. An entry appears when it has at least one
// visible tab and leads to the first of them; an area appears when it has
// at least one visible entry.

// navRule is the check a tab's route uses.
type navRule int

const (
	navAlways                  navRule = iota // every signed-in account
	navPermission                             // one of the tab's permissions
	navAdminRole                              // the four admin roles
	navRoleOrSuper                            // the tab's role, or a super admin
	navSuperAdmin                             // super admins
	navAllPermissions                         // every one of the tab's permissions
	navPermissionOrAdmin                      // one of the tab's permissions, or an admin role
	navAdminOrConfigPermission                // an admin role or server.config, with one of the tab's permissions
	navPermissionOrOrgFields                  // one of the tab's permissions, or an account that defines an organization's device fields
)

// NavTab is one page (or one tab of a page) inside a navigation entry.
type NavTab struct {
	Page     string
	Keywords string
	Href     string
	// Label is a translation key.
	Label string
	// Access names the tab's panel section where its address alone does
	// not.
	Access        string
	CountID       string
	External      bool
	AlsoActiveFor []string

	// also is a further check the tab asks as well (its page's, for a tab
	// of a page that asks its own)
	also *NavTab

	rule        navRule
	permissions []string
	role        string
}

// NavEntry is one flat item in an area's sidebar list.
type NavEntry struct {
	ID    string
	Label string
	Tabs  []NavTab
}

// NavArea is one rail area of the navigation.
type NavArea struct {
	ID      string
	Label   string
	Icon    string
	Entries []NavEntry
}

func withPermission(permissions ...string) func(*NavTab) {
	return func(t *NavTab) { t.rule, t.permissions = navPermission, permissions }
}

// withPermissionOrAdminRole lets the four admin roles in besides the
// accounts with one of the permissions.
func withPermissionOrAdminRole(permissions ...string) func(*NavTab) {
	return func(t *NavTab) { t.rule, t.permissions = navPermissionOrAdmin, permissions }
}

// withPermissionOrOrgFields lets in the owners and admins of an organization
// who define its device fields, besides the accounts with one of the
// permissions.
func withPermissionOrOrgFields(permissions ...string) func(*NavTab) {
	return func(t *NavTab) { t.rule, t.permissions = navPermissionOrOrgFields, permissions }
}

// withAdminOrConfigAndPermission lets in the accounts that have one of the
// permissions and an admin role or server.config.
func withAdminOrConfigAndPermission(permissions ...string) func(*NavTab) {
	return func(t *NavTab) { t.rule, t.permissions = navAdminOrConfigPermission, permissions }
}

// andAlso asks a second check besides the tab's own, as a page that every
// tab of it passes first.
func andAlso(check func(*NavTab)) func(*NavTab) {
	return func(t *NavTab) {
		also := &NavTab{}
		check(also)
		t.also = also
	}
}

// withAllPermissions asks every one of the permissions.
func withAllPermissions(permissions ...string) func(*NavTab) {
	return func(t *NavTab) { t.rule, t.permissions = navAllPermissions, permissions }
}

func withRule(rule navRule) func(*NavTab) {
	return func(t *NavTab) { t.rule = rule }
}

func navTab(page, keywords, href, label string, check func(*NavTab), more ...func(*NavTab)) NavTab {
	t := NavTab{Page: page, Keywords: keywords, Href: href, Label: label}
	check(&t)
	for _, set := range more {
		set(&t)
	}
	return t
}

func countID(id string) func(*NavTab) { return func(t *NavTab) { t.CountID = id } }

func alsoActiveFor(keys ...string) func(*NavTab) {
	return func(t *NavTab) { t.AlsoActiveFor = keys }
}

// NavAreas is the whole navigation, before any account's checks.
var NavAreas = []NavArea{
	{ID: "support", Label: "nav.section_support", Icon: "support_agent", Entries: []NavEntry{
		{ID: "home", Label: "nav.dashboard", Tabs: []NavTab{
			navTab("dashboard", "home overview dashboard start", "/", "nav.dashboard", withRule(navAlways)),
		}},
		{ID: "devices", Label: "nav.devices", Tabs: []NavTab{
			navTab("devices", "all devices computers peers machines connect", "/devices", "folders.all_devices", withPermission("device.view")),
			navTab("registrations", "waiting to join join requests enrollment approve new device registration pending", "/registrations", "nav.registrations", withPermission("enrollment.approve"), countID("reg-sidebar-badge")),
			// Shared address books: every account that sees devices sees the
			// books it owns or is a member of (routes/addressbooks)
			navTab("address-books", "address books shared contacts computers app members", "/address-books", "nav.address_books", withPermission("device.view")),
			// Sites are per organization, so every account that sees devices
			// reads its organizations' sites (routes/sites)
			navTab("sites", "sites offices locations relay nodes networks", "/sites", "nav.sites", withPermission("device.view")),
		}},
		{ID: "requests", Label: "nav.requests", Tabs: []NavTab{
			navTab("help-requests", "help requests support requests", "/help-requests", "nav.help_requests", withPermission("device.view")),
			navTab("tickets", "tickets issues", "/tickets", "nav.tickets", withPermission("device.view")),
			navTab("quick-support-feedback", "feedback quick support rating stars answers survey", "/help-requests/feedback", "nav.quick_support_feedback", withPermission("device.connect")),
		}},
		{ID: "chat", Label: "nav.chat", Tabs: []NavTab{
			navTab("chat", "chat messages support team", "/chat", "nav.chat", withPermission("chat.support", "chat.team"), countID("chat-unread")),
		}},
		{ID: "sessions", Label: "nav.sessions", Tabs: []NavTab{
			navTab("remote", "open now remote sessions web client browser remote control sessions", "/remote/sessions", "nav.sessions_open", withPermission("device.connect")),
			// Session recordings kept on the server (routes/recordings)
			navTab("recordings", "recordings session recording video playback replay audit", "/recordings", "nav.recordings", withPermission("recording.view")),
			// A technician's tools sit with sessions in Support
			navTab("toolkit", "network tools toolkit ping dns port ssl diagnostics", "/toolkit", "nav.toolkit", withPermission("device.connect")),
		}},
	}},
	{ID: "manage", Label: "nav.area_manage", Icon: "tune", Entries: []NavEntry{
		{ID: "install", Label: "nav.devices_add", Tabs: []NavTab{
			// Every way a computer gets in, simplified into 5 tabs of
			// /devices/add: Quick setup merges invites + silent install,
			// Tokens & codes merges device tokens + pairing codes.
			navTab("devices-add:invites", "quick setup invites and install links install links invites silent install receiver unattended msi deploy add computers join", "/devices/add?tab=invites", "devices_add.tab_invites", withPermission("enrollment.approve", "enrollment.manage"), alsoActiveFor("devices-add:silent-install", "devices-add:receiver")),
			navTab("devices-add:tokens", "tokens and codes device tokens pairing codes enrollment mode install add computers", "/devices/add?tab=tokens", "nav.tokens", withPermission("enrollment.manage", "enrollment.approve"), alsoActiveFor("tokens", "pairing", "devices-add:pairing")),
			navTab("devices-add:companion", "companion neodesk companion agents installers generator install add computers", "/devices/add?tab=companion", "nav.tab_companion", withRule(navAdminRole), andAlso(withPermission("enrollment.approve", "enrollment.manage")), alsoActiveFor("agents", "generator", "devices-add:agents")),
			navTab("devices-add:server", "server headless linux cli install", "/devices/add?tab=server", "headless.add_tab", withPermission("enrollment.approve")),
			navTab("devices-add:manual", "manual setup keys public key qr client setup rustdesk config install add computers", "/devices/add?tab=manual", "devices_add.tab_manual", withPermission("enrollment.approve", "enrollment.manage"), alsoActiveFor("keys")),
		}},
		{ID: "people", Label: "nav.section_people", Tabs: []NavTab{
			navTab("users", "people users accounts operators", "/users", "nav.users", withPermission("user.view")),
			navTab("organizations", "organizations tenants customers", "/organizations", "nav.organizations", withPermissionOrOrgFields("org.create", "org.edit", "org.manage_users")),
			navTab("permissions", "roles roles and permissions rights access", "/permissions", "nav.permissions", withRule(navSuperAdmin)),
		}},
		{ID: "rules", Label: "nav.section_rules", Tabs: []NavTab{
			navTab("policies", "policies rules", "/policies", "nav.policies", withRule(navAdminRole)),
			navTab("resource-control", "usb and drives usb and drive access resource control drives disks", "/resource-control", "nav.resource_control", withPermission("server.config")),
			navTab("dataguard", "data protection data loss prevention dataguard dlp data loss", "/dataguard", "nav.dataguard", withPermission("server.config")),
			navTab("attestation", "device verification device identity attestation fingerprint hardware identity", "/attestation", "nav.attestation", withRule(navAdminRole)),
		}},
		{ID: "automation", Label: "nav.section_automation", Tabs: []NavTab{
			navTab("automation", "alerts and automation automation alerts commands rules maintenance", "/automation", "nav.automation", withPermission("server.config")),
			navTab("fleet", "scheduled tasks fleet tasks bulk tasks workflows compliance", "/fleet", "nav.fleet", withPermission("org.manage_devices")),
		}},
		{ID: "monitoring", Label: "nav.monitoring", Tabs: []NavTab{
			// The inventory list and the network targets ask metrics.view
			// (routes/inventory, routes/network); Inventory is a page of the
			// devices section, so PageAllowed asks device.view as well
			navTab("inventory", "inventory hardware software", "/inventory", "nav.inventory", withPermission("metrics.view")),
			navTab("network", "network network monitoring ping monitor latency targets", "/network", "nav.network", withPermission("metrics.view")),
			navTab("security-checks", "security checks hardening vulnerabilities", "/security-checks", "security_audit.tab_checks", withPermission("audit.view")),
			navTab("activity", "app usage activity monitoring", "/activity", "activity.title", withPermission("audit.view")),
		}},
		{ID: "reports", Label: "nav.reports_and_log", Tabs: []NavTab{
			navTab("reports", "reports export trends", "/reports", "nav.reports", withPermission("audit.view")),
			navTab("security-audit:audit", "audit log security audit who banned", "/security-audit", "security_audit.tab_audit_log", withPermission("audit.view"), alsoActiveFor("security-audit")),
			navTab("security-audit:events", "server events audit log events", "/security-audit?tab=events", "security_audit.tab_server_events", withPermission("audit.view")),
		}},
		{ID: "billing", Label: "nav.commercialization", Tabs: []NavTab{
			navTab("billing:packages", "billing packages contracts commercialization", "/billing?tab=packages", "commercialization.tabs.packages", withPermission("billing.view"), alsoActiveFor("billing", "commercialization:packages")),
			navTab("billing:sessions", "billing sessions minutes work commercialization", "/billing?tab=sessions", "commercialization.tabs.sessions", withPermission("billing.view"), alsoActiveFor("commercialization:sessions")),
			navTab("billing:reports", "billing reports work reports commercialization", "/billing?tab=reports", "commercialization.tabs.reports", withPermission("billing.view")),
		}},
	}},
	{ID: "settings", Label: "nav.settings", Icon: "settings", Entries: []NavEntry{
		{ID: "server", Label: "nav.section_server", Tabs: []NavTab{
			// General shows the server information to the admin roles and
			// the settings to server.config
			navTab("settings:general", "general settings relay address public endpoints connection strategy prometheus metrics", "/settings", "settings.tab_general", withPermissionOrAdminRole("server.config")),
			navTab("settings:time", "time time zone timezone ntp clock", "/settings?tab=time", "settings.tab_time", withPermission("server.config")),
			navTab("server-management:overview", "status server status server management health cpu memory uptime files services systemd", "/server-management", "nav.server_status", withPermission("server.config"), alsoActiveFor("server-management:files", "server-management:services")),
			navTab("scaling", "relay servers scaling relays", "/scaling", "nav.scaling", withPermission("server.config")),
		}},
		{ID: "signin", Label: "settings.tab_auth", Tabs: []NavTab{
			navTab("settings:auth", "sign-in authentication 2fa two-factor require client sessions", "/settings?tab=auth", "settings.tab_auth", withPermission("server.config")),
			navTab("settings:ldap", "directory ldap active directory sign-in", "/settings?tab=ldap", "settings.ldap_title", withPermission("server.config")),
			navTab("settings:sso", "single sign-on sso oidc oauth openid saml", "/settings?tab=sso", "settings.oidc_title", withPermission("server.config")),
		}},
		{ID: "brand", Label: "nav.look_and_brand", Tabs: []NavTab{
			// Branding and Appearance: server.config or branding.edit (which
			// global_admin holds without server.config) read and change them
			navTab("settings:brand", "branding brand logo name sign-in page download page client app white label", "/settings?tab=brand", "settings.tab_brand", withPermission("server.config", "branding.edit")),
			navTab("settings:branding", "appearance theme colours colors fonts dark mode", "/settings?tab=branding", "settings.tab_branding", withPermission("server.config", "branding.edit")),
			navTab("languages", "translations languages i18n", "/languages", "nav.languages", withPermission("server.config")),
		}},
		{ID: "device-options", Label: "nav.device_options", Tabs: []NavTab{
			navTab("settings:joining", "joining rules join joining enrollment approval visibility availability history", "/settings?tab=joining", "settings.enrollment_title", withPermission("server.config")),
			navTab("settings:quicksupport", "quick support form quick support feedback form questions survey", "/settings?tab=quicksupport", "settings.tab_quicksupport", withPermission("server.config")),
			navTab("settings:recordings", "recording recordings storage s3 retention encryption rules", "/settings?tab=recordings", "nav.recording", withPermission("server.config", "recording.manage")),
			navTab("settings:device-fields", "device fields custom fields customer contract warranty asset inventory tags", "/settings?tab=device-fields", "customfields.tab_title", withAdminOrConfigAndPermission("device.fields_edit")),
		}},
		{ID: "integrations", Label: "nav.integrations_and_mail", Tabs: []NavTab{
			navTab("settings:email", "email smtp mail", "/settings?tab=email", "settings.tab_email", withPermission("server.config")),
			// wazuh.manage opens Integrations with the Wazuh part alone, and
			// the Wazuh pages, for an organization's connections
			navTab("settings:integrations", "notification channels integrations webhooks slack teams discord ntfy gotify pushover events neopbx", "/settings?tab=integrations", "channels.ui.title", withPermission("server.config", "wazuh.manage")),
			navTab("settings:wazuh", "wazuh agents alerts security siem", "/settings/wazuh", "wazuh.title", withPermission("server.config", "wazuh.manage"), alsoActiveFor("settings:wazuh:alerts")),
			navTab("settings:meshcentral", "meshcentral mesh meshagent", "/settings?tab=meshcentral", "nav.meshcentral", withPermission("server.config")),
			// The audit log page asks audit.view; only server.config changes
			// the forwarding (see the head of this file)
			navTab("security-audit:forwarding", "log forwarding forwarding siem syslog retention hash chain verify", "/security-audit?tab=forwarding", "nav.log_forwarding", withAllPermissions("audit.view", "server.config")),
		}},
		{ID: "backup", Label: "nav.backup_and_updates", Tabs: []NavTab{
			navTab("server-backups", "backups backup restore schedule", "/server/backups", "nav.server_backups", withPermission("server.config")),
			navTab("server-updates", "updates version upgrade channel", "/server/updates", "updates.tab_title", withPermission("server.config")),
			navTab("server-config-files", "configuration files advanced configuration config files env restart", "/server/config-files", "nav.server_config_files", withPermission("server.config")),
			navTab("server-attestation", "capacity test server attestation benchmark load test badge", "/server-attestation", "nav.server_attestation", withPermission("server.attestation")),
		}},
		{ID: "iot", Label: "nav.iot", Tabs: []NavTab{
			navTab("cdap", "iot devices cdap iot scada sensors gateway", "/cdap", "nav.cdap", withPermission("cdap.view")),
			navTab("cdap-studio", "flow builder sdk studio flows widgets", "/cdap-studio", "nav.sdk_studio", withPermission("cdap.command")),
		}},
	}},
}

// NavInput is the account a navigation is built for.
type NavInput struct {
	// Can is the request's permission check; nil refuses everything.
	Can          func(permission string) bool
	IsSuperAdmin bool
	Role         string
	// OrgFields: the account defines the device fields of an organization
	// as its owner or admin.
	OrgFields bool
	// T translates a key; nil leaves keys as they are.
	T func(key string) string
	// CurrentPage and CurrentTab mark the active area, entry and tab.
	CurrentPage string
	CurrentTab  string
	// Allows is a further filter, in practice PageAllowed; nil lets every
	// tab through.
	Allows func(NavTab) bool
}

// NavTabItem is a visible tab with its translated text.
type NavTabItem struct {
	NavTab
	Text   string
	Active bool
}

// NavEntryItem is a visible entry with its translated text and visible tabs.
type NavEntryItem struct {
	ID      string
	Text    string
	Href    string
	CountID string
	Tabs    []NavTabItem
	Active  bool
}

// NavAreaItem is a visible area with its translated text and visible entries.
type NavAreaItem struct {
	ID      string
	Icon    string
	Text    string
	Entries []NavEntryItem
	Active  bool
}

// Nav is the navigation of one account.
type Nav struct {
	Areas       []NavAreaItem
	ActiveArea  *NavAreaItem
	ActiveEntry *NavEntryItem
	ActiveTab   *NavTabItem
}

func (t NavTab) visible(in NavInput) bool {
	if t.also != nil && !t.also.visible(in) {
		return false
	}
	switch t.rule {
	case navAlways:
		return true
	case navPermission:
		return t.anyPermission(in)
	case navPermissionOrAdmin:
		return IsAdminRole(in.Role) || t.anyPermission(in)
	case navAdminOrConfigPermission:
		return (IsAdminRole(in.Role) || in.Can != nil && in.Can("server.config")) && t.anyPermission(in)
	case navPermissionOrOrgFields:
		return in.OrgFields || t.anyPermission(in)
	case navAdminRole:
		return IsAdminRole(in.Role)
	case navRoleOrSuper:
		return in.Role == t.role || IsSuperAdminRole(in.Role)
	case navSuperAdmin:
		return in.IsSuperAdmin
	case navAllPermissions:
		for _, permission := range t.permissions {
			if in.Can == nil || !in.Can(permission) {
				return false
			}
		}
		return len(t.permissions) > 0
	}
	return false
}

func (t NavTab) anyPermission(in NavInput) bool {
	for _, permission := range t.permissions {
		if in.Can != nil && in.Can(permission) {
			return true
		}
	}
	return false
}

// NavPageKey turns the current page, and the tab for pages that split by
// tab, into the tab page key of NavAreas.
func NavPageKey(currentPage, currentTab string) string {
	orDefault := func(tab, fallback string) string {
		if tab == "" {
			return fallback
		}
		return tab
	}
	switch currentPage {
	case "settings":
		return "settings:" + orDefault(currentTab, "general")
	case "server-management":
		return "server-management:" + orDefault(currentTab, "overview")
	case "devices-add":
		switch currentTab {
		case "":
			return "devices-add"
		case "agents":
			return "devices-add:companion"
		case "receiver", "silent-install":
			return "devices-add:invites"
		case "pairing":
			return "devices-add:tokens"
		default:
			return "devices-add:" + currentTab
		}
	case "security-audit":
		switch currentTab {
		case "events", "forwarding":
			return "security-audit:" + currentTab
		default:
			return "security-audit:audit"
		}
	case "billing", "commercialization":
		switch currentTab {
		case "sessions", "reports":
			return "billing:" + currentTab
		default:
			return "billing:packages"
		}
	}
	return currentPage
}

// BuildNav returns the areas, entries and tabs an account sees. An entry
// without a visible tab and an area without a visible entry are left out.
func BuildNav(in NavInput) Nav {
	t := in.T
	if t == nil {
		t = func(key string) string { return key }
	}
	key := NavPageKey(in.CurrentPage, in.CurrentTab)
	nav := Nav{Areas: []NavAreaItem{}}
	for _, area := range NavAreas {
		areaItem := NavAreaItem{ID: area.ID, Icon: area.Icon, Text: t(area.Label), Entries: []NavEntryItem{}}
		for _, entry := range area.Entries {
			entryItem := NavEntryItem{ID: entry.ID, Text: t(entry.Label), Tabs: []NavTabItem{}}
			for _, tab := range entry.Tabs {
				if !tab.visible(in) || (in.Allows != nil && !in.Allows(tab)) {
					continue
				}
				item := NavTabItem{NavTab: tab, Text: t(tab.Label)}
				item.Active = tab.Page == key
				for _, other := range tab.AlsoActiveFor {
					item.Active = item.Active || other == key
				}
				// Bare /devices/add opens the account's first visible
				// Install tab.
				if !item.Active && key == "devices-add" && !entryItem.Active && strings.HasPrefix(tab.Page, "devices-add:") {
					item.Active = true
				}
				if entryItem.Href == "" {
					entryItem.Href = tab.Href
				}
				if entryItem.CountID == "" && tab.CountID != "" {
					entryItem.CountID = tab.CountID
				}
				entryItem.Active = entryItem.Active || item.Active
				entryItem.Tabs = append(entryItem.Tabs, item)
			}
			if len(entryItem.Tabs) > 0 {
				areaItem.Active = areaItem.Active || entryItem.Active
				areaItem.Entries = append(areaItem.Entries, entryItem)
			}
		}
		if len(areaItem.Entries) > 0 {
			nav.Areas = append(nav.Areas, areaItem)
		}
	}
	for i := range nav.Areas {
		area := &nav.Areas[i]
		if !area.Active {
			continue
		}
		nav.ActiveArea = area
		for j := range area.Entries {
			entry := &area.Entries[j]
			if !entry.Active {
				continue
			}
			nav.ActiveEntry = entry
			for k := range entry.Tabs {
				if entry.Tabs[k].Active {
					nav.ActiveTab = &entry.Tabs[k]
				}
			}
		}
	}
	return nav
}

// PageAllowed returns the navigation filter for a policy: a tab passes
// when it has no panel section or the policy lets the account read its
// section. Without a policy every tab passes.
func PageAllowed(policy *Policy) func(NavTab) bool {
	if policy == nil {
		return func(NavTab) bool { return true }
	}
	return func(tab NavTab) bool {
		section := tab.Access
		if section == "" {
			path, _, _ := strings.Cut(tab.Href, "?")
			path, _, _ = strings.Cut(path, "#")
			if rule, ok := FindRule(path); ok {
				section = rule.Section
			}
		}
		return section == "" || AccessAllows(policy, section, LevelRead)
	}
}

// BootstrapNavTab is one tab inside a navigation entry as the bootstrap
// sends it.
type BootstrapNavTab struct {
	Page     string  `json:"page"`
	Href     string  `json:"href"`
	Text     string  `json:"text"`
	Keywords string  `json:"keywords"`
	External bool    `json:"external"`
	CountID  *string `json:"count_id"`
}

// BootstrapNavEntry is one flat entry of an area as the bootstrap sends it.
type BootstrapNavEntry struct {
	ID      string            `json:"id"`
	Text    string            `json:"text"`
	Href    string            `json:"href"`
	CountID *string           `json:"count_id"`
	Tabs    []BootstrapNavTab `json:"tabs"`
}

// BootstrapNavArea is one rail area of the navigation as the bootstrap
// sends it.
type BootstrapNavArea struct {
	ID      string              `json:"id"`
	Icon    string              `json:"icon"`
	Text    string              `json:"text"`
	Entries []BootstrapNavEntry `json:"entries"`
}

// Bootstrap returns the navigation in the shape of the bootstrap's "nav".
func (n Nav) Bootstrap() []BootstrapNavArea {
	out := make([]BootstrapNavArea, 0, len(n.Areas))
	for _, area := range n.Areas {
		a := BootstrapNavArea{
			ID:      area.ID,
			Icon:    area.Icon,
			Text:    area.Text,
			Entries: make([]BootstrapNavEntry, 0, len(area.Entries)),
		}
		for _, entry := range area.Entries {
			e := BootstrapNavEntry{
				ID:   entry.ID,
				Text: entry.Text,
				Href: entry.Href,
				Tabs: make([]BootstrapNavTab, 0, len(entry.Tabs)),
			}
			if entry.CountID != "" {
				id := entry.CountID
				e.CountID = &id
			}
			for _, tab := range entry.Tabs {
				t := BootstrapNavTab{
					Page:     tab.Page,
					Href:     tab.Href,
					Text:     tab.Text,
					Keywords: tab.Keywords,
					External: tab.External,
				}
				if tab.CountID != "" {
					id := tab.CountID
					t.CountID = &id
				}
				e.Tabs = append(e.Tabs, t)
			}
			a.Entries = append(a.Entries, e)
		}
		out = append(out, a)
	}
	return out
}

// BootstrapCatalogEntry is a catalog section as the bootstrap sends it: the
// permission pair the section stands for.
type BootstrapCatalogEntry struct {
	Key   string     `json:"key"`
	Read  Permission `json:"read"`
	Write Permission `json:"write"`
}

// SectionLevels holds each section's level by key, in the policy's order.
type SectionLevels struct {
	keys   []string
	values map[string]Level
}

// Get returns the level of a section.
func (s SectionLevels) Get(key string) (Level, bool) {
	level, ok := s.values[key]
	return level, ok
}

// MarshalJSON writes the levels as an object in their order.
func (s SectionLevels) MarshalJSON() ([]byte, error) {
	return marshalOrdered(s.keys, func(key string) any { return s.values[key] })
}

// BootstrapAccess is the bootstrap's "access": the account's level in each
// section, which page belongs to which section, and the permission pair of
// each section. The web app hides what the guard would refuse and turns off
// write actions in read-only sections.
type BootstrapAccess struct {
	Sections SectionLevels           `json:"sections"`
	Pages    []Rule                  `json:"pages"`
	Catalog  []BootstrapCatalogEntry `json:"catalog"`
}

// AccessFor returns the bootstrap's "access" for a policy, or nil (JSON
// null) when no policy was loaded for the request.
func AccessFor(policy *Policy) *BootstrapAccess {
	if policy == nil {
		return nil
	}
	out := &BootstrapAccess{Pages: PageRules(), Catalog: make([]BootstrapCatalogEntry, 0, len(Catalog))}
	out.Sections.values = make(map[string]Level, len(policy.Sections.keys))
	for _, key := range policy.Sections.keys {
		entry := policy.Sections.values[key]
		out.Sections.keys = append(out.Sections.keys, key)
		out.Sections.values[key] = NormalizeLevel(string(entry.Access))
	}
	for _, entry := range Catalog {
		out.Catalog = append(out.Catalog, BootstrapCatalogEntry{Key: entry.Key, Read: entry.ReadPermission, Write: entry.WritePermission})
	}
	return out
}
