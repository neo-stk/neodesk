package i18n

import (
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/access"
)

// appPlaces are the pages of NeoDesk Desktop's own settings that a text may
// send people to, next to the console's.
var appPlaces = []string{"Security"}

// The menu paths in the console's texts lead somewhere: a text that says
// "Settings, X" names an entry of the menu, and one that says "Entry, Tab"
// names a tab of that entry, as access.NavAreas has them. When an English
// text holds such a path, its translations hold the names their language's
// menu shows. A renamed or moved menu entry fails here until the texts
// follow (#1295).
func TestMenuPathsFollowTheMenu(t *testing.T) {
	texts := map[string]map[string]string{}
	files, err := filepath.Glob(filepath.Join(realLangDir, "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatal("no language files", err)
	}
	for _, f := range files {
		texts[strings.TrimSuffix(filepath.Base(f), ".json")] = languageTexts(t, f)
	}
	en := texts["en"]

	const sep = `\s*[,›]\s*`
	homes := map[string][]string{} // tab name to the entries that have it
	var settings []string
	labels := map[string][2]string{} // "Entry, Tab" to the keys of both
	for _, area := range access.NavAreas {
		for _, e := range area.Entries {
			if area.ID == "settings" {
				settings = append(settings, en[e.Label])
			}
			for _, tab := range e.Tabs {
				homes[en[tab.Label]] = append(homes[en[tab.Label]], en[e.Label])
				labels[en[e.Label]+", "+en[tab.Label]] = [2]string{e.Label, tab.Label}
			}
		}
	}
	oneOf := func(names []string) string {
		sorted := append([]string{}, names...)
		sort.Slice(sorted, func(i, j int) bool { return len(sorted[i]) > len(sorted[j]) })
		for i, n := range sorted {
			sorted[i] = regexp.QuoteMeta(n)
		}
		return `(?:` + strings.Join(sorted, "|") + `)\b`
	}
	var tabs []string
	for tab := range homes {
		tabs = append(tabs, tab)
	}
	inSettings := regexp.MustCompile(`(?:^|[^m] )Settings` + sep + `([A-Z].*)`) // not macOS's System Settings
	settingsArea := regexp.MustCompile(`\bSettings` + sep)
	known := regexp.MustCompile(`^` + oneOf(append(settings, appPlaces...)))
	// "under X, Tab": X is the name in front of a tab
	beforeTab := regexp.MustCompile(`(?:\b(?:under|in|on)\s|` + sep + `|\()([A-Z][\w& -]*?)` + sep + `(` + oneOf(tabs) + `)`)

	var found []string
	for key, text := range en {
		if m := inSettings.FindStringSubmatch(text); m != nil && !known.MatchString(m[1]) {
			found = append(found, "en "+key+": Settings has no such entry: "+text)
		}
		for _, m := range beforeTab.FindAllStringSubmatch(settingsArea.ReplaceAllString(text, "in "), -1) {
			entry, tab := m[1], m[2]
			pair, ok := labels[entry+", "+tab]
			if !ok {
				found = append(found, "en "+key+": "+tab+" is under "+strings.Join(homes[tab], " and ")+", not "+entry+": "+text)
				continue
			}
			for lang, l := range texts {
				for _, label := range pair {
					if translated, ok := l[key]; ok && !strings.Contains(translated, l[label]) {
						found = append(found, lang+" "+key+": the menu says "+l[label]+": "+translated)
					}
				}
			}
		}
	}
	sort.Strings(found)
	if len(found) > 0 {
		t.Errorf("%d texts name a place the menu doesn't have:\n%s", len(found), strings.Join(found, "\n"))
	}
}
