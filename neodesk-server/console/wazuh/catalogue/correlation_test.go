package catalogue

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode"
)

var (
	clockTime    = regexp.MustCompile(`^!?[0-2][0-9]:[0-5][0-9] - [0-2][0-9]:[0-5][0-9]$`)
	clockWeekday = regexp.MustCompile(`^(?:weekends|weekdays|(?:monday|tuesday|wednesday|thursday|friday|saturday|sunday)(?: - (?:monday|tuesday|wednesday|thursday|friday|saturday|sunday))?)$`)
	listName     = regexp.MustCompile(`^neodesk-[a-z]+(?:-[a-z]+)*$`)
)

// Offsets are unique, inside the correlation block and in the ledger like
// every other (TestRuleIDsAreGivenOnce); levels, MITRE and compliance
// follow decision W14; every field, list and clock condition is one
// Wazuh reads; every threshold has its reason.
func TestCorrelationRowsAreWellFormed(t *testing.T) {
	fields := map[string]bool{}
	for _, f := range Fields() {
		fields[f.Path] = true
	}
	listed := map[string]bool{}
	for _, l := range Lists() {
		listed[l.Name] = true
	}
	offsets, keys := map[int]bool{}, map[string]bool{}
	rows := Correlations()
	if len(rows) == 0 {
		t.Fatal("no correlation rules")
	}
	for i, c := range rows {
		what := c.Key
		if i > 0 && rows[i-1].Offset >= c.Offset {
			t.Errorf("%s: offsets not in order", what)
		}
		if !CorrelationBlock().Contains(c.Offset) || offsets[c.Offset] {
			t.Errorf("%s: offset %d twice or outside %d to %d", what, c.Offset, CorrelationBlock().First, CorrelationBlock().Last)
		}
		offsets[c.Offset] = true
		if keys[c.Key] || !regexp.MustCompile(`^[a-z]+\.[a-z_]+$`).MatchString(c.Key) {
			t.Errorf("%s: key twice or not category.words", what)
		}
		keys[c.Key] = true
		if categoryOffset(c.Category) == NoParent {
			t.Errorf("%s: category %q", what, c.Category)
		}
		d := c.Description
		if d == "" || !unicode.IsUpper([]rune(d)[0]) || strings.HasSuffix(d, ".") || len(d) > 100 || strings.ContainsAny(d, "<>&") || strings.Contains(d, "$(") {
			t.Errorf("%s: description %q", what, d)
		}
		// W14 and W48: a detection (level 10 and up) carries MITRE; MITRE
		// only from level 8; a policy signal stays below 8 without it.
		switch {
		case c.Level < 3 || c.Level > 15:
			t.Errorf("%s: level %d", what, c.Level)
		case c.Level >= 10 && len(c.MITRE) == 0:
			t.Errorf("%s: a detection of level %d without a MITRE technique", what, c.Level)
		case c.Level < 8 && len(c.MITRE) > 0:
			t.Errorf("%s: MITRE %v below level 8", what, c.MITRE)
		}
		// Every counting rule is scoped to one NeoDesk server; an endpoint
		// rule to one Wazuh agent, which Wazuh does by itself
		if (c.Frequency > 0 || c.After != NoParent) && !c.Endpoint && !contains(c.Same, instance) {
			t.Errorf("%s: counts without same_field %s", what, instance)
		}
		for _, m := range c.MITRE {
			if !mitreID.MatchString(m) {
				t.Errorf("%s: MITRE id %q", what, m)
			}
		}
		if c.Compliance.Empty() {
			t.Errorf("%s: no compliance tags", what)
		}
		for name, tags := range map[string][]string{"pci_dss": c.Compliance.PCIDSS, "gdpr": c.Compliance.GDPR,
			"hipaa": c.Compliance.HIPAA, "nist_800_53": c.Compliance.NIST80053, "tsc": c.Compliance.TSC} {
			for _, tag := range tags {
				if !contains(knownTags[name], tag) {
					t.Errorf("%s: %s tag %q is not known", what, name, tag)
				}
			}
		}
		if len(c.Groups) < 3 || c.Groups[0] != "neodesk" || c.Groups[1] != "neodesk_"+string(c.Category) ||
			!contains(c.Groups, "neodesk_correlation") {
			t.Errorf("%s: groups %v", what, c.Groups)
		}
		if len(c.On) == 0 && len(c.Stock) == 0 || len(c.On) > 0 && len(c.Stock) > 0 {
			t.Errorf("%s: hangs on nothing, or on rows and Wazuh's rules at once", what)
		}
		if len(c.Stock) > 0 && (!c.Endpoint || c.FollowsGroup == "") {
			t.Errorf("%s: hangs on Wazuh's rules without following a row in the endpoint file", what)
		}
		for _, id := range c.Stock {
			if id < 1 || id >= 100000 {
				t.Errorf("%s: %d is no id of Wazuh's own ruleset", what, id)
			}
		}
		// A group to hang on is the one the rule counts by, which build
		// puts on exactly the counted rows; they must be the rows of On
		if c.OnGroup != "" {
			on, _ := Resolve(c.On)
			counted, _ := Resolve(c.Counts)
			if c.OnGroup != c.CountGroup || fmt.Sprint(on) != fmt.Sprint(counted) {
				t.Errorf("%s: hangs on group %s, which is not on exactly the rows of On", what, c.OnGroup)
			}
		}
		counts := c.Frequency > 0 || c.CountGroup != "" || len(c.Counts) > 0 || c.After != NoParent || c.FollowsGroup != ""
		switch {
		case c.Frequency == 1 || c.Frequency < 0:
			t.Errorf("%s: frequency %d", what, c.Frequency)
		case c.Frequency > 0 && len(c.Counts) == 0:
			t.Errorf("%s: frequency without counted rows", what)
		case len(c.Counts) > 0 && c.After != NoParent:
			t.Errorf("%s: counts rows and follows a rule", what)
		case counts && c.Timeframe <= 0:
			t.Errorf("%s: counts without a time frame", what)
		case !counts && (c.Timeframe != 0 || len(c.Same) > 0 || len(c.Different) > 0):
			t.Errorf("%s: a time frame or same and different fields without counting", what)
		}
		if c.FollowsGroup != "" {
			// the group is on rows with a rule and on no rule that counts
			carried := 0
			for _, r := range Rows() {
				if contains(r.Groups, c.FollowsGroup) && r.Parent != NoParent {
					carried++
				}
			}
			if carried == 0 || c.After != NoParent || len(c.Counts) > 0 || c.Frequency > 0 {
				t.Errorf("%s: follows group %s, which %d rows carry", what, c.FollowsGroup, carried)
			}
		} else if c.After != NoParent && (c.After >= c.Offset || !offsets[c.After]) {
			t.Errorf("%s: follows %d, which is no earlier correlation rule", what, c.After)
		}
		if on, _ := Resolve(c.Counts); len(on) > 1 && c.CountGroup == "" {
			t.Errorf("%s: counts %d rules without a group (if_matched_sid takes one id)", what, len(on))
		}
		for _, f := range append(append([]string(nil), c.Same...), c.Different...) {
			if !fields[f] || !strings.HasPrefix(f, "neodesk.") {
				t.Errorf("%s: same or different field %q is not in the field table", what, f)
			}
		}
		for _, p := range c.Patterns {
			// a rule on Wazuh's rules matches what Wazuh's decoders decode
			stockField := len(c.Stock) > 0 && !strings.HasPrefix(p.Field, "neodesk")
			if !fields[p.Field] && !stockField || strings.ContainsAny(p.Pattern, "<>&") || !strings.HasPrefix(p.Pattern, "^") || !strings.HasSuffix(p.Pattern, `\z`) {
				t.Errorf("%s: pattern %q on %q", what, p.Pattern, p.Field)
			}
			if _, err := regexp.Compile(strings.TrimSuffix(p.Pattern, `\z`) + "$"); err != nil {
				t.Errorf("%s: pattern %q: %v", what, p.Pattern, err)
			}
		}
		for _, l := range c.Lists {
			decoded := c.Endpoint && contains(DecodedFields, l.Field)
			if !listed[l.List] || (l.Lookup != MatchKey && l.Lookup != NotMatchKey) || (!fields[l.Field] && l.Field != "integration" && !decoded) {
				t.Errorf("%s: list check %+v", what, l)
			}
			// A lookup for absence alerts on every event while the list
			// is empty, unless the rule also needs the list kept
			if l.Lookup == NotMatchKey {
				maintained := false
				for _, m := range c.Lists {
					maintained = maintained || (m.List == l.List && m.Field == "integration" && m.Lookup == MatchKey)
				}
				if !maintained {
					t.Errorf("%s: looks for absence in %s without checking that NeoDesk keeps the list", what, l.List)
				}
			}
		}
		if c.Time != "" && !clockTime.MatchString(c.Time) || c.Weekday != "" && !clockWeekday.MatchString(c.Weekday) {
			t.Errorf("%s: time %q or weekday %q", what, c.Time, c.Weekday)
		}
		if (c.Frequency > 0 || c.Timeframe > 0 || c.Time != "" || c.Weekday != "" || len(c.Patterns) > 0) && len(c.Constants) == 0 {
			t.Errorf("%s: thresholds without the reason for their value", what)
		}
		for _, k := range c.Constants {
			if k.Name == "" || k.Value == "" || k.Reason == "" {
				t.Errorf("%s: constant %+v", what, k)
			}
		}
		if c.Catches == "" || c.Misses == "" {
			t.Errorf("%s: no word on what it catches and misses", what)
		}
	}
}

