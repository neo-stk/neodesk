package pack

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
)

type xmlCorrelation struct {
	XMLName xml.Name `xml:"group"`
	Name    string   `xml:"name,attr"`
	Rules   []struct {
		ID           int      `xml:"id,attr"`
		Level        int      `xml:"level,attr"`
		Frequency    int      `xml:"frequency,attr"`
		Timeframe    int      `xml:"timeframe,attr"`
		IfSID        string   `xml:"if_sid"`
		IfGroup      string   `xml:"if_group"`
		MatchedSID   string   `xml:"if_matched_sid"`
		MatchedGroup string   `xml:"if_matched_group"`
		Same         []string `xml:"same_field"`
		Different    []string `xml:"different_field"`
		Fields       []struct {
			Name  string `xml:"name,attr"`
			Value string `xml:",chardata"`
		} `xml:"field"`
		Lists []struct {
			Field  string `xml:"field,attr"`
			Lookup string `xml:"lookup,attr"`
			Path   string `xml:",chardata"`
		} `xml:"list"`
		Time        string   `xml:"time"`
		Weekday     string   `xml:"weekday"`
		Description string   `xml:"description"`
		MITRE       []string `xml:"mitre>id"`
		Group       string   `xml:"group"`
	} `xml:"rule"`
}

// Every active correlation rule of the catalogue is one rule of the
// correlation file, with what it hangs on, counts, follows and looks up,
// and a pending one is not there.
func TestCorrelationRulesFollowTheCatalogue(t *testing.T) {
	for _, base := range []int{DefaultBase, 101000} {
		p := generate(t, base)
		// The endpoint rules go into a file of their own, which loads
		// after Wazuh's rule files; every other correlation rule into the
		// correlation file
		var parsed xmlCorrelation
		inFile := map[int]string{}
		for _, name := range []string{CorrelationFile, EndpointFile} {
			var one xmlCorrelation
			dec := xml.NewDecoder(bytes.NewReader(file(t, p, name)))
			dec.Strict = true
			if err := dec.Decode(&one); err != nil || one.Name != "neodesk," {
				t.Fatalf("%s: %v, group %q", name, err, one.Name)
			}
			for _, r := range one.Rules {
				inFile[r.ID] = name
			}
			parsed.Rules = append(parsed.Rules, one.Rules...)
		}
		byID := map[int]int{}
		for i, r := range parsed.Rules {
			byID[r.ID] = i
		}
		active := 0
		for _, c := range catalogue.Correlations() {
			i, ok := byID[base+c.Offset]
			if !c.Active() {
				if ok {
					t.Errorf("pending %s is in the file", c.Key)
				}
				continue
			}
			active++
			if !ok {
				t.Errorf("%s: no rule %d", c.Key, base+c.Offset)
				continue
			}
			r := parsed.Rules[i]
			what := fmt.Sprintf("rule %d", r.ID)
			if (inFile[r.ID] == EndpointFile) != c.Endpoint {
				t.Errorf("%s: in %s, endpoint %v", what, inFile[r.ID], c.Endpoint)
			}
			parents, _ := catalogue.Resolve(c.On)
			var ids []string
			for _, o := range parents {
				ids = append(ids, strconv.Itoa(base+o))
			}
			for _, id := range c.Stock {
				ids = append(ids, strconv.Itoa(id))
			}
			wantSID, wantGroup := strings.Join(ids, ", "), ""
			if c.OnGroup != "" {
				wantSID, wantGroup = "", c.OnGroup
			}
			if len(r.IfSID) > maxIfSID {
				t.Errorf("%s: if_sid of %d bytes", what, len(r.IfSID))
			}
			if r.IfSID != wantSID || r.IfGroup != wantGroup || r.Level != c.Level || r.Frequency != c.Frequency || r.Timeframe != c.Timeframe {
				t.Errorf("%s: if_sid %q level %d frequency %d timeframe %d", what, r.IfSID, r.Level, r.Frequency, r.Timeframe)
			}
			switch {
			case c.FollowsGroup != "":
				if r.MatchedGroup != c.FollowsGroup || r.MatchedSID != "" {
					t.Errorf("%s: follows %q %q", what, r.MatchedSID, r.MatchedGroup)
				}
			case c.After != catalogue.NoParent:
				if r.MatchedSID != strconv.Itoa(base+c.After) || r.MatchedGroup != "" {
					t.Errorf("%s: follows %q %q", what, r.MatchedSID, r.MatchedGroup)
				}
			case c.CountGroup != "":
				if r.MatchedGroup != c.CountGroup || r.MatchedSID != "" {
					t.Errorf("%s: counts %q %q", what, r.MatchedSID, r.MatchedGroup)
				}
			case len(c.Counts) > 0:
				counted, _ := catalogue.Resolve(c.Counts)
				if len(counted) != 1 || r.MatchedSID != strconv.Itoa(base+counted[0]) {
					t.Errorf("%s: counts %q", what, r.MatchedSID)
				}
			default:
				if r.MatchedSID != "" || r.MatchedGroup != "" {
					t.Errorf("%s: counts %q %q, the catalogue nothing", what, r.MatchedSID, r.MatchedGroup)
				}
			}
			if strings.Join(r.Same, ",") != strings.Join(c.Same, ",") || strings.Join(r.Different, ",") != strings.Join(c.Different, ",") {
				t.Errorf("%s: same %v different %v", what, r.Same, r.Different)
			}
			if len(r.Lists) != len(c.Lists) {
				t.Errorf("%s: lists %+v", what, r.Lists)
			} else {
				for j, l := range r.Lists {
					w := c.Lists[j]
					if l.Field != w.Field || l.Lookup != w.Lookup || l.Path != "etc/lists/"+w.List {
						t.Errorf("%s: list %+v", what, l)
					}
				}
			}
			if r.Time != c.Time || r.Weekday != c.Weekday || r.Description != "NeoDesk: "+c.Description ||
				strings.Join(r.MITRE, ",") != strings.Join(c.MITRE, ",") {
				t.Errorf("%s: time %q weekday %q description %q MITRE %v", what, r.Time, r.Weekday, r.Description, r.MITRE)
			}
			want := append(append([]string(nil), c.Groups[1:]...), complianceGroups(c.Compliance)...)
			if r.Group != strings.Join(want, ",")+"," {
				t.Errorf("%s: groups %q", what, r.Group)
			}
		}
		if active != len(parsed.Rules) {
			t.Errorf("%d rules in the file, %d active correlation rules", len(parsed.Rules), active)
		}
		// The catalogue's rules don't go into the correlation file and the
		// other way round
		if bytes.Contains(file(t, p, RulesFile), []byte("if_matched")) || bytes.Contains(file(t, p, RulesFile), []byte("<list ")) {
			t.Error("the rules file has a correlation rule")
		}
	}
}

