package catalogue

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"unicode"
)

var update = flag.Bool("update", false, "append newly given offsets to testdata/rule-ids.tsv")

const ledgerPath = "testdata/rule-ids.tsv"

func readLedger(t *testing.T) []LedgerEntry {
	t.Helper()
	f, err := os.Open(ledgerPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	l, err := ParseLedger(f)
	if err != nil {
		t.Fatalf("%s: %v", ledgerPath, err)
	}
	return l
}

// An offset keeps what it was given to, also after that is gone, and an
// event type or action keeps its offset when it comes back. -update
// appends what is new only when nothing else is wrong.
func TestRuleIDsAreGivenOnce(t *testing.T) {
	ledger := readLedger(t)
	problems, added := LedgerProblems(ledger, Given())
	for _, p := range problems {
		t.Error(p)
	}
	if len(problems) > 0 {
		if *update {
			t.Log("nothing appended: fix the problems first")
		}
		return
	}
	if len(added) == 0 {
		return
	}
	if !*update {
		for _, a := range added {
			t.Errorf("%s (offset %d) is not in %s: run go test -run TestRuleIDsAreGivenOnce -update", a.identity(), a.Offset, ledgerPath)
		}
		return
	}
	f, err := os.OpenFile(ledgerPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range added {
		if _, err := fmt.Fprintln(f, e); err != nil {
			f.Close()
			t.Fatalf("writing %s: %v", ledgerPath, err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatalf("writing %s: %v", ledgerPath, err)
	}
	t.Logf("appended %d offsets to %s", len(added), ledgerPath)
}

func TestLedgerProblems(t *testing.T) {
	good := Given()
	if p, a := LedgerProblems(good, Given()); len(p) > 0 || len(a) > 0 {
		t.Fatalf("the catalogue against its own entries: %v, %v", p, a)
	}
	// An action that comes back must take its old offset: here the ledger
	// gave role_changed another offset than the row has.
	moved := append([]LedgerEntry(nil), good...)
	for i := range moved {
		if moved[i].Key == "role_changed" {
			moved[i].Offset = 899
		}
	}
	if p, _ := LedgerProblems(moved, Given()); !strings.Contains(strings.Join(p, "\n"), "audit_action role_changed has offset") {
		t.Fatalf("returning action with a new offset: %v", p)
	}
	// An offset retired from one action can't go to another.
	taken := append([]LedgerEntry(nil), good...)
	for i := range taken {
		if taken[i].Key == "role_changed" {
			taken[i].Key = "role_renamed_long_ago"
		}
	}
	if p, _ := LedgerProblems(taken, Given()); !strings.Contains(strings.Join(p, "\n"), "was given to audit_action role_renamed_long_ago") {
		t.Fatalf("offset of a retired action given again: %v", p)
	}
	// Without its line the row is new; with a line gone nothing else is wrong.
	short := good[:len(good)-1]
	if p, a := LedgerProblems(short, Given()); len(p) > 0 || len(a) != 1 {
		t.Fatalf("one line missing: %v, %v", p, a)
	}
	// Two new rows of one action: nothing may be appended.
	twice := append(Given(), LedgerEntry{702, "audit_action", "new_action"}, LedgerEntry{703, "audit_action", "new_action"})
	if p, a := LedgerProblems(good, twice); !strings.Contains(strings.Join(p, "\n"), "audit_action new_action has two rows") {
		t.Fatalf("two rows of one action: %v, %v", p, a)
	}
}

func TestCompareLedgers(t *testing.T) {
	older := []LedgerEntry{{0, "root", "neodesk"}, {200, "audit_action", "a"}, {201, "audit_action", "b"}}
	same := append(append([]LedgerEntry(nil), older...), LedgerEntry{202, "audit_action", "c"})
	if p := CompareLedgers(older, same); len(p) > 0 {
		t.Fatalf("appended line: %v", p)
	}
	cases := map[string][]LedgerEntry{
		"offset 201 (audit_action b) is gone": {{0, "root", "neodesk"}, {200, "audit_action", "a"}},
		"audit_action b moved from offset 201 to 202": {{0, "root", "neodesk"}, {200, "audit_action", "a"},
			{202, "audit_action", "b"}},
		"offset 201 was audit_action b and is now audit_action c": {{0, "root", "neodesk"}, {200, "audit_action", "a"},
			{201, "audit_action", "c"}},
	}
	for want, newer := range cases {
		if p := CompareLedgers(older, newer); !strings.Contains(strings.Join(p, "\n"), want) {
			t.Errorf("want %q, got %v", want, p)
		}
	}
}

// A full block means the next row has no id: make room before it comes.
func TestBlocksHaveRoom(t *testing.T) {
	ledger := readLedger(t)
	bs := Blocks()
	for i, b := range bs {
		if b.First < 0 || b.Last >= Size || b.First > b.Last {
			t.Errorf("block %s (%d to %d) is outside 0 to %d", b.Name, b.First, b.Last, Size-1)
		}
		if i > 0 && b.First != bs[i-1].Last+1 {
			t.Errorf("blocks %s and %s don't meet", bs[i-1].Name, b.Name)
		}
		if b.Name != CorrelationBlock().Name && NextFree(b, ledger) < 0 {
			t.Errorf("block %s (%d to %d) is full", b.Name, b.First, b.Last)
		}
	}
}

var mitreID = regexp.MustCompile(`^T[0-9]{4}(\.[0-9]{3})?$`)

func TestRowsAreWellFormed(t *testing.T) {
	cats := map[Category]bool{}
	for _, c := range Categories() {
		cats[c.Category] = true
	}
	keys := map[Kind]map[string]bool{Event: {}, AuditAction: {}}
	for _, r := range Rows() {
		what := string(r.Kind) + " " + r.Key
		if r.Key == "" || keys[r.Kind] == nil {
			t.Errorf("%s: no key or kind", what)
			continue
		}
		if keys[r.Kind][r.Key] {
			t.Errorf("%s twice", what)
		}
		keys[r.Kind][r.Key] = true
		if !cats[r.Category] {
			t.Errorf("%s: category %q", what, r.Category)
		}
		if r.Level < 3 || r.Level > 15 {
			t.Errorf("%s: level %d is outside 3 to 15", what, r.Level)
		}
		d := r.Description
		if d == "" || !unicode.IsUpper([]rune(d)[0]) || strings.HasSuffix(d, ".") || len(d) > 100 {
			t.Errorf("%s: description %q: a capital first, no full stop, at most 100 bytes", what, d)
		}
		for _, m := range r.MITRE {
			if !mitreID.MatchString(m) {
				t.Errorf("%s: MITRE id %q", what, m)
			}
		}
		// MITRE only where something suspicious is described
		if len(r.MITRE) > 0 && r.Level < 8 {
			t.Errorf("%s: MITRE %v on a row of level %d", what, r.MITRE, r.Level)
		}
		if len(r.Groups) < 2 || r.Groups[0] != "neodesk" || r.Groups[1] != "neodesk_"+string(r.Category) {
			t.Errorf("%s: groups %v", what, r.Groups)
		}
		switch {
		case r.Kind == Event:
			if r.Type != r.Key || r.Feeds != nil || r.Historical {
				t.Errorf("%s: type %s, feeds %v, historical %v", what, r.Type, r.Feeds, r.Historical)
			}
		case len(r.Feeds) == 0:
			t.Errorf("%s: no feed", what)
		case r.Feeds[0] == AuditLog:
			if r.Type != auditType(r.Key) {
				t.Errorf("%s: type %s", what, r.Type)
			}
			// A sign-in step reaches its rule through the sign-in category.
			if strings.HasPrefix(r.Type, "signin.") && r.Category != SignIn {
				t.Errorf("%s: a sign-in step of category %s", what, r.Category)
			}
		case r.CarriedBy != "" || r.Historical:
			if r.Type != "" || r.Parent != NoParent {
				t.Errorf("%s: nothing sends it from the server events, but type %q and parent %d", what, r.Type, r.Parent)
			}
		default:
			if r.Type != auditEntry || r.Parent == NoParent {
				t.Errorf("%s: the server events feed sends it, but type %q and parent %d", what, r.Type, r.Parent)
			}
		}
	}
}

// The tags rows may carry, as Wazuh's own rules number them. A tag
// outside this list is a typo or needs adding here on purpose.
var knownTags = map[string][]string{
	"pci_dss":     {"10.2.1", "10.2.2", "10.2.3", "10.2.4", "10.2.5", "10.2.6", "10.2.7", "10.7"},
	"gdpr":        {"II_5.1.e", "IV_32.2"},
	"hipaa":       {"164.308.a.5.ii.C", "164.310.d.1", "164.312.a.1", "164.312.b", "164.312.d"},
	"nist_800_53": {"AC.2", "AC.3", "AC.6", "AC.7", "AC.12", "AC.17", "AU.2", "AU.9", "AU.11", "CM.3", "CM.8", "CP.9", "IA.5", "MP.7", "SI.4"},
	"tsc":         {"A1.2", "CC6.1", "CC6.2", "CC6.3", "CC6.7", "CC7.2", "CC8.1"},
}

// Tags that only fit one kind of event, and the rows that may carry them:
// 10.2.6 marks the start and stop of an audit log (the server events log,
// and the device audit file switched on or off), 10.2.1 needs access to
// cardholder data, which no NeoDesk event shows.
var narrowTags = map[string][]string{
	"10.2.6": {"server_start", "server_stop", "client.audit_changed"},
	"10.2.1": {},
}

func TestNarrowTagsStayNarrow(t *testing.T) {
	for _, r := range Rows() {
		for tag, keys := range narrowTags {
			if contains(r.Compliance.PCIDSS, tag) && !contains(keys, r.Key) {
				t.Errorf("%s %s carries PCI DSS %s, which only %v may", r.Kind, r.Key, tag, keys)
			}
		}
	}
}

func TestComplianceTagsAreKnown(t *testing.T) {
	for _, r := range Rows() {
		for name, tags := range map[string][]string{"pci_dss": r.Compliance.PCIDSS, "gdpr": r.Compliance.GDPR,
			"hipaa": r.Compliance.HIPAA, "nist_800_53": r.Compliance.NIST80053, "tsc": r.Compliance.TSC} {
			for _, tag := range tags {
				if !contains(knownTags[name], tag) {
					t.Errorf("%s %s: %s tag %q is not known", r.Kind, r.Key, name, tag)
				}
			}
		}
		// Detections and changes to access are what the requirements ask
		// to log, so they carry tags.
		if r.Level >= 5 && r.Compliance.Empty() && r.Category != Alert && r.Category != Support && r.Category != Fleet {
			t.Errorf("%s %s: level %d without compliance tags", r.Kind, r.Key, r.Level)
		}
	}
}

// sampleOf decodes a sample to its fields, dotted, with their values.
func sampleOf(t *testing.T, b []byte) map[string]string {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	var walk func(prefix string, v map[string]any)
	walk = func(prefix string, v map[string]any) {
		for k, x := range v {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			if o, ok := x.(map[string]any); ok {
				walk(p, o)
			} else {
				out[p] = fmt.Sprint(x)
			}
		}
	}
	walk("", m)
	return out
}

func TestSamplesPassTheFieldTable(t *testing.T) {
	for _, r := range Rows() {
		b := Sample(r)
		if err := Check(b); err != nil {
			t.Errorf("%s %s: sample breaks the field table: %v", r.Kind, r.Key, err)
			continue
		}
		s := sampleOf(t, b)
		if r.Type != "" && s["neodesk.event.type"] != r.Type || s["neodesk.event.category"] != string(r.Category) {
			t.Errorf("%s %s: sample has type %s and category %s", r.Kind, r.Key, s["neodesk.event.type"], s["neodesk.event.category"])
		}
		if r.Kind == AuditAction && (s["neodesk.audit.action"] != r.Key || s["neodesk.event.action"] != r.Key) {
			t.Errorf("%s: sample doesn't carry the action", r.Key)
		}
		// Server events have no place in the audit log's hash chain.
		hasChain := s["neodesk.audit.seq"] != ""
		if r.Kind == AuditAction && hasChain != (r.Feeds[0] == AuditLog) {
			t.Errorf("%s: sample with chain %v, feeds %v", r.Key, hasChain, r.Feeds)
		}
	}
	vectors := Vectors()
	n := 0
	for _, r := range Rows() {
		if r.Parent == NoParent {
			continue
		}
		v := vectors[n]
		n++
		if v.Key != r.Key || v.Kind != r.Kind || v.Offset != r.Offset || v.Level != r.Level ||
			strings.Join(v.Groups, ",") != strings.Join(r.Groups, ",") || string(v.Event) != string(Sample(r)) {
			t.Fatalf("vector %d is %s %s, row is %s %s", n, v.Kind, v.Key, r.Kind, r.Key)
		}
	}
	if n != len(vectors) {
		t.Fatalf("%d vectors for %d rows with a rule", len(vectors), n)
	}
}

// notSentYet are the blocks of the field table no producer fills today,
// with what will fill them (plan A2). The test fails when one shows up in
// a sample, so the list stays true.
var notSentYet = map[string]string{}

// Phase 2 tests the rules with the samples, so every block a producer
// sends is in one of them.
func TestEveryBlockIsInASample(t *testing.T) {
	in := map[string]bool{}
	fieldsIn := map[string]bool{}
	for _, r := range Rows() {
		for p := range sampleOf(t, Sample(r)) {
			fieldsIn[p] = true
			if i := strings.LastIndex(p, "."); i > 0 {
				in[p[:i]] = true
			}
		}
	}
	blocks := map[string]bool{}
	for _, f := range Fields() {
		if i := strings.LastIndex(f.Path, "."); i > 0 && f.Path != FieldsWildcard {
			blocks[f.Path[:i]] = true
		}
	}
	for b := range blocks {
		switch why, later := notSentYet[b]; {
		case later && in[b]:
			t.Errorf("block %s is in a sample: take it off notSentYet", b)
		case !later && !in[b]:
			t.Errorf("block %s is in no sample", b)
		case later:
			t.Logf("block %s comes with %s", b, why)
		}
	}
	for _, f := range []string{"neodesk.target_user.id", "neodesk.org.id", "neodesk.signin.second_factor", "neodesk.link"} {
		if !fieldsIn[f] {
			t.Errorf("%s is in no sample", f)
		}
	}
}

// node is a rule of the tree as the test walks it.
type node struct {
	offset int
	parent int
	match  []Predicate
	name   string
}

func tree() map[int]node {
	nodes := map[int]node{}
	r := Root()
	nodes[r.Offset] = node{r.Offset, r.Parent, r.Match, "root"}
	for _, c := range Categories() {
		nodes[c.Offset] = node{c.Offset, c.Parent, c.Match, "category " + string(c.Category)}
	}
	for _, x := range Rows() {
		if x.Parent != NoParent {
			nodes[x.Offset] = node{x.Offset, x.Parent, x.Match, string(x.Kind) + " " + x.Key}
		}
	}
	return nodes
}

func holds(m []Predicate, s map[string]string) bool {
	for _, p := range m {
		if (s[p.Field] == p.Value) == p.Negate {
			return false
		}
	}
	return true
}

// Each vector goes down the tree to its own rule: at every rule on the
// way exactly the next one of its children matches, and none of its own
// children does. contrib/wazuh/check.sh checks that Wazuh picks children
// this way on real managers.
func TestRuleTree(t *testing.T) {
	nodes := tree()
	children := map[int][]node{}
	for _, n := range nodes {
		if n.parent != NoParent {
			if _, ok := nodes[n.parent]; !ok {
				t.Errorf("%s: parent %d is no rule", n.name, n.parent)
			}
			children[n.parent] = append(children[n.parent], n)
		}
	}
	for _, v := range Vectors() {
		s := sampleOf(t, v.Event)
		var path []node
		for o := v.Offset; o != NoParent; o = nodes[o].parent {
			path = append([]node{nodes[o]}, path...)
			if len(path) > 10 {
				t.Fatalf("%s: the tree has a loop", v.Key)
			}
		}
		if path[0].offset != RootOffset {
			t.Errorf("%s %s: does not hang under the root", v.Kind, v.Key)
			continue
		}
		if !holds(path[0].match, s) {
			t.Errorf("%s %s: the root rule doesn't match", v.Kind, v.Key)
		}
		for i := 0; i < len(path); i++ {
			var matched []string
			for _, c := range children[path[i].offset] {
				if holds(c.match, s) {
					matched = append(matched, c.name)
				}
			}
			switch {
			case i == len(path)-1 && len(matched) > 0:
				t.Errorf("%s %s: its sample also matches %v under its own rule", v.Kind, v.Key, matched)
			case i < len(path)-1 && (len(matched) != 1 || matched[0] != path[i+1].name):
				t.Errorf("%s %s: under %s the sample matches %v, want only %s", v.Kind, v.Key, path[i].name, matched, path[i+1].name)
			}
		}
	}
}

// Generators write files from the walk, so its order is fixed and what
// they get can't change the catalogue.
func TestWalkIsStable(t *testing.T) {
	rows := Rows()
	for i := 1; i < len(rows); i++ {
		if rows[i].Offset <= rows[i-1].Offset {
			t.Fatalf("rows out of order at %s %s", rows[i].Kind, rows[i].Key)
		}
	}
	rows[0].Groups[0] = "changed"
	rows[0].Match[0].Value = "changed"
	rows[0].Compliance.PCIDSS = append(rows[0].Compliance.PCIDSS, "changed")
	if again := Rows(); again[0].Groups[0] != "neodesk" || again[0].Match[0].Value == "changed" ||
		contains(again[0].Compliance.PCIDSS, "changed") {
		t.Fatal("Rows hands out the catalogue itself")
	}
	f := Fields()
	f[0].Values[0] = "changed"
	if Fields()[0].Values[0] != "neodesk" {
		t.Fatal("Fields hands out the table itself")
	}
	b := Blocks()
	b[1].Last = 60
	if EventBlock().Last != 199 || Blocks()[1].Last != 199 {
		t.Fatal("Blocks hands out the blocks themselves")
	}
	c := Categories()
	c[0].Match[0].Value = "changed"
	if Categories()[0].Match[0].Value == "changed" {
		t.Fatal("Categories hands out the rules themselves")
	}
	r, ok := Lookup(AuditAction, "role_changed")
	if !ok || r.Kind != AuditAction || r.Type != "audit.entry" {
		t.Fatalf("Lookup role_changed: %+v %v", r, ok)
	}
	if _, ok := Lookup(Event, "role_changed"); ok {
		t.Fatal("Lookup found an audit action as an event")
	}
	if string(Sample(r)) != string(Sample(r)) {
		t.Fatal("Sample is not the same twice")
	}
}

// TestCarriedByNamesAnEventType: a server events action that an event type
// of the queue carries names a row of that type, and only server events
// rows name one.
func TestCarriedByNamesAnEventType(t *testing.T) {
	n := 0
	for _, r := range Rows() {
		if r.CarriedBy == "" {
			continue
		}
		n++
		if r.Kind != AuditAction || len(r.Feeds) == 0 || r.Feeds[0] != ServerEvents {
			t.Errorf("%s: only server events actions are carried by an event type", r.Key)
		}
		if _, ok := Lookup(Event, r.CarriedBy); !ok {
			t.Errorf("%s: carried by %s, which has no row", r.Key, r.CarriedBy)
		}
	}
	if n == 0 {
		t.Error("no action is carried by an event type")
	}
}
