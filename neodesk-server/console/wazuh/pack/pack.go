package pack

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
)

// The file names of the pack. Wazuh's API takes rule, decoder and list
// files by name, and NeoDesk touches only these names.
//
// Wazuh 4.x loads the files of its own ruleset folder and of etc/rules
// sorted together by name, and a rule's if_sid can only name a rule
// loaded before it (warning 7617 drops the rule otherwise; the same holds
// for a decoder's parent). 0011 puts the pack right after Wazuh's rule
// templates (0010-rules_config.xml, which the root rule needs) and before
// every file of a site whose name starts with a letter, such as
// local_rules.xml, so a site's own rules can hang on the pack's ids. A
// name before 0010 breaks the pack: its rules load before the template
// rule 1 they hang on.
//
// The correlation rules are a file of their own, 0012, after the rules
// they hang on: a site that wants none of them leaves the file out with
// <rule_exclude> in ossec.conf. The lists keep the names the rules look
// them up by (etc/lists/neodesk-*).
//
// The device decoder file is 0005, before Wazuh's own JSON decoder
// (0006-json_decoders.xml): Wazuh gives a line to the first top-level
// decoder that matches, so the device decoder takes the lines of a device
// audit file before the stock JSON decoder does. The endpoint rules are
// 1000, after every rule file of Wazuh 4.x (the last is 0999): they hang
// on Wazuh's own rules, and if_sid only finds what loaded earlier.
const (
	DeviceDecodersFile = "0005-neodesk_device_decoders.xml"
	DecodersFile       = "0011-neodesk_decoders.xml"
	RulesFile          = "0011-neodesk_rules.xml"
	CorrelationFile    = "0012-neodesk_correlation.xml"
	EndpointFile       = "1000-neodesk_endpoint.xml"
	VectorsFile        = "neodesk_vectors.jsonl"
	SequencesFile      = "neodesk_sequences.jsonl"
	ManifestFile       = "manifest.json"
)

// Marker is the first line of every XML file of the pack, for people
// reading the file. The export doesn't overwrite a file with a pack file's
// name that lacks it; the installer goes by its record instead, since
// anyone can copy a line.
const Marker = "<!-- neodesk-content-pack: generated from NeoDesk's event catalogue -->"

// ManifestName is the name field of the pack's manifest.
const ManifestName = "neodesk-wazuh-content-pack"

// Installer is the generation of contrib/wazuh/install.sh (and of the
// installer in NeoDesk) a pack needs: 2 reads lists, correlation rules,
// sequences and the marked block in ossec.conf. An installer refuses a
// pack whose number is higher than its own, with a message that names the
// install.sh to use; the installer of generation 1 (pack versions 3 to 8)
// refuses this manifest's new keys.
const Installer = 3

// MinWazuh is the oldest Wazuh version the pack is proven on: CI runs
// every vector on the versions in .github/test-wazuh/versions.txt.
const MinWazuh = "4.10.0"

// BelowWazuh is the first Wazuh version the pack is not for: 5.0 has no
// XML rules.
const BelowWazuh = "5.0.0"

// Wazuh's range of rule ids for custom rules. The pack's ids, base to
// base plus catalogue.Size minus one, must lie in it.
const (
	CustomFirst = 100000
	CustomLast  = 120000
)

// Kind is what a file of the pack is for.
type Kind string

const (
	Decoders    Kind = "decoders"
	Rules       Kind = "rules"
	Correlation Kind = "correlation"
	List        Kind = "list"
	Vectors     Kind = "vectors"
	Sequences   Kind = "sequences"
	Manifest    Kind = "manifest"
)

// File is one file of the pack.
type File struct {
	Name string
	Kind Kind
	// Dir is where Wazuh 4.x reads the file, relative to its install
	// folder (/var/ossec); "" for a file that stays with the pack.
	Dir  string
	Data []byte
}

// Pack is the content pack built for one base.
type Pack struct {
	// Version goes up by one whenever the pack built at the default base
	// changes (versions.tsv).
	Version int
	// SHA256 is the hash of the pack at the default base that Version
	// stands for, in hex.
	SHA256 string
	Base   int
	// Files are the device decoders, the decoders, the rules, the
	// correlation rules, the endpoint rules, the lists, the vectors, the
	// sequences and the manifest, in that order.
	Files []File
}