// A rule hangs only on rows it can be reached from: Wazuh tries the
// children of a rule highest level first and, of the same level, the one
// loaded first, so a row's own action rule of the same or a higher level
// would take every event before the correlation rule unless the
// correlation rule also hangs on it. A row a Chained ref leaves out is
// meant to: its events are none of the rule's.
func TestCorrelationRulesAreReachable(t *testing.T) {
	for _, c := range Correlations() {
		if !c.Active() {
			continue
		}
		parents, _ := Resolve(c.On)
		on := map[int]bool{}
		for _, p := range parents {
			on[p] = true
		}
		for _, r := range Rows() {
			leftOut := slices.ContainsFunc(c.On, func(ref Ref) bool { return ref.Children && !ref.takes(r) })
			if on[r.Parent] && !on[r.Offset] && !leftOut && r.Level >= c.Level {
				t.Errorf("%s (level %d) hangs on %d, whose child %s %s has level %d and takes its events first",
					c.Key, c.Level, r.Parent, r.Kind, r.Key, r.Level)
			}
		}
		if len(parents) == 0 && len(c.Stock) == 0 {
			t.Errorf("%s: active, but hangs on no rule", c.Key)
		}
	}
}

// The group a rule counts by is on exactly the rows it counts, so
// if_matched_group sees no other events of the pack.
func TestCountGroupsAreOnTheCountedRows(t *testing.T) {
	for _, c := range Correlations() {
		if c.CountGroup == "" {
			continue
		}
		counted, _ := Resolve(c.Counts)
		want := map[int]bool{}
		for _, o := range counted {
			want[o] = true
		}
		var extra, missing []string
		for _, r := range Rows() {
			if r.Parent == NoParent {
				continue // no rule yet; the group is ready for it
			}
			has := contains(r.Groups, c.CountGroup)
			switch {
			case has && !want[r.Offset]:
				extra = append(extra, r.Key)
			case !has && want[r.Offset]:
				missing = append(missing, r.Key)
			}
		}
		if len(extra) > 0 || len(missing) > 0 {
			t.Errorf("%s: group %s is on rows it doesn't count %v and missing on rows it counts %v", c.Key, c.CountGroup, extra, missing)
		}
		if len(counted) == 0 {
			t.Errorf("%s: counts no row", c.Key)
		}
	}
}

