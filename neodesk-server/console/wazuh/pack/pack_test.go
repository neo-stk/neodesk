package pack

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
)

var update = flag.Bool("update", false, "rewrite contrib/wazuh/pack and append the pack's version to versions.tsv")

// packDir is where the default build is checked in.
var packDir = filepath.Join("..", "..", "..", "..", "contrib", "wazuh", "pack")

// The files in contrib/wazuh/pack are what the generator writes now, and
// versions.tsv names their version. -update rewrites them.
func TestPackIsCheckedIn(t *testing.T) {
	src, err := sources()
	if err != nil {
		t.Fatal(err)
	}
	_, sum, err := src.build(DefaultBase)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := parseVersions(versionsTSV)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := versionOf(entries, sum); !ok {
		if !*update {
			t.Fatalf("the pack changed and versions.tsv doesn't name it (SHA-256 %s): "+
				"run go test ./console/wazuh/pack -run TestPackIsCheckedIn -update", sum)
		}
		versionsTSV = append(versionsTSV, fmt.Sprintf("%d\t%s\n", len(entries)+1, sum)...)
		if err := os.WriteFile("versions.tsv", versionsTSV, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p, err := Generate(Options{})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, f := range p.Files {
		want[f.Name] = true
		path := filepath.Join(packDir, f.Name)
		got, err := os.ReadFile(path)
		if err == nil && bytes.Equal(got, f.Data) {
			continue
		}
		if !*update {
			t.Errorf("%s differs from what the generator writes: run go test ./console/wazuh/pack -run TestPackIsCheckedIn -update", path)
			continue
		}
		if err := os.MkdirAll(packDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, f.Data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	entriesOnDisk, err := os.ReadDir(packDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entriesOnDisk {
		if !want[e.Name()] {
			t.Errorf("%s is in %s but not in the pack", e.Name(), packDir)
		}
	}
}

// rulesOf parses a rules file with encoding/xml: it must be valid XML.
type xmlRules struct {
	XMLName xml.Name `xml:"group"`
	Name    string   `xml:"name,attr"`
	Rules   []struct {
		ID     int    `xml:"id,attr"`
		Level  int    `xml:"level,attr"`
		IfSID  string `xml:"if_sid"`
		Fields []struct {
			Name   string `xml:"name,attr"`
			Type   string `xml:"type,attr"`
			Negate string `xml:"negate,attr"`
			Value  string `xml:",chardata"`
		} `xml:"field"`
		Description string   `xml:"description"`
		MITRE       []string `xml:"mitre>id"`
		Group       string   `xml:"group"`
	} `xml:"rule"`
}

func parseRules(t *testing.T, data []byte) xmlRules {
	t.Helper()
	var r xmlRules
	dec := xml.NewDecoder(bytes.NewReader(data))
	dec.Strict = true
	if err := dec.Decode(&r); err != nil {
		t.Fatalf("rules file is no valid XML: %v", err)
	}
	// Nothing after the group but white space
	if tok, err := dec.Token(); err != io.EOF {
		if cd, ok := tok.(xml.CharData); !ok || len(bytes.TrimSpace(cd)) > 0 {
			t.Fatalf("something after the group: %v %v", tok, err)
		}
	}
	return r
}

func generate(t *testing.T, base int) *Pack {
	t.Helper()
	p, err := Generate(Options{Base: base})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func file(t *testing.T, p *Pack, name string) []byte {
	t.Helper()
	f, ok := p.File(name)
	if !ok {
		t.Fatalf("no %s in the pack", name)
	}
	return f.Data
}

// Every row with a parent becomes one rule with its id, level, parent,
// matches, groups, compliance tags and MITRE ids; rows without one make
// none; no id is there twice.
func TestRulesFollowTheCatalogue(t *testing.T) {
	p := generate(t, 0)
	parsed := parseRules(t, file(t, p, RulesFile))
	if parsed.Name != "neodesk," {
		t.Errorf("group name %q", parsed.Name)
	}
	byID := map[int]int{}
	for i, r := range parsed.Rules {
		if _, dup := byID[r.ID]; dup {
			t.Errorf("rule id %d twice", r.ID)
		}
		byID[r.ID] = i
	}
	wantRules := 1 + len(catalogue.Categories())
	for _, row := range catalogue.Rows() {
		id := DefaultBase + row.Offset
		i, ok := byID[id]
		if row.Parent == catalogue.NoParent {
			if ok {
				t.Errorf("%s %s has no parent but rule %d", row.Kind, row.Key, id)
			}
			continue
		}
		wantRules++
		if !ok {
			t.Errorf("%s %s: no rule %d", row.Kind, row.Key, id)
			continue
		}
		r := parsed.Rules[i]
		if r.Level != row.Level {
			t.Errorf("rule %d: level %d, want %d", id, r.Level, row.Level)
		}
		if r.IfSID != strconv.Itoa(DefaultBase+row.Parent) {
			t.Errorf("rule %d: if_sid %q, want %d", id, r.IfSID, DefaultBase+row.Parent)
		}
		if r.Description != "NeoDesk: "+row.Description {
			t.Errorf("rule %d: description %q", id, r.Description)
		}
		if len(r.Fields) != len(row.Match) {
			t.Errorf("rule %d: %d fields, want %d", id, len(r.Fields), len(row.Match))
		} else {
			for j, f := range r.Fields {
				m := row.Match[j]
				if f.Name != m.Field || f.Type != "pcre2" || (f.Negate == "yes") != m.Negate || !matchesOnly(t, f.Value, m.Value) {
					t.Errorf("rule %d: field %+v for %+v", id, f, m)
				}
			}
		}
		groups := strings.Split(strings.TrimSuffix(r.Group, ","), ",")
		want := append(append([]string(nil), row.Groups[1:]...), complianceGroups(row.Compliance)...)
		if strings.Join(groups, ",") != strings.Join(want, ",") {
			t.Errorf("rule %d: groups %v, want %v", id, groups, want)
		}
		if strings.Join(r.MITRE, ",") != strings.Join(row.MITRE, ",") {
			t.Errorf("rule %d: MITRE %v, want %v", id, r.MITRE, row.MITRE)
		}
	}
	if len(parsed.Rules) != wantRules {
		t.Errorf("%d rules, want %d", len(parsed.Rules), wantRules)
	}
	// The root and the category rules: level 0, the root on integration
	root := parsed.Rules[0]
	if root.ID != DefaultBase || root.Level != 0 || root.IfSID != "" || len(root.Fields) != 1 || root.Fields[0].Name != "integration" {
		t.Errorf("root rule %+v", root)
	}
	for _, c := range catalogue.Categories() {
		r := parsed.Rules[byID[DefaultBase+c.Offset]]
		if r.Level != 0 || r.IfSID != strconv.Itoa(DefaultBase) || r.Group != "neodesk_"+string(c.Category)+"," {
			t.Errorf("category rule %+v", r)
		}
	}
}

// matchesOnly checks a field pattern against the value it is written
// for, and that it takes nothing else: no prefix, suffix, other case or
// trailing newline. Go's regexp reads the pattern as PCRE2 does here.
func matchesOnly(t *testing.T, pattern, value string) bool {
	t.Helper()
	re, err := regexp.Compile(pattern)
	if err != nil {
		t.Errorf("pattern %q: %v", pattern, err)
		return false
	}
	if !re.MatchString(value) {
		return false
	}
	for _, other := range []string{value + "x", "x" + value, value[:len(value)-1], strings.ToUpper(value), value + "\n"} {
		if other != value && re.MatchString(other) {
			t.Errorf("pattern %q also takes %q", pattern, other)
			return false
		}
	}
	return true
}

// Awkward characters in a value are escaped so the pattern takes the
// value and nothing else, and none of them reaches the XML as it is.
func TestPCRELiteral(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"role_changed", "role_changed"},
		{"signin.use", `signin\.use`},
		{"a[b]", `a\[b\]`},
		{"a|b", `a\|b`},
		{`say "hi"`, `say\x{20}\x{22}hi\x{22}`},
		{"it's", `it\x{27}s`},
		{"a&b<c>d", `a\x{26}b\x{3c}c\x{3e}d`},
		{`back\slash`, `back\\slash`},
		{"(x)*+?{1}^$", `\(x\)\*\+\?\{1\}\^\$`},
		{"tab\there", `tab\x{09}here`},
		{"a-b", "a-b"},
	} {
		if got := pcreLiteral(c.in); got != c.want {
			t.Errorf("pcreLiteral(%q) = %q, want %q", c.in, got, c.want)
		}
		re := regexp.MustCompile(anchored(c.in))
		if !re.MatchString(c.in) {
			t.Errorf("%q does not match itself", c.in)
		}
		for _, other := range []string{c.in + "\n", "x" + c.in, c.in + "x", strings.ReplaceAll(c.in, ".", "x")} {
			if other != c.in && re.MatchString(other) {
				t.Errorf("the pattern of %q takes %q", c.in, other)
			}
		}
		if strings.ContainsAny(anchored(c.in), `&<>"'`) {
			t.Errorf("the pattern of %q has a character the XML would need escaped", c.in)
		}
	}
}

// A rule with awkward keys and descriptions is written so Wazuh reads it
// as meant, or refused when Wazuh can't read it as meant.
func TestAwkwardRules(t *testing.T) {
	ok := []rule{
		{offset: 0, parent: catalogue.NoParent, match: []catalogue.Predicate{{Field: "integration", Value: "neodesk"}},
			description: "Root", groups: []string{"neodesk"}},
		{offset: 1, parent: 0, level: 5, match: []catalogue.Predicate{{Field: "neodesk.audit.action", Value: `a.b[c]|d"e'f&g<h`}},
			description: `Quotes "x" and 'y', a pipe | and [brackets], a dot.`, groups: []string{"neodesk", "neodesk_admin"},
			compliance: catalogue.Compliance{PCIDSS: []string{"10.2.5"}, NIST80053: []string{"AC.2"}}, mitre: []string{"T1098", "T1219.002"}},
	}
	if err := checkRules(ok); err != nil {
		t.Fatal(err)
	}
	data := rulesXML(ok, 117000, RulesFile)
	parsed := parseRules(t, data)
	if len(parsed.Rules) != 2 {
		t.Fatalf("%d rules", len(parsed.Rules))
	}
	r := parsed.Rules[1]
	if r.ID != 117001 || r.IfSID != "117000" || r.Level != 5 {
		t.Errorf("rule %+v", r)
	}
	if r.Description != ok[1].description {
		t.Errorf("description %q", r.Description)
	}
	if !matchesOnly(t, r.Fields[0].Value, ok[1].match[0].Value) {
		t.Errorf("pattern %q", r.Fields[0].Value)
	}
	if r.Group != "neodesk_admin,pci_dss_10.2.5,nist_800_53_AC.2," {
		t.Errorf("groups %q", r.Group)
	}
	if strings.Join(r.MITRE, ",") != "T1098,T1219.002" {
		t.Errorf("MITRE %v", r.MITRE)
	}
	// No entity: Wazuh's reader would keep it as it is
	if bytes.Contains(data, []byte("&")) {
		t.Errorf("the rules have an &:\n%s", data)
	}

	refused := map[string]func(r *rule){
		"&":            func(r *rule) { r.description = "Backup & restore" },
		"<":            func(r *rule) { r.description = "less <than>" },
		"$(":           func(r *rule) { r.description = "user $(user)" },
		"control":      func(r *rule) { r.description = "line\nbreak" },
		"empty":        func(r *rule) { r.description = "" },
		"field name":   func(r *rule) { r.match = []catalogue.Predicate{{Field: `bad"name`, Value: "x"}} },
		"empty value":  func(r *rule) { r.match = []catalogue.Predicate{{Field: "x", Value: ""}} },
		"not ascii":    func(r *rule) { r.match = []catalogue.Predicate{{Field: "x", Value: "grün"}} },
		"group comma":  func(r *rule) { r.groups = []string{"neodesk", "a,b"} },
		"group first":  func(r *rule) { r.groups = []string{"neodesk_admin"} },
		"tag":          func(r *rule) { r.compliance = catalogue.Compliance{GDPR: []string{"IV 32.2"}} },
		"mitre":        func(r *rule) { r.mitre = []string{"<T1>"} },
		"level":        func(r *rule) { r.level = 17 },
		"no match":     func(r *rule) { r.match = nil },
		"parent":       func(r *rule) { r.parent = 7 },
		"parent after": func(r *rule) { r.parent = 1 },
	}
	for name, change := range refused {
		rules := []rule{ok[0], ok[1]}
		rules[1].match = append([]catalogue.Predicate(nil), ok[1].match...)
		change(&rules[1])
		if err := checkRules(rules); err == nil {
			t.Errorf("%s: not refused", name)
		}
	}
	twice := []rule{ok[0], ok[1], ok[1]}
	if err := checkRules(twice); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Errorf("an offset twice: %v", err)
	}
}

// --base moves every id and if_sid and nothing else; a base whose 1000
// ids leave Wazuh's custom range is refused.
func TestBase(t *testing.T) {
	def := generate(t, 0)
	moved := generate(t, 101000)
	a, b := parseRules(t, file(t, def, RulesFile)), parseRules(t, file(t, moved, RulesFile))
	if len(a.Rules) != len(b.Rules) {
		t.Fatalf("%d rules and %d", len(a.Rules), len(b.Rules))
	}
	for i := range a.Rules {
		ra, rb := a.Rules[i], b.Rules[i]
		if rb.ID != ra.ID-DefaultBase+101000 {
			t.Errorf("rule %d moved to %d", ra.ID, rb.ID)
		}
		if ra.IfSID != "" {
			n, _ := strconv.Atoi(ra.IfSID)
			if rb.IfSID != strconv.Itoa(n-DefaultBase+101000) {
				t.Errorf("rule %d: if_sid %s moved to %s", ra.ID, ra.IfSID, rb.IfSID)
			}
		}
		ra.ID, rb.ID, ra.IfSID, rb.IfSID = 0, 0, "", ""
		if fmt.Sprint(ra) != fmt.Sprint(rb) {
			t.Errorf("rule %d changed beyond its ids", i)
		}
	}
	if !bytes.Equal(file(t, def, VectorsFile), file(t, moved, VectorsFile)) {
		t.Error("the vectors depend on the base; they name offsets")
	}
	if !bytes.Equal(file(t, def, DecodersFile)[bytes.Index(file(t, def, DecodersFile), []byte("<decoder")):],
		file(t, moved, DecodersFile)[bytes.Index(file(t, moved, DecodersFile), []byte("<decoder")):]) {
		t.Error("the decoder depends on the base")
	}
	if def.Version != moved.Version || def.SHA256 != moved.SHA256 || moved.Base != 101000 {
		t.Errorf("version %d %s, moved %d %s base %d", def.Version, def.SHA256, moved.Version, moved.SHA256, moved.Base)
	}
	if !bytes.Contains(file(t, moved, RulesFile), []byte("Rule ids 101000 to 101999.")) {
		t.Error("the header doesn't name the moved ids")
	}

	for _, base := range []int{99999, 119002, 120000, 1, -5, 200000, math.MaxInt, math.MinInt} {
		if _, err := Generate(Options{Base: base}); err == nil {
			t.Errorf("base %d was taken", base)
		}
	}
	for _, base := range []int{100000, 119001} {
		if _, err := Generate(Options{Base: base}); err != nil {
			t.Errorf("base %d: %v", base, err)
		}
	}
}

// Every XML file starts with the marker that tells the installer and the
// export the file is the pack's, and the manifest names the pack.
func TestMarker(t *testing.T) {
	p := generate(t, 0)
	for _, f := range p.Files {
		first, _, _ := strings.Cut(string(f.Data), "\n")
		if f.Kind == Rules || f.Kind == Decoders {
			if first != Marker {
				t.Errorf("%s starts with %q", f.Name, first)
			}
			if !strings.HasPrefix(f.Name, "0011-neodesk_") && f.Name != DeviceDecodersFile {
				t.Errorf("%s doesn't load right after Wazuh's rule templates", f.Name)
			}
		}
		if f.Kind == Correlation && (first != Marker || !strings.HasPrefix(f.Name, "0012-neodesk_") && f.Name != EndpointFile) {
			t.Errorf("%s starts with %q", f.Name, first)
		}
		if !Ours(f.Name, f.Data) {
			t.Errorf("%s is not taken for the pack's", f.Name)
		}
		if Ours(f.Name, []byte("someone else's\n")) {
			t.Errorf("a file %s of someone else is taken for the pack's", f.Name)
		}
	}
	var m manifest
	if err := json.Unmarshal(file(t, p, ManifestFile), &m); err != nil || m.Name != ManifestName {
		t.Errorf("manifest name %q %v", m.Name, err)
	}
}

// The same catalogue gives the same bytes.
func TestDeterministic(t *testing.T) {
	a, b := generate(t, 0), generate(t, 0)
	for i := range a.Files {
		if !bytes.Equal(a.Files[i].Data, b.Files[i].Data) {
			t.Errorf("%s differs between two runs", a.Files[i].Name)
		}
	}
}

// The manifest names the version, the base, the ids, the minimum Wazuh
// version and every other file with its hash; versions.tsv only grows by
// one.
func TestManifest(t *testing.T) {
	p := generate(t, 0)
	var m manifest
	if err := json.Unmarshal(file(t, p, ManifestFile), &m); err != nil {
		t.Fatal(err)
	}
	if m.Version != p.Version || m.Version < 1 || m.SHA256 != p.SHA256 || m.Base != DefaultBase ||
		m.RuleIDs.First != 117000 || m.RuleIDs.Last != 117999 || m.Wazuh.Min != MinWazuh || m.EventSchema != 1 {
		t.Errorf("manifest %+v", m)
	}
	type want struct {
		name string
		kind Kind
		dir  string
	}
	wants := []want{{DeviceDecodersFile, Decoders, "etc/decoders"}, {DecodersFile, Decoders, "etc/decoders"}, {RulesFile, Rules, "etc/rules"},
		{CorrelationFile, Correlation, "etc/rules"}, {EndpointFile, Correlation, "etc/rules"}}
	for _, l := range catalogue.Lists() {
		wants = append(wants, want{l.Name, List, "etc/lists"})
	}
	wants = append(wants, want{VectorsFile, Vectors, ""}, want{SequencesFile, Sequences, ""})
	if len(m.Files) != len(wants) {
		t.Fatalf("files %+v", m.Files)
	}
	for i, w := range wants {
		f := m.Files[i]
		if f.Name != w.name || f.Kind != w.kind || f.Dir != w.dir || f.Size != len(file(t, p, w.name)) {
			t.Errorf("manifest file %+v", f)
		}
	}
	// The keys of version 4 keep their meaning; the new ones count the
	// correlation rules and sequences and describe each list
	src, err := sources()
	if err != nil {
		t.Fatal(err)
	}
	if m.Installer != Installer || m.Installer < 2 {
		t.Errorf("installer %d", m.Installer)
	}
	if m.Rules+m.CorrelationRules != len(src.rules) || m.CorrelationRules < 7 || m.Vectors != len(src.vectors) || m.Sequences != len(src.sequences) {
		t.Errorf("rules %d, correlation rules %d, vectors %d, sequences %d", m.Rules, m.CorrelationRules, m.Vectors, m.Sequences)
	}
	if len(m.Lists) != len(catalogue.Lists()) {
		t.Fatalf("lists %+v", m.Lists)
	}
	used := map[string]bool{}
	for i, l := range catalogue.Lists() {
		ml := m.Lists[i]
		if ml.Name != l.Name || ml.Path != "etc/lists/"+l.Name || ml.KeyPattern != l.KeyPattern || ml.ValuePattern != l.ValuePattern ||
			ml.Maintained != l.Maintained || ml.UsedBy == nil {
			t.Errorf("manifest list %+v", ml)
		}
		for _, id := range ml.UsedBy {
			if !strings.Contains(string(file(t, p, CorrelationFile))+string(file(t, p, EndpointFile)), fmt.Sprintf("<rule id=\"%d\"", id)) {
				t.Errorf("list %s used by %d, which is no correlation rule", l.Name, id)
			}
		}
		used[l.Name] = len(ml.UsedBy) > 0
	}
	if !used[catalogue.ListCriticalDevices] || !used[catalogue.ListWorkHours] || !used[catalogue.ListServers] {
		t.Errorf("used lists %v", used)
	}
	// The manifest has every key of version 4, so the installer in NeoDesk
	// can keep reading it
	var raw map[string]any
	if err := json.Unmarshal(file(t, p, ManifestFile), &raw); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"name", "version", "sha256", "event_schema", "wazuh", "base", "rule_ids", "rules", "vectors", "files"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("manifest lost the key %s", k)
		}
	}
	for _, bad := range []string{"2\t" + strings.Repeat("a", 64) + "\n", "1\tshort\n", "1 " + strings.Repeat("a", 64) + "\n"} {
		if _, err := parseVersions([]byte(bad)); err == nil {
			t.Errorf("versions %q taken", bad)
		}
	}
	// A pack equal to an older version is no version: the number only goes up
	older := []versionEntry{{1, strings.Repeat("a", 64)}, {2, strings.Repeat("b", 64)}}
	if _, ok := versionOf(older, strings.Repeat("a", 64)); ok {
		t.Error("an older version's hash was taken")
	}
}

// Every vector is valid: the catalogue's vectors are all there, every
// event line passes the field table unless it is broken on purpose, and
// each expected rule is a rule of the pack with that level and groups.
func TestVectors(t *testing.T) {
	src, err := sources()
	if err != nil {
		t.Fatal(err)
	}
	rules := map[int]rule{}
	for _, r := range src.rules {
		rules[r.offset] = r
	}
	cases := map[string]int{}
	rowsSeen := map[int]bool{}
	names := map[string]bool{}
	for _, v := range src.vectors {
		cases[v.Case]++
		if names[v.Name] {
			t.Errorf("vector name %q twice", v.Name)
		}
		names[v.Name] = true
		if v.Case == CaseRow {
			rowsSeen[v.Offset] = true
		}
		if v.Offset == NoRule {
			if v.Case != CaseForeign && v.Case != CaseTag {
				t.Errorf("%s: no rule", v.Name)
			}
			continue
		}
		r, ok := rules[v.Offset]
		if !ok {
			t.Errorf("%s: offset %d is no rule", v.Name, v.Offset)
			continue
		}
		if v.Level != r.level || strings.Join(v.Groups, ",") != strings.Join(r.groups, ",") {
			t.Errorf("%s: level %d groups %v, rule has %d %v", v.Name, v.Level, v.Groups, r.level, r.groups)
		}
		err := catalogue.Check([]byte(v.Event))
		switch v.Case {
		case CaseRow, CaseNearMiss, CaseRegex, CaseNoAction:
			if err != nil && v.Case != CaseRegex {
				t.Errorf("%s: %v", v.Name, err)
			}
		case CaseNoType:
			if err == nil {
				t.Errorf("%s: an event without a type passes the field table", v.Name)
			}
		}
	}
	for _, cv := range catalogue.Vectors() {
		if !rowsSeen[cv.Offset] {
			t.Errorf("catalogue vector %s %s is missing", cv.Kind, cv.Key)
		}
	}
	for _, c := range []string{CaseRow, CaseNearMiss, CaseRegex, CaseNoAction, CaseNoType, CaseForeign, CaseTag, CaseNUL} {
		if cases[c] == 0 {
			t.Errorf("no vector of case %s", c)
		}
	}
	// A near miss of a key with a dot: the dot replaced, which an
	// unescaped pattern would take
	if !names[`audit_action signin.use as "signinxuse"`] {
		t.Error("no near miss for the dot of signin.use")
	}
	// The vectors file is one JSON object per line
	data, err := vectorsJSONL(src.vectors)
	if err != nil {
		t.Fatal(err)
	}
	lines := bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n"))
	if len(lines) != len(src.vectors) {
		t.Fatalf("%d lines for %d vectors", len(lines), len(src.vectors))
	}
	for i, l := range lines {
		var v Vector
		if err := json.Unmarshal(l, &v); err != nil || v.Name != src.vectors[i].Name {
			t.Fatalf("line %d: %v", i+1, err)
		}
	}
}

func TestNearMisses(t *testing.T) {
	got := nearMisses("signin.use")
	want := []string{"signin.us", "signin.usex", "Signin.use", "signinxuse"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("nearMisses = %q, want %q", got, want)
	}
	if got := nearMisses("User_logged_in"); got[2] != "user_logged_in" {
		t.Errorf("case flip %q", got)
	}
}