// The pack's rules hang only on the pack's own rules: nothing names a
// stock rule, so nothing of Wazuh's ruleset is copied or needed.
func TestRulesHangOnlyOnThePack(t *testing.T) {
	p := generate(t, 0)
	ref := regexp.MustCompile(`<(if_sid|if_matched_sid)>([^<]*)<`)
	for _, name := range []string{RulesFile, CorrelationFile} {
		for _, m := range ref.FindAllStringSubmatch(string(file(t, p, name)), -1) {
			for _, id := range strings.Split(m[2], ",") {
				n, err := strconv.Atoi(strings.TrimSpace(id))
				if err != nil || n < DefaultBase || n >= DefaultBase+catalogue.Size {
					t.Errorf("%s: %s names %q, which is no rule of the pack", name, m[1], id)
				}
			}
		}
		if bytes.Contains(file(t, p, name), []byte("Wazuh Inc")) {
			t.Errorf("%s carries a Wazuh copyright line", name)
		}
	}
}

// A list ships as one placeholder line Wazuh's API takes (no header, not
// empty), and the manifest says which lists each rule file needs.
func TestListFiles(t *testing.T) {
	p := generate(t, 0)
	api := regexp.MustCompile(catalogue.APIListLine)
	for _, l := range catalogue.Lists() {
		data := string(file(t, p, l.Name))
		if data != catalogue.Placeholder+"\n" {
			t.Errorf("%s ships %q", l.Name, data)
		}
		for _, line := range strings.Split(strings.TrimSuffix(data, "\n"), "\n") {
			if !api.MatchString(line) {
				t.Errorf("%s: Wazuh's API refuses the line %q", l.Name, line)
			}
		}
	}
	var m manifest
	if err := json.Unmarshal(file(t, p, ManifestFile), &m); err != nil {
		t.Fatal(err)
	}
	needs := map[string][]string{}
	for _, f := range m.Files {
		needs[f.Name] = f.NeedsLists
	}
	if len(needs[RulesFile]) != 0 {
		t.Errorf("the rules file needs lists %v", needs[RulesFile])
	}
	want := map[string]bool{}
	for _, ml := range m.Lists {
		if ml.Placeholder != catalogue.Placeholder {
			t.Errorf("list %s: placeholder %q", ml.Name, ml.Placeholder)
		}
		if len(ml.UsedBy) > 0 {
			want[ml.Name] = true
		}
	}
	for _, n := range append(append([]string(nil), needs[CorrelationFile]...), needs[EndpointFile]...) {
		if !want[n] {
			t.Errorf("a rule file needs %s, which no rule uses", n)
		}
		delete(want, n)
	}
	if len(want) > 0 || len(needs[CorrelationFile]) == 0 || len(needs[EndpointFile]) == 0 {
		t.Errorf("the correlation and endpoint files don't name the lists %v they need", want)
	}
}