// File returns the pack's file of a name.
func (p *Pack) File(name string) (File, bool) {
	for _, f := range p.Files {
		if f.Name == name {
			return f, true
		}
	}
	return File{}, false
}

// Options are what an export can change.
type Options struct {
	// Base is the rule id of offset 0; 0 means catalogue.DefaultBase.
	Base int
}

// CheckBase reports whether a base keeps every id of the pack in
// Wazuh's range for custom rules.
func CheckBase(base int) error {
	// Compared before anything is added, so a huge base can't wrap around
	if base < CustomFirst || base > CustomLast-catalogue.Size+1 {
		return fmt.Errorf("base %d is outside the range for custom rules: the pack's %d ids must lie from %d to %d, so the base must be from %d to %d",
			base, catalogue.Size, CustomFirst, CustomLast, CustomFirst, CustomLast-catalogue.Size+1)
	}
	return nil
}

//go:embed versions.tsv
var versionsTSV []byte

// versionEntry is one line of versions.tsv.
type versionEntry struct {
	Version int
	SHA256  string
}

func parseVersions(b []byte) ([]versionEntry, error) {
	var out []versionEntry
	sc := bufio.NewScanner(bytes.NewReader(b))
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 2 {
			return nil, fmt.Errorf("versions.tsv line %d: want a version and a hash separated by a tab", n)
		}
		v, err := strconv.Atoi(cols[0])
		if err != nil || v != len(out)+1 {
			return nil, fmt.Errorf("versions.tsv line %d: version %q, want %d", n, cols[0], len(out)+1)
		}
		if len(cols[1]) != 64 {
			return nil, fmt.Errorf("versions.tsv line %d: %q is no SHA-256 in hex", n, cols[1])
		}
		out = append(out, versionEntry{v, cols[1]})
	}
	return out, sc.Err()
}

// versionOf is the version of a pack's hash: the last line's, when the
// hash is the last line's. A pack equal to an older version gets a new
// number too, so the number only goes up.
func versionOf(entries []versionEntry, sum string) (int, bool) {
	if len(entries) == 0 || entries[len(entries)-1].SHA256 != sum {
		return 0, false
	}
	return entries[len(entries)-1].Version, true
}

// Generate builds the pack for a base.
func Generate(opts Options) (*Pack, error) {
	base := opts.Base
	if base == 0 {
		base = catalogue.DefaultBase
	}
	if err := CheckBase(base); err != nil {
		return nil, err
	}
	src, err := sources()
	if err != nil {
		return nil, err
	}
	_, sum, err := src.build(catalogue.DefaultBase)
	if err != nil {
		return nil, err
	}
	entries, err := parseVersions(versionsTSV)
	if err != nil {
		return nil, err
	}
	version, ok := versionOf(entries, sum)
	if !ok {
		return nil, fmt.Errorf("the pack changed and versions.tsv has no version for it (SHA-256 %s): "+
			"run go test ./console/wazuh/pack -run TestPackIsCheckedIn -update", sum)
	}
	bodies, _, err := src.build(base)
	if err != nil {
		return nil, err
	}
	return assemble(bodies, base, version, sum, src)
}

// DefaultBase is the base of an export without --base.
const DefaultBase = catalogue.DefaultBase

// bodies are the pack's files without their header lines.
type bodies struct {
	deviceDecoders, decoders, rules, correlation, endpoint, vectors, sequences []byte
	// lists are the entries of each list (catalogue.Lists order), none
	// as shipped.
	lists [][]byte
}

