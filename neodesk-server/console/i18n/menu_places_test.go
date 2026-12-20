package i18n

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// oldPlaces are the names of places in the console's menu before the
// Support, Manage and Settings menu (#986), and where a sentence names
// one. A name that only ever named a page matches anywhere; a name that
// is also an everyday word (Users, Overview) matches only where a sentence
// sends the reader there: after under, on, in, at, to, open or go to, or
// after Settings in a path. Each entry says what the place is called now.
var oldPlaces = []struct {
	name, pattern, now string
}{
	{"Join requests", `Join requests`, "Devices, Waiting to join"},
	{"Add computers", `Add computers`, "Install"},
	{"Roles and permissions", `Roles and permissions`, "People, Roles"},
	{"Fleet tasks", `Fleet tasks`, "Rules, Scheduled tasks"},
	{"Data loss prevention", `(?i)data loss prevention`, "Rules, Data protection"},
	{"Device identity", `Device identity`, "Rules, Device verification"},
	{"USB and drive access", `USB and drive access`, "Rules, USB and drives"},
	{"Network monitoring", `Network monitoring`, "Monitoring, Network"},
	{"Server status", `(?i)server status`, "Settings, Server, Status"},
	{"Server management", `(?i)server management`, "Settings, Server, Status"},
	{"Security and audit", `Security and audit`, "Reports and log, Audit log"},
	{"Directory (LDAP)", `Directory \(LDAP\)`, "Settings, Sign-in, Directory"},
	{"Invites and install links", `Invites and install links`, "Install, Install links"},
	{"Client setup", `Client setup`, "Install, Manual setup"},
	{"the sidebar", `(?i)sidebar`, "the menu"},
	{"Overview", `(?i)\b(?:under|on|in|at|to|from|open|go to)\s+(?:the\s+)?overview\b|\bthe overview is\b`, "Home"},
	{"Users", `\b(?:under|on|in|at|to|[Oo]pen|[Gg]o to)\s+(?:the\s+)?Users\b|\bUsers page\b`, "People"},
	{"Remote sessions", `\b(?:under|on|in|at|to|[Oo]pen|[Gg]o to)\s+Remote sessions\b`, "Sessions, Open now"},
	{"Recordings", `\b(?:under|on|in|at|to|[Oo]pen)\s+Recordings\b`, "Sessions, Recordings"},
	{"Help requests", `\b(?:under|on|in|at|to|[Oo]pen)\s+Help requests\b`, "Requests, Help requests"},
	{"Organizations", `\b(?:under|on|in|at|to|[Oo]pen)\s+Organizations\b`, "People, Organizations"},
	{"Device tokens", `\b(?:under|on|in|at|to|[Oo]pen)\s+Device tokens\b`, "Install, Device tokens"},
	{"Network tools", `\b(?:under|on|in|at|to|[Oo]pen)\s+Network tools\b`, "Monitoring, Network"},
	{"the Policies page", `\bPolicies page\b`, "Rules, Policies"},
	{"Activity, Audit log", `Activity\s*[›>→,]\s*Audit log`, "Reports and log, Audit log"},
	{"Settings › Email", `Settings\s*[›>→,]\s*Email`, "Settings, Mail and notifications, Email"},
	{"Settings › Joining", `Settings\s*[›>→,]\s*Joining\b`, "Install, Joining rules"},
	{"Settings › Integrations", `Settings\s*[›>→]\s*Integrations`, "Settings, Mail and notifications, Notification channels"},
	{"Settings › Appearance", `Settings\s*[›>→,]\s*Appearance`, "Settings, Look and brand, Appearance"},
	{"Settings › Updates", `Settings\s*[›>→,]\s*Updates`, "Settings, Backup and updates, Updates"},
	{"Settings, Recordings", `Settings\s*[›>→,]\s*Recordings`, "Settings, Recording"},
	{"Settings › Quick support", `Settings\s*[›>→,]\s*Quick support\b(?: form)?`, "Settings, Mail and notifications, Quick support form"},
	{"Settings › Availability history", `Settings\s*[›>→,]\s*Availability history`, "Install, Joining rules, Availability history"},
	{"Settings › Public client endpoints", `Settings\s*[›>→,]\s*Public client endpoints`, "Settings, Server, Public client endpoints"},
}

// notAPlace lists the English texts that hold an old name as the name of a
// thing, not of a place in the menu. Each entry is the key, the old name
// and why the text stays.
var notAPlace = []struct{ key, name, reason string }{
	{"dashboard.widget.attention_hint", "Join requests", "what the Attention card lists: the join requests themselves"},
	{"security_alerts.rule_join_request", "Join requests", "the name of the security alert rule for join requests"},
	{"dashboard.server_status", "Server status", "the title of the Server status card on Home"},
	{"dashboard.widget.server_status", "Server status", "the Server status card in the list of cards for Home"},
	{"dashboard.client_config_title", "Client setup", "the title of the Client setup card on Home"},
	{"dashboard.widget.client_setup", "Client setup", "the Client setup card in the list of cards for Home"},
	{"nav.server_management", "Server management", "a section name of the panel access editor, which keeps its own groups (#1020)"},
	{"users.access_section_server-management", "Server management", "a section name of the panel access editor, which keeps its own groups (#1020)"},
	{"users.access_section_server_management", "Server status", "a section name of the panel access editor"},
	{"nav.security_audit", "Security and audit", "a section name of the panel access editor, which keeps its own groups (#1020)"},
}

// englishTexts reads the console's English language file as key to text.
func englishTexts(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(realLangDir, "en.json"))
	if err != nil {
		t.Fatal(err)
	}
	var tree map[string]any
	if err := json.Unmarshal(raw, &tree); err != nil {
		t.Fatal(err)
	}
	texts := map[string]string{}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch x := v.(type) {
		case map[string]any:
			for k, inner := range x {
				walk(prefix+k+".", inner)
			}
		case string:
			texts[strings.TrimSuffix(prefix, ".")] = x
		}
	}
	walk("", tree)
	return texts
}

// The console's English texts send people to places by the names the menu
// shows (#984). A text that names a place by the name it had before the
// Support, Manage and Settings menu fails. A text that holds an old name
// as the name of a thing is listed in notAPlace; an entry whose text no
// longer holds the name fails, so the list stays true.
func TestEnglishNamesPlacesAsTheMenuDoes(t *testing.T) {
	texts := englishTexts(t)
	patterns := map[string]*regexp.Regexp{}
	for _, p := range oldPlaces {
		patterns[p.name] = regexp.MustCompile(p.pattern)
	}
	allowed := map[string]map[string]bool{}
	for _, a := range notAPlace {
		text, ok := texts[a.key]
		re := patterns[a.name]
		switch {
		case re == nil:
			t.Errorf("listed %s names %q, which is not an old place", a.key, a.name)
		case !ok:
			t.Errorf("listed %s is not in en.json", a.key)
		case !re.MatchString(text):
			t.Errorf("listed %s no longer holds %q: %q", a.key, a.name, text)
		}
		if allowed[a.key] == nil {
			allowed[a.key] = map[string]bool{}
		}
		allowed[a.key][a.name] = true
	}
	var found []string
	for key, text := range texts {
		for _, p := range oldPlaces {
			if allowed[key][p.name] {
				continue
			}
			if m := patterns[p.name].FindString(text); m != "" {
				found = append(found, key+": "+p.name+" is now "+p.now+" ("+m+"): "+text)
			}
		}
	}
	sort.Strings(found)
	if len(found) > 0 {
		t.Errorf("%d English texts name a place by its old name:\n%s", len(found), strings.Join(found, "\n"))
	}
}