// Each sequence step expects the rule the catalogue names, with the
// level, groups and tags of that rule; the clock cases name the rules of
// the clock rules.
func TestSequenceFile(t *testing.T) {
	src, err := sources()
	if err != nil {
		t.Fatal(err)
	}
	rules := map[int]rule{}
	for _, r := range src.rules {
		rules[r.offset] = r
	}
	n := 0
	for _, c := range catalogue.Correlations() {
		if c.Active() {
			n += len(c.Sequences)
		}
	}
	if len(src.sequences) != n || n == 0 {
		t.Fatalf("%d sequences, the catalogue has %d", len(src.sequences), n)
	}
	for _, s := range src.sequences {
		for _, st := range s.Steps {
			cases := []Vector{st.Vector}
			for _, cc := range st.Clocks {
				cases = append(cases, cc.Vector)
				r := rules[cc.Offset]
				if strings.HasPrefix(cc.Clock, "time ") && strings.TrimPrefix(cc.Clock, "time ") != r.time ||
					strings.HasPrefix(cc.Clock, "weekday ") && strings.TrimPrefix(cc.Clock, "weekday ") != r.weekday {
					t.Errorf("%s: clock %q for rule %d (time %q weekday %q)", s.Name, cc.Clock, cc.Offset, r.time, r.weekday)
				}
			}
			for _, v := range cases {
				if st.StockRule != 0 && v.Offset == NoRule {
					continue // Wazuh's own rule, checked by its id
				}
				r, ok := rules[v.Offset]
				if !ok || v.Level != r.level || strings.Join(v.Groups, ",") != strings.Join(r.groups, ",") ||
					strings.Join(v.MITRE, ",") != strings.Join(r.mitre, ",") {
					t.Errorf("%s: expects %d level %d groups %v", s.Name, v.Offset, v.Level, v.Groups)
				}
			}
		}
	}
	data, err := jsonLines(src.sequences)
	if err != nil {
		t.Fatal(err)
	}
	// A list a sequence needs empty is [], not null, which the runner
	// would take for no list at all
	if bytes.Contains(data, []byte("null")) {
		t.Error("the sequences file has a null")
	}
	for i, line := range bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n")) {
		var s Sequence
		if err := json.Unmarshal(line, &s); err != nil || s.Name != src.sequences[i].Name {
			t.Fatalf("line %d: %v", i+1, err)
		}
	}
}

// The plain vectors each have an account and address of their own, so
// the one logtest session they share can't add up to a correlation rule.
func TestVectorsHaveTheirOwnActors(t *testing.T) {
	src, err := sources()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, v := range src.vectors {
		var e struct {
			Neodesk struct {
				Actor map[string]any `json:"actor"`
			} `json:"neodesk"`
		}
		if err := json.Unmarshal([]byte(v.Event), &e); err != nil {
			continue // broken on purpose
		}
		for _, k := range []string{"ip", "id"} {
			val, ok := e.Neodesk.Actor[k].(string)
			if !ok {
				continue
			}
			if other, dup := seen[k+" "+val]; dup {
				t.Errorf("%s and %s share the actor %s %s", other, v.Name, k, val)
			}
			seen[k+" "+val] = v.Name
		}
	}
	if len(seen) < 100 {
		t.Errorf("only %d actor values", len(seen))
	}
}

// The README states every active correlation rule with its id and its
// thresholds, and every list.
func TestReadmeNamesTheCorrelationRules(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(packDir, "..", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	readme := string(data)
	for _, c := range catalogue.Correlations() {
		id := strconv.Itoa(DefaultBase + c.Offset)
		var line string
		for _, l := range strings.Split(readme, "\n") {
			if strings.HasPrefix(l, "| "+id+" |") {
				line = l
				break
			}
		}
		if line == "" {
			t.Errorf("README: no table row for rule %s (%s)", id, c.Key)
			continue
		}
		for _, k := range c.Constants {
			if !strings.Contains(line, k.Value) {
				t.Errorf("README: the row of rule %s doesn't state %s %s", id, k.Name, k.Value)
			}
		}
	}
	for _, l := range catalogue.Lists() {
		if !strings.Contains(readme, "`"+l.Name+"`") {
			t.Errorf("README: no word on the list %s", l.Name)
		}
	}
}

// In the endpoint file a rule that follows a group comes after every rule
// of the file in that group: Wazuh keeps a group's alerts for
// if_matched_group only from the rules loaded before the rule that asks.
func TestEndpointRulesFollowGroupsLoadedBefore(t *testing.T) {
	p := generate(t, DefaultBase)
	var parsed xmlCorrelation
	if err := xml.Unmarshal(file(t, p, EndpointFile), &parsed); err != nil {
		t.Fatal(err)
	}
	for i, r := range parsed.Rules {
		if r.MatchedGroup == "" {
			continue
		}
		for _, later := range parsed.Rules[i+1:] {
			if slices.Contains(strings.Split(later.Group, ","), r.MatchedGroup) {
				t.Errorf("rule %d follows %s, but rule %d of that group loads after it", r.ID, r.MatchedGroup, later.ID)
			}
		}
	}
}
