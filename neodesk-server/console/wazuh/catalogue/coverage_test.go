package catalogue_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
)

// The server's source tree, from this package's folder.
const serverRoot = "../../.."

// nextFree is the offset a new row of a block takes.
func nextFree(t *testing.T, b catalogue.Block) int {
	t.Helper()
	f, err := os.Open("testdata/rule-ids.tsv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	l, err := catalogue.ParseLedger(f)
	if err != nil {
		t.Fatal(err)
	}
	return catalogue.NextFree(b, l)
}

func sorted[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Every event type the code names, in a constant, a conversion or a text
// used as one, has a row.
func TestEveryEventTypeHasARow(t *testing.T) {
	types := readSources(t).eventTypes
	for _, ty := range integrations.Types {
		if types[string(ty)] == nil {
			t.Fatalf("integrations.Types has %s, which the scan missed", ty)
		}
	}
	for _, ty := range sorted(types) {
		if _, ok := catalogue.Lookup(catalogue.Event, ty); !ok {
			t.Errorf("event type %s (%s) has no row in eventRows (events.go); add one with offset %d",
				ty, types[ty][0], nextFree(t, catalogue.EventBlock()))
		}
	}
}

// labelledActions are the audit actions with a label in the console's
// English language file (audit.action_*), as their keys name them.
func labelledActions(t *testing.T) map[string]string {
	t.Helper()
	labels := readAuditLabels(t, filepath.Join(serverRoot, "console", "static", "files", "lang", "en.json"))
	if len(labels) < 400 {
		t.Fatalf("found only %d labelled actions", len(labels))
	}
	return labels
}

// labelKey is an action as its label's key names it: what is not a
// letter, digit or underscore becomes an underscore, as the console does.
func labelKey(action string) string { return notLabelChar.ReplaceAllString(action, "_") }

var notLabelChar = regexp.MustCompile(`[^a-zA-Z0-9_]`)

func TestEveryAuditActionHasALabel(t *testing.T) {
	actions := auditLabelKeys()
	paths, err := filepath.Glob(filepath.Join(serverRoot, "console", "static", "files", "lang", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) < 26 {
		t.Fatalf("found only %d language files", len(paths))
	}
	english := labelledActions(t)
	keys := sorted(actions)
	for _, path := range paths {
		lang := filepath.Base(path)
		labels := readAuditLabels(t, path)
		for _, key := range keys {
			if strings.TrimSpace(labels[key]) == "" {
				t.Errorf("%s is missing audit.action_%s", lang, key)
			} else if lang == "de.json" && labels[key] == english[key] {
				t.Errorf("%s audit.action_%s is English", lang, key)
			}
		}
		for _, key := range sorted(labels) {
			if !actions[key] {
				t.Errorf("%s audit.action_%s has no catalogue row", lang, key)
			}
		}
	}
}

func readAuditLabels(t *testing.T, path string) map[string]string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var lang struct {
		Audit map[string]json.RawMessage `json:"audit"`
	}
	if err := json.Unmarshal(b, &lang); err != nil {
		t.Fatal(err)
	}
	labels := make(map[string]string)
	for key, raw := range lang.Audit {
		action, ok := strings.CutPrefix(key, "action_")
		if !ok {
			continue
		}
		var label string
		if err := json.Unmarshal(raw, &label); err != nil {
			t.Fatalf("%s audit.%s: %v", path, key, err)
		}
		labels[action] = label
	}
	return labels
}

// The scan follows every audit write; one it can't follow needs its
// actions named at the call.
func TestAuditWritesCanBeFollowed(t *testing.T) {
	for _, p := range readSources(t).problems {
		t.Error(p)
	}
}

// Every action the code writes has a row, and so has every action with
// a label, which entries written by older versions still carry.
func TestEveryAuditActionHasARow(t *testing.T) {
	src := readSources(t)
	for _, a := range sorted(src.actions) {
		if _, ok := catalogue.Lookup(catalogue.AuditAction, a); !ok {
			t.Errorf("audit action %s (written in %s) has no row in auditRows (audit.go); add one with offset %d",
				a, src.actions[a].where[0], nextFree(t, catalogue.AuditActionBlock()))
		}
	}
	covered := auditLabelKeys()
	for _, a := range sorted(labelledActions(t)) {
		if !covered[a] {
			t.Errorf("audit action %s (audit.action_%s in en.json) has no row in auditRows (audit.go); add one with offset %d,"+
				" under the action as the code wrote it (with a dot where it had one)", a, a, nextFree(t, catalogue.AuditActionBlock()))
		}
	}
}

func auditLabelKeys() map[string]bool {
	keys := map[string]bool{}
	for _, r := range catalogue.Rows() {
		if r.Kind == catalogue.AuditAction {
			keys[labelKey(r.Key)] = true
		}
	}
	return keys
}

// A row whose event type or audit action is gone would keep a rule that
// never fires and hide that the thing was renamed.
func TestNoRowForWhatIsGone(t *testing.T) {
	src := readSources(t)
	labelled := labelledActions(t)
	for _, r := range catalogue.Rows() {
		switch {
		case r.Device:
			// the app writes these; TestDeviceRowsFollowTheApp holds them
			// to its list
		case r.Kind == catalogue.Event && src.eventTypes[r.Key] == nil:
			t.Errorf("event type %s has a row but the code doesn't name it: delete the row; its offset %d stays in the ledger",
				r.Key, r.Offset)
		case r.Kind == catalogue.AuditAction && src.actions[r.Key] == nil && labelled[labelKey(r.Key)] == "":
			t.Errorf("audit action %s has a row but neither the code nor en.json has it: delete the row; its offset %d stays in the ledger",
				r.Key, r.Offset)
		}
	}
}

// A historical row is one no code writes; a live row names the feeds its
// writers write to.
func TestFeedsAndHistoryFollowTheCode(t *testing.T) {
	src := readSources(t)
	for _, r := range catalogue.Rows() {
		if r.Kind != catalogue.AuditAction {
			continue
		}
		f := src.actions[r.Key]
		switch {
		case f == nil && !r.Historical:
			t.Errorf("audit action %s: no code writes it any more; mark its row .historic()", r.Key)
		case f != nil && r.Historical:
			t.Errorf("audit action %s is written in %s: take .historic() off its row", r.Key, f.where[0])
		case f != nil:
			var want feed
			for _, x := range r.Feeds {
				switch x {
				case catalogue.AuditLog:
					want |= feedAuditLog
				case catalogue.ServerEvents:
					want |= feedServerEvents
				}
			}
			if want != f.feed&feeds {
				t.Errorf("audit action %s: row has feeds %v, the code writes it to %s (%s)", r.Key, r.Feeds, f.feed&feeds, f.where[0])
			}
			if f.feed&feedAuditLog == 0 {
				if r.About || r.Anonymous {
					t.Errorf("audit action %s: about or anonymous on a row of server events", r.Key)
				}
				continue
			}
			// The sample takes one shape the audit feed really sends.
			about := f.feed&shapeTarget != 0 && f.feed&shapeNoTarget == 0
			anonymous := f.feed&shapeNoUser != 0 && f.feed&shapeUser == 0
			if r.About != about {
				t.Errorf("audit action %s: every write names the account it is about: %v; the row says %v (mark it .about())", r.Key, about, r.About)
			}
			if r.Anonymous != anonymous {
				t.Errorf("audit action %s: no write names an acting account: %v; the row says %v (mark it .anonymous())", r.Key, anonymous, r.Anonymous)
			}
		}
	}
}

// Every audit action some code writes has a way to Wazuh: a feed sends it
// and its rule hangs under what the feed sends, or an event type carries
// it, and the server events feed leaves out exactly those.
func TestEveryAuditActionReachesTheForwarder(t *testing.T) {
	carried := map[string]integrations.Type{}
	for _, r := range catalogue.Rows() {
		if r.Kind != catalogue.AuditAction || r.Historical {
			continue
		}
		if r.CarriedBy != "" {
			carried[r.Key] = integrations.Type(r.CarriedBy)
			continue
		}
		p, ok := catalogue.Lookup(catalogue.Event, r.Type)
		if !ok || p.Offset != r.Parent {
			t.Errorf("audit action %s: type %q, parent %d: no feed sends it to a rule", r.Key, r.Type, r.Parent)
		}
	}
	if !maps.Equal(carried, integrations.CarriedServerEvents) {
		t.Errorf("the rows are carried by %v, the server events feed leaves out %v", carried, integrations.CarriedServerEvents)
	}
}

// Rows of the audit log hang under the rule of the event type integrations
// sends the entry as.
func TestAuditRowsHangUnderTheirType(t *testing.T) {
	for _, r := range catalogue.Rows() {
		if r.Kind != catalogue.AuditAction || r.Feeds[0] != catalogue.AuditLog {
			continue
		}
		if want := string(integrations.AuditType(r.Key)); r.Type != want {
			t.Errorf("audit action %s: type %s, integrations sends it as %s", r.Key, r.Type, want)
		}
		p, ok := catalogue.Lookup(catalogue.Event, r.Type)
		if !ok || p.Offset != r.Parent {
			t.Errorf("audit action %s: parent %d is not the rule of %s", r.Key, r.Parent, r.Type)
		}
	}
}

// The ticket samples take the values the ticket routes allow.
func TestTicketSamplesUseTheRoutesValues(t *testing.T) {
	src := readSources(t)
	statuses := src.stringList(t, "console/routes/tickets", "validStatuses")
	priorities := src.stringList(t, "console/routes/tickets", "validPriorities")
	for _, r := range catalogue.Rows() {
		if !strings.HasPrefix(r.Key, "ticket.") {
			continue
		}
		var ev struct {
			Neodesk struct {
				Ticket map[string]string
			}
		}
		if err := json.Unmarshal(catalogue.Sample(r), &ev); err != nil {
			t.Fatal(err)
		}
		tk := ev.Neodesk.Ticket
		for field, allowed := range map[string][]string{"status": statuses, "previous_status": statuses, "priority": priorities} {
			if v, ok := tk[field]; ok && !slices.Contains(allowed, v) {
				t.Errorf("%s: ticket %s %q is not one of %v", r.Key, field, v, allowed)
			}
		}
	}
}