// A rule is pending only for rows the catalogue lacks: the event types of
// plan A2 not merged yet. When they come, the rule and its sequences are
// written.
func TestPendingCorrelations(t *testing.T) {
	held := 0
	for _, c := range Correlations() {
		if c.Held != "" {
			held++
			if c.Active() {
				t.Errorf("%s: held but active", c.Key)
			}
		}
		for _, p := range c.Pending {
			if _, ok := Lookup(p.Kind, p.Key); ok {
				t.Errorf("%s: pending on %s %s, which has a row", c.Key, p.Kind, p.Key)
			}
		}
		if c.Active() != (len(c.Sequences) > 0) {
			t.Errorf("%s: active %v with %d sequences", c.Key, c.Active(), len(c.Sequences))
		}
	}
	// 903 waits for a stable account id on the fleet events (W48), also
	// now that fleet.task_started is in the catalogue
	for _, c := range Correlations() {
		if c.Offset == 903 && (c.Held == "" || len(c.Pending) > 0) {
			t.Errorf("903: held %q, pending %v", c.Held, c.Pending)
		}
	}
	if held == 0 {
		t.Error("no held rule")
	}
}

// Every active rule has a sequence that ends in it and near misses that
// don't; every step's event passes the field table and expects a rule
// the pack has.
func TestSequences(t *testing.T) {
	correlations := map[int]CorrelationRow{}
	for _, c := range Correlations() {
		correlations[c.Offset] = c
	}
	rules := map[int]bool{}
	for _, r := range Rows() {
		if r.Parent != NoParent {
			rules[r.Offset] = true
		}
	}
	listed := map[string]bool{}
	for _, l := range Lists() {
		listed[l.Name] = true
	}
	for _, c := range Correlations() {
		if !c.Active() {
			continue
		}
		var fires, quiet int
		names := map[string]bool{}
		for _, s := range c.Sequences {
			what := c.Key + ": " + s.Name
			if names[s.Name] || s.Name == "" {
				t.Errorf("%s: name twice or empty", what)
			}
			names[s.Name] = true
			if len(s.Steps) == 0 {
				t.Errorf("%s: no steps", what)
				continue
			}
			for list, lines := range s.Lists {
				if !listed[list] {
					t.Errorf("%s: list %s", what, list)
				}
				for _, line := range lines {
					if !strings.Contains(line, ":") {
						t.Errorf("%s: list line %q has no colon", what, line)
					}
				}
			}
			for i, st := range s.Steps {
				if st.Stock != nil {
					if !c.Queue || st.Event != nil || st.Agent == "" || (st.Offset == NoParent) == (st.StockRule == 0) {
						t.Errorf("%s step %d: an agent's own event needs the queue, an agent and one expectation", what, i+1)
					}
					if st.Offset == NoParent {
						continue
					}
				} else if err := Check(st.Event); err != nil {
					t.Errorf("%s step %d: %v", what, i+1, err)
				}
				if c.Queue && st.Agent == "" {
					t.Errorf("%s step %d: no agent", what, i+1)
				}
				for _, o := range append([]int{st.Offset}, clockOffsets(st)...) {
					if _, ok := correlations[o]; !ok && !rules[o] {
						t.Errorf("%s step %d: expects offset %d, which is no rule", what, i+1, o)
					}
				}
			}
			raises := false
			for _, st := range s.Steps {
				raises = raises || st.Offset == c.Offset || contains(clockStrings(st, c.Offset), "x")
			}
			if raises != s.Fires {
				t.Errorf("%s: fires %v, but a step raising the rule: %v", what, s.Fires, raises)
			}
			if s.Fires {
				fires++
			} else {
				quiet++
			}
		}
		if fires == 0 || quiet == 0 {
			t.Errorf("%s: %d sequences that fire and %d that must not; want both", c.Key, fires, quiet)
		}
	}
}