// contentHash is the hash a version stands for: every file of the pack
// but the manifest, without header lines, each after its name and size.
func contentHash(b bodies) string {
	h := sha256.New()
	parts := []struct {
		name string
		data []byte
	}{{DecodersFile, b.decoders}, {RulesFile, b.rules}, {VectorsFile, b.vectors},
		{CorrelationFile, b.correlation}, {SequencesFile, b.sequences},
		{DeviceDecodersFile, b.deviceDecoders}, {EndpointFile, b.endpoint}}
	for i, l := range catalogue.Lists() {
		parts = append(parts, struct {
			name string
			data []byte
		}{l.Name, b.lists[i]})
	}
	for _, part := range parts {
		fmt.Fprintf(h, "%s %d\n", part.name, len(part.data))
		h.Write(part.data)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// listBodies are what the pack ships in each list: the placeholder
// alone. Wazuh's API takes no empty list and no header lines; NeoDesk
// fills the lists through it, people by hand (README).
func listBodies() [][]byte {
	out := make([][]byte, len(catalogue.Lists()))
	for i := range out {
		out[i] = []byte(catalogue.Placeholder + "\n")
	}
	return out
}

// header is the comment at the top of an XML file of the pack.
func header(what string, version, base int) string {
	return Marker + "\n" + fmt.Sprintf(`<!--
  NeoDesk content pack for Wazuh 4.x, version %d: %s.
  Rule ids %d to %d.

  Generated by "neodesk-server wazuh pack export" from NeoDesk's event
  catalogue. Don't edit this file: an update replaces it. Put your own
  rules in a file of your own and hang them on these ids with if_sid.

  Copyright the NeoDesk authors, AGPL-3.0, https://github.com/neo-stk/neodesk
-->
`, version, what, base, base+catalogue.Size-1)
}

// manifestList describes a list for the installer in NeoDesk and for
// people: the path ossec.conf declares, what a line holds and what may
// be written there, and the rules that look it up.
type manifestList struct {
	Name         string `json:"name"`
	Path         string `json:"path"`
	Key          string `json:"key"`
	KeyPattern   string `json:"key_pattern"`
	Value        string `json:"value"`
	ValuePattern string `json:"value_pattern"`
	Maintained   bool   `json:"maintained"`
	Description  string `json:"description"`
	UsedBy       []int  `json:"used_by"`
	// Placeholder is the one line the pack ships in the list; NeoDesk
	// drops it when it fills the list.
	Placeholder string `json:"placeholder"`
}

type manifestFile struct {
	Name   string `json:"name"`
	Kind   Kind   `json:"kind"`
	Dir    string `json:"dir,omitempty"`
	SHA256 string `json:"sha256"`
	Size   int    `json:"size"`
	// NeedsLists names the lists a rule file looks up: Wazuh reads them only
	// when ossec.conf declares them (<list>etc/lists/NAME</list>), and drops
	// the rules that use an undeclared one with warning 7616.
	NeedsLists []string `json:"needs_lists,omitempty"`
}

type manifest struct {
	Name        string `json:"name"`
	Version     int    `json:"version"`
	SHA256      string `json:"sha256"`
	EventSchema int    `json:"event_schema"`
	Wazuh       struct {
		Min   string `json:"min"`
		Below string `json:"below"`
	} `json:"wazuh"`
	Base    int `json:"base"`
	RuleIDs struct {
		First int `json:"first"`
		Last  int `json:"last"`
	} `json:"rule_ids"`
	Rules   int            `json:"rules"`
	Vectors int            `json:"vectors"`
	Files   []manifestFile `json:"files"`
	// Added with the correlation rules; the keys above keep their
	// meaning: rules counts the rules of RulesFile.
	CorrelationRules int            `json:"correlation_rules"`
	Sequences        int            `json:"sequences"`
	Lists            []manifestList `json:"lists"`
	// Installer is the generation of the installer the pack needs.
	Installer int `json:"installer"`
}

// EventSchema is the neodesk.schema of the events the pack's rules are
// written for.
const EventSchema = 1

func assemble(b bodies, base, version int, sum string, src *source) (*Pack, error) {
	files := []File{
		{Name: DeviceDecodersFile, Kind: Decoders, Dir: "etc/decoders",
			Data: append([]byte(header("the decoder for the lines of the NeoDesk app's device audit file", version, base)), b.deviceDecoders...)},
		{Name: DecodersFile, Kind: Decoders, Dir: "etc/decoders",
			Data: append([]byte(header("the decoder for syslog lines of the program neodesk", version, base)), b.decoders...)},
		{Name: RulesFile, Kind: Rules, Dir: "etc/rules",
			Data: append([]byte(header("rules for the events NeoDesk sends to Wazuh", version, base)), b.rules...)},
		{Name: CorrelationFile, Kind: Correlation, Dir: "etc/rules",
			Data: append([]byte(header("correlation rules over several NeoDesk events and the lists NeoDesk keeps", version, base)), b.correlation...)},
		{Name: EndpointFile, Kind: Correlation, Dir: "etc/rules",
			Data: append([]byte(header("endpoint rules on the device audit file and on Wazuh's own rules", version, base)), b.endpoint...)},
	}
	for i, l := range catalogue.Lists() {
		files = append(files, File{Name: l.Name, Kind: List, Dir: "etc/lists", Data: b.lists[i]})
	}
	files = append(files, File{Name: VectorsFile, Kind: Vectors, Data: b.vectors},
		File{Name: SequencesFile, Kind: Sequences, Data: b.sequences})
	var m manifest
	m.Name, m.Version, m.SHA256, m.EventSchema = ManifestName, version, sum, EventSchema
	m.Wazuh.Min, m.Wazuh.Below = MinWazuh, BelowWazuh
	m.Base = base
	m.Installer = Installer
	m.RuleIDs.First, m.RuleIDs.Last = base, base+catalogue.Size-1
	for _, r := range src.rules {
		if r.correlation {
			m.CorrelationRules++
		} else {
			m.Rules++
		}
	}
	m.Vectors, m.Sequences = len(src.vectors), len(src.sequences)
	for _, l := range catalogue.Lists() {
		ml := manifestList{Name: l.Name, Path: "etc/lists/" + l.Name, Key: l.Key, KeyPattern: l.KeyPattern, Value: l.Value,
			ValuePattern: l.ValuePattern, Maintained: l.Maintained, Description: l.Description, UsedBy: []int{},
			Placeholder: catalogue.Placeholder}
		for _, r := range src.rules {
			for _, c := range r.lists {
				if c.List == l.Name && (len(ml.UsedBy) == 0 || ml.UsedBy[len(ml.UsedBy)-1] != base+r.offset) {
					ml.UsedBy = append(ml.UsedBy, base+r.offset)
				}
			}
		}
		m.Lists = append(m.Lists, ml)
	}
	needs := map[string][]string{}
	for _, l := range catalogue.Lists() {
		for _, r := range src.rules {
			used := false
			for _, c := range r.lists {
				used = used || c.List == l.Name
			}
			file := r.file()
			if used && (len(needs[file]) == 0 || needs[file][len(needs[file])-1] != l.Name) {
				needs[file] = append(needs[file], l.Name)
			}
		}
	}
	for _, f := range files {
		s := sha256.Sum256(f.Data)
		mf := manifestFile{Name: f.Name, Kind: f.Kind, Dir: f.Dir, SHA256: hex.EncodeToString(s[:]), Size: len(f.Data)}
		if f.Kind == Rules || f.Kind == Correlation {
			mf.NeedsLists = needs[f.Name]
		}
		m.Files = append(m.Files, mf)
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	files = append(files, File{Name: ManifestFile, Kind: Manifest, Data: append(data, '\n')})
	return &Pack{Version: version, SHA256: sum, Base: base, Files: files}, nil
}

// xmlName is the name of every XML file the pack can have: the decoders,
// the rules and further rule files such as the correlation rules.
var xmlName = regexp.MustCompile(`^\d{4}-neodesk_[a-z_]+\.xml$`)

// Ours reports whether a file with one of the pack's names was written by
// the pack: an XML file of the pack's names that starts with Marker, a
// manifest that names the pack, a vectors or sequences file whose first
// line is one of its records, a list that holds only the pack's
// placeholder (Wazuh's list format has no comments). The export replaces
// only such files, and the installer in NeoDesk replaces or removes only
// rule and decoder files that carry the marker (it compares the text as
// Wazuh's API gives it back, with LF line ends). The pack's names and
// this marker are NeoDesk's: a site's rules belong in files of its own.
func Ours(name string, data []byte) bool {
	first, _, _ := bytes.Cut(data, []byte("\n"))
	for _, l := range catalogue.Lists() {
		if name == l.Name {
			return string(data) == catalogue.Placeholder+"\n"
		}
	}
	switch {
	case xmlName.MatchString(name):
		return string(first) == Marker
	case name == ManifestFile:
		var m struct {
			Name string `json:"name"`
		}
		return json.Unmarshal(data, &m) == nil && m.Name == ManifestName
	case name == VectorsFile:
		var v Vector
		return json.Unmarshal(first, &v) == nil && v.Name != "" && v.Case != "" && v.Event != ""
	case name == SequencesFile:
		var s Sequence
		return json.Unmarshal(first, &s) == nil && s.Name != "" && len(s.Steps) > 0
	}
	return false
}