func clockOffsets(s Step) []int {
	var out []int
	for _, c := range s.Clocks {
		out = append(out, c.Offset)
	}
	return out
}

// clockStrings marks with "x" a clock case that names offset.
func clockStrings(s Step, offset int) []string {
	var out []string
	for _, c := range s.Clocks {
		if c.Offset == offset {
			out = append(out, "x")
		}
	}
	return out
}

// The lists have names Wazuh's API takes and patterns that keep their
// lines to what a CDB list reads back.
func TestLists(t *testing.T) {
	names := map[string]bool{}
	for _, l := range Lists() {
		if !listName.MatchString(l.Name) || names[l.Name] {
			t.Errorf("list %q: name twice or not neodesk-words", l.Name)
		}
		names[l.Name] = true
		if l.Key == "" || l.Value == "" || l.Description == "" {
			t.Errorf("list %s: key, value or description missing", l.Name)
		}
		for _, p := range []string{l.KeyPattern, l.ValuePattern} {
			re, err := regexp.Compile(p)
			if err != nil || !strings.HasPrefix(p, "^") || !strings.HasSuffix(p, "$") {
				t.Errorf("list %s: pattern %q: %v", l.Name, p, err)
				continue
			}
			// No pattern lets through a line break, and a key no colon
			// outside double quotes or a quote inside
			for _, bad := range []string{"a\nb", "a\rb"} {
				if re.MatchString(bad) {
					t.Errorf("list %s: pattern %q takes %q", l.Name, p, bad)
				}
			}
		}
		key := regexp.MustCompile(l.KeyPattern)
		for _, bad := range []string{"a:b", `a"b`, "", " a"} {
			if key.MatchString(bad) {
				t.Errorf("list %s: key pattern takes %q", l.Name, bad)
			}
		}
	}
	// The placeholder: a line Wazuh's API takes, and a key no list's key
	// pattern allows, so it never meets a real device, account, address or
	// agent; not the marker that NeoDesk keeps a list
	api := regexp.MustCompile(APIListLine)
	pk, _, _ := strings.Cut(Placeholder, ":")
	if !api.MatchString(Placeholder) || Placeholder == ListMaintained || pk == "neodesk" {
		t.Errorf("placeholder %q", Placeholder)
	}
	for _, l := range Lists() {
		if regexp.MustCompile(l.KeyPattern).MatchString(pk) {
			t.Errorf("list %s: its key pattern takes the placeholder's key %q", l.Name, pk)
		}
	}
	// What NeoDesk may write fits what the API takes: a value with a colon
	// or a quote would be refused
	for _, l := range Lists() {
		for _, v := range []string{"a:b", `a"b`} {
			if regexp.MustCompile(l.ValuePattern).MatchString(v) {
				t.Errorf("list %s: value pattern takes %q, which Wazuh's API refuses", l.Name, v)
			}
		}
		for _, line := range []string{"123456789:Domain controller", `"2001:db8::10":relay`, ListMaintained} {
			if !api.MatchString(line) {
				t.Errorf("Wazuh's API pattern refuses %q", line)
			}
		}
	}
	for _, want := range []string{ListServers, ListCriticalDevices, ListOperators, ListDeviceAgents, ListWorkHours} {
		if !names[want] {
			t.Errorf("no list %s", want)
		}
	}
	// The test entries of the sequences fit the patterns NeoDesk writes by
	for _, c := range Correlations() {
		for _, s := range c.Sequences {
			for list, lines := range s.Lists {
				for _, line := range lines {
					if line == ListMaintained || line == Placeholder {
						continue
					}
					k, v, _ := strings.Cut(line, ":")
					if strings.HasPrefix(line, `"`) {
						end := strings.Index(line[1:], `"`) + 2
						k, v = line[:end], line[end+1:]
					}
					for _, l := range Lists() {
						if l.Name == list && (!regexp.MustCompile(l.KeyPattern).MatchString(k) || !regexp.MustCompile(l.ValuePattern).MatchString(v)) {
							t.Errorf("%s %s: line %q doesn't fit list %s", c.Key, s.Name, line, list)
						}
					}
				}
			}
		}
	}
}
