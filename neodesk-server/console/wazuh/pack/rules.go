package pack

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
)

// rule is one rule of the pack before it gets its id: offset, parent
// offset (catalogue.NoParent for the root) and what it matches.
type rule struct {
	offset      int
	parent      int
	level       int
	match       []catalogue.Predicate
	description string
	// groups are the rule's Wazuh groups, neodesk first (the file's group).
	groups     []string
	compliance catalogue.Compliance
	mitre      []string

	// location is a PCRE2 pattern the event's location must match
	location string

	// The correlation rules' parts (catalogue.CorrelationRow): a rule of
	// the correlation file hangs on parents, not parent.
	correlation bool
	parents     []int
	frequency   int
	timeframe   int
	// matchedSID is the offset of if_matched_sid, catalogue.NoParent for
	// none; matchedGroup is if_matched_group.
	matchedSID   int
	matchedGroup string
	// onGroup replaces the if_sid list with if_group
	onGroup string
	// stock replaces parents with rules of Wazuh's own ruleset, by id;
	// endpoint puts the rule into EndpointFile
	stock      []int
	endpoint   bool
	same, diff []string
	patterns   []catalogue.FieldPattern
	lists      []catalogue.ListCheck
	time       string
	weekday    string
}

// correlationRules are the active correlation rules of the catalogue.
func correlationRules() []rule {
	var out []rule
	for _, c := range catalogue.Correlations() {
		if !c.Active() {
			continue
		}
		parents, _ := catalogue.Resolve(c.On)
		r := rule{offset: c.Offset, parent: catalogue.NoParent, level: c.Level, description: "NeoDesk: " + c.Description,
			groups: c.Groups, compliance: c.Compliance, mitre: c.MITRE, correlation: true, parents: parents,
			frequency: c.Frequency, timeframe: c.Timeframe, matchedSID: catalogue.NoParent, same: c.Same, diff: c.Different,
			patterns: c.Patterns, lists: c.Lists, time: c.Time, weekday: c.Weekday, onGroup: c.OnGroup,
			stock: c.Stock, endpoint: c.Endpoint}
		switch {
		case c.FollowsGroup != "":
			r.matchedGroup = c.FollowsGroup
		case c.After != catalogue.NoParent:
			r.matchedSID = c.After
		case c.CountGroup != "":
			r.matchedGroup = c.CountGroup
		case len(c.Counts) > 0:
			counted, _ := catalogue.Resolve(c.Counts)
			if len(counted) == 1 {
				r.matchedSID = counted[0]
			}
		}
		out = append(out, r)
	}
	return out
}

// catalogueRules are the root rule, the category rules and a rule per row
// that has a parent.
func catalogueRules() []rule {
	root := catalogue.Root()
	out := []rule{{offset: root.Offset, parent: root.Parent, match: root.Match, description: root.Description,
		groups: []string{"neodesk"}}}
	for _, c := range catalogue.Categories() {
		out = append(out, rule{offset: c.Offset, parent: c.Parent, match: c.Match, description: c.Description,
			groups: []string{"neodesk", "neodesk_" + string(c.Category)}})
	}
	for _, r := range catalogue.Rows() {
		if r.Parent == catalogue.NoParent {
			continue
		}
		out = append(out, rule{offset: r.Offset, parent: r.Parent, level: r.Level, match: r.Match, location: r.Location,
			description: "NeoDesk: " + r.Description, groups: r.Groups, compliance: r.Compliance, mitre: r.MITRE})
	}
	return out
}

// file is the name of the file a rule goes into.
func (r rule) file() string {
	switch {
	case r.endpoint:
		return EndpointFile
	case r.correlation:
		return CorrelationFile
	}
	return RulesFile
}

// source is everything the pack is built from.
type source struct {
	rules     []rule // in offset order
	vectors   []Vector
	sequences []Sequence
}

func sources() (*source, error) {
	rules := append(catalogueRules(), correlationRules()...)
	if err := checkRules(rules); err != nil {
		return nil, err
	}
	sort.SliceStable(rules, func(i, j int) bool { return rules[i].offset < rules[j].offset })
	vectors, err := buildVectors(rules)
	if err != nil {
		return nil, err
	}
	sequences, err := buildSequences(rules)
	if err != nil {
		return nil, err
	}
	return &source{rules: rules, vectors: vectors, sequences: sequences}, nil
}

var (
	fieldName = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[A-Za-z0-9_]+)*$`) // Wazuh's own fields have capitals: win.system.eventID
	groupName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
	mitreID   = regexp.MustCompile(`^T[0-9]{4}(\.[0-9]{3})?$`)
)

// checkRules refuses what the pack can't write as Wazuh reads it: an
// offset twice or out of range, a parent that is no rule or comes after
// its child, a description Wazuh would show differently, names Wazuh
// would split or misread, a value that isn't ASCII.
func checkRules(rules []rule) error {
	byOffset := map[int]rule{}
	for _, r := range rules {
		if r.offset < 0 || r.offset >= catalogue.Size {
			return fmt.Errorf("rule offset %d is outside 0 to %d", r.offset, catalogue.Size-1)
		}
		if _, dup := byOffset[r.offset]; dup {
			return fmt.Errorf("rule offset %d is given twice", r.offset)
		}
		byOffset[r.offset] = r
	}
	for _, r := range rules {
		where := fmt.Sprintf("rule offset %d", r.offset)
		if r.correlation {
			if err := checkCorrelation(r, byOffset); err != nil {
				return fmt.Errorf("%s: %w", where, err)
			}
		}
		if r.parent != catalogue.NoParent {
			if _, ok := byOffset[r.parent]; !ok {
				return fmt.Errorf("%s: parent %d is no rule of the pack", where, r.parent)
			}
			// Wazuh needs the parent before the child in the file, which
			// is in offset order
			if r.parent >= r.offset {
				return fmt.Errorf("%s: parent %d comes after it", where, r.parent)
			}
		}
		if r.level < 0 || r.level > 16 {
			return fmt.Errorf("%s: level %d is outside 0 to 16", where, r.level)
		}
		if err := checkDescription(r.description); err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}
		if len(r.match) == 0 && !r.correlation {
			return fmt.Errorf("%s: matches nothing", where)
		}
		for _, p := range r.match {
			if !fieldName.MatchString(p.Field) {
				return fmt.Errorf("%s: field name %q", where, p.Field)
			}
			if p.Value == "" {
				return fmt.Errorf("%s: empty value for %s", where, p.Field)
			}
			for i := 0; i < len(p.Value); i++ {
				if p.Value[i] >= 0x80 {
					return fmt.Errorf("%s: value %q of %s is not ASCII", where, p.Value, p.Field)
				}
			}
		}
		if strings.ContainsAny(r.location, "<>&") {
			return fmt.Errorf("%s: location pattern %q", where, r.location)
		}
		if len(r.groups) == 0 || r.groups[0] != "neodesk" {
			return fmt.Errorf("%s: groups %v don't start with neodesk", where, r.groups)
		}
		for _, g := range append(r.groups, complianceGroups(r.compliance)...) {
			if !groupName.MatchString(g) {
				return fmt.Errorf("%s: group %q", where, g)
			}
		}
		for _, m := range r.mitre {
			if !mitreID.MatchString(m) {
				return fmt.Errorf("%s: MITRE id %q", where, m)
			}
		}
	}
	return nil
}

// maxIfSID is the longest if_sid the pack writes, well below where Wazuh
// cuts it.
const maxIfSID = 1000

var (
	clockTime    = regexp.MustCompile(`^!?[0-2][0-9]:[0-5][0-9] - [0-2][0-9]:[0-5][0-9]$`)
	clockWeekday = regexp.MustCompile(`^[a-z]+(?: - [a-z]+)?$`)
	listFile     = regexp.MustCompile(`^neodesk-[a-z]+(?:-[a-z]+)*$`)
)

// checkCorrelation refuses a correlation rule Wazuh would read otherwise
// than written, or drop: parents and the rule it follows must be rules
// of the pack loaded before it, names and patterns must stay out of the
// XML's way.
func checkCorrelation(r rule, byOffset map[int]rule) error {
	if r.parent != catalogue.NoParent || (len(r.parents) == 0) == (len(r.stock) == 0) {
		return fmt.Errorf("a correlation rule hangs on no rules, or on the pack's and Wazuh's at once")
	}
	for _, id := range r.stock {
		if id < 1 || id >= CustomFirst {
			return fmt.Errorf("hangs on %d, which is no id of Wazuh's own ruleset", id)
		}
	}
	if len(r.stock) > 0 && !r.endpoint {
		return fmt.Errorf("hangs on Wazuh's rules outside the endpoint file, which loads after them")
	}
	if !catalogue.CorrelationBlock().Contains(r.offset) {
		return fmt.Errorf("outside the block of correlation rules")
	}
	for _, p := range r.parents {
		if q, ok := byOffset[p]; !ok || p >= r.offset || q.correlation {
			return fmt.Errorf("hangs on %d, which is no rule of the catalogue", p)
		}
	}
	if m := r.matchedSID; m != catalogue.NoParent {
		if _, ok := byOffset[m]; !ok || m >= r.offset {
			return fmt.Errorf("follows %d, which is no earlier rule of the pack", m)
		}
	}
	// Wazuh cuts a longer if_sid (error 1104, measured on 4.14.11 with
	// about 2000 bytes); hang on a group instead
	if r.onGroup == "" && len(r.parents)*8 > maxIfSID {
		return fmt.Errorf("an if_sid of %d rules is longer than %d bytes: hang on a group (OnGroup)", len(r.parents), maxIfSID)
	}
	if r.onGroup != "" && !groupName.MatchString(r.onGroup) {
		return fmt.Errorf("group %q", r.onGroup)
	}
	if r.frequency == 1 || r.frequency < 0 || r.frequency > 9999 || r.timeframe < 0 {
		return fmt.Errorf("frequency %d, time frame %d", r.frequency, r.timeframe)
	}
	if r.frequency > 0 && r.matchedSID == catalogue.NoParent && r.matchedGroup == "" {
		return fmt.Errorf("counts without naming what")
	}
	if (r.matchedSID != catalogue.NoParent || r.matchedGroup != "") && r.timeframe == 0 {
		return fmt.Errorf("counts without a time frame")
	}
	if r.matchedGroup != "" && !groupName.MatchString(r.matchedGroup) {
		return fmt.Errorf("group %q", r.matchedGroup)
	}
	for _, f := range append(append([]string(nil), r.same...), r.diff...) {
		if !fieldName.MatchString(f) {
			return fmt.Errorf("field name %q", f)
		}
	}
	for _, p := range r.patterns {
		if !fieldName.MatchString(p.Field) || strings.ContainsAny(p.Pattern, "<>&") || p.Pattern == "" {
			return fmt.Errorf("pattern %q on %q", p.Pattern, p.Field)
		}
	}
	for _, l := range r.lists {
		if !fieldName.MatchString(l.Field) || !listFile.MatchString(l.List) ||
			(l.Lookup != catalogue.MatchKey && l.Lookup != catalogue.NotMatchKey) {
			return fmt.Errorf("list check %+v", l)
		}
	}
	if r.time != "" && !clockTime.MatchString(r.time) || r.weekday != "" && !clockWeekday.MatchString(r.weekday) {
		return fmt.Errorf("time %q or weekday %q", r.time, r.weekday)
	}
	return nil
}

// checkDescription refuses what Wazuh's XML reader would show other than
// written: it decodes no entities, so &, < and > can't be written at
// all, and it fills in $(field).
func checkDescription(d string) error {
	if d == "" {
		return fmt.Errorf("no description")
	}
	if i := strings.IndexAny(d, "<>&"); i >= 0 {
		return fmt.Errorf("description %q has %q, which Wazuh's XML reader can't take", d, d[i])
	}
	if strings.Contains(d, "$(") {
		return fmt.Errorf("description %q has $(, which Wazuh fills in with a field of the event", d)
	}
	for _, c := range d {
		if c < 0x20 || c == 0x7f {
			return fmt.Errorf("description %q has a control character", d)
		}
	}
	return nil
}

// complianceGroups are a rule's compliance tags as Wazuh 4.x's group
// names: it moves pci_dss_10.2.4 into rule.pci_dss and so on.
func complianceGroups(c catalogue.Compliance) []string {
	var out []string
	for _, set := range []struct {
		prefix string
		tags   []string
	}{{"pci_dss_", c.PCIDSS}, {"gdpr_", c.GDPR}, {"hipaa_", c.HIPAA}, {"nist_800_53_", c.NIST80053}, {"tsc_", c.TSC}} {
		for _, t := range set.tags {
			out = append(out, set.prefix+t)
		}
	}
	return out
}

// pcreLiteral writes s as a PCRE2 pattern that matches exactly s: letters,
// digits, _ and - as they are, a regex character with a backslash, every
// other byte as \x{hh}, which also keeps &, <, > and quotes out of the
// XML.
func pcreLiteral(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '-':
			b.WriteByte(c)
		case strings.IndexByte(`\.^$|?*+()[]{}`, c) >= 0:
			b.WriteByte('\\')
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, `\x{%02x}`, c)
		}
	}
	return b.String()
}

// anchored is the pattern of a field match: the whole value and nothing
// else. \z, not $, which would also take the value with a newline after it.
func anchored(value string) string { return "^" + pcreLiteral(value) + `\z` }

// rulesXML writes a rules file without its header: the rules that go
// into file (RulesFile, CorrelationFile or EndpointFile).
func rulesXML(all []rule, base int, file string) []byte {
	var rules []rule
	for _, r := range all {
		if r.file() == file {
			rules = append(rules, r)
		}
	}
	if file == EndpointFile {
		// Wazuh keeps the alerts of a group for if_matched_group only from
		// the rules loaded before the rule that asks (measured on
		// 4.14.11: 117916 written after 117910 never started it), so the
		// rules that follow a session come after the rules that answer for
		// one, whatever their ids
		sort.SliceStable(rules, func(i, j int) bool { return rules[i].matchedGroup == "" && rules[j].matchedGroup != "" })
	}
	var b strings.Builder
	b.WriteString("<group name=\"neodesk,\">\n")
	for i, r := range rules {
		if i > 0 {
			b.WriteByte('\n')
		}
		if r.correlation {
			writeCorrelation(&b, r, base)
			continue
		}
		fmt.Fprintf(&b, "  <rule id=\"%d\" level=\"%d\">\n", base+r.offset, r.level)
		if r.parent != catalogue.NoParent {
			fmt.Fprintf(&b, "    <if_sid>%d</if_sid>\n", base+r.parent)
		}
		if r.location != "" {
			fmt.Fprintf(&b, "    <location type=\"pcre2\">%s</location>\n", r.location)
		}
		for _, p := range r.match {
			negate := ""
			if p.Negate {
				negate = ` negate="yes"`
			}
			fmt.Fprintf(&b, "    <field name=\"%s\" type=\"pcre2\"%s>%s</field>\n", p.Field, negate, anchored(p.Value))
		}
		writeTail(&b, r)
	}
	b.WriteString("</group>\n")
	return []byte(b.String())
}

// writeTail writes a rule's description, MITRE ids and groups and closes
// it.
func writeTail(b *strings.Builder, r rule) {
	fmt.Fprintf(b, "    <description>%s</description>\n", r.description)
	if len(r.mitre) > 0 {
		b.WriteString("    <mitre>\n")
		for _, m := range r.mitre {
			fmt.Fprintf(b, "      <id>%s</id>\n", m)
		}
		b.WriteString("    </mitre>\n")
	}
	if groups := append(append([]string(nil), r.groups[1:]...), complianceGroups(r.compliance)...); len(groups) > 0 {
		fmt.Fprintf(b, "    <group>%s,</group>\n", strings.Join(groups, ","))
	}
	b.WriteString("  </rule>\n")
}

// writeCorrelation writes a correlation rule. Wazuh 4.x counts with
// frequency and timeframe on the rule, if_matched_sid (one id) or
// if_matched_group, same_field and different_field on dynamic fields;
// lists are looked up by their path in etc/lists, which ossec.conf must
// declare.
func writeCorrelation(b *strings.Builder, r rule, base int) {
	attrs := ""
	if r.frequency > 0 {
		attrs += fmt.Sprintf(" frequency=\"%d\"", r.frequency)
	}
	if r.timeframe > 0 {
		attrs += fmt.Sprintf(" timeframe=\"%d\"", r.timeframe)
	}
	fmt.Fprintf(b, "  <rule id=\"%d\" level=\"%d\"%s>\n", base+r.offset, r.level, attrs)
	switch {
	case r.onGroup != "":
		fmt.Fprintf(b, "    <if_group>%s</if_group>\n", r.onGroup)
	case len(r.stock) > 0:
		ids := make([]string, len(r.stock))
		for i, id := range r.stock {
			ids[i] = strconv.Itoa(id)
		}
		fmt.Fprintf(b, "    <if_sid>%s</if_sid>\n", strings.Join(ids, ", "))
	default:
		ids := make([]string, len(r.parents))
		for i, p := range r.parents {
			ids[i] = strconv.Itoa(base + p)
		}
		fmt.Fprintf(b, "    <if_sid>%s</if_sid>\n", strings.Join(ids, ", "))
	}
	if r.matchedSID != catalogue.NoParent {
		fmt.Fprintf(b, "    <if_matched_sid>%d</if_matched_sid>\n", base+r.matchedSID)
	}
	if r.matchedGroup != "" {
		fmt.Fprintf(b, "    <if_matched_group>%s</if_matched_group>\n", r.matchedGroup)
	}
	for _, f := range r.same {
		fmt.Fprintf(b, "    <same_field>%s</same_field>\n", f)
	}
	for _, f := range r.diff {
		fmt.Fprintf(b, "    <different_field>%s</different_field>\n", f)
	}
	for _, p := range r.patterns {
		fmt.Fprintf(b, "    <field name=\"%s\" type=\"pcre2\">%s</field>\n", p.Field, p.Pattern)
	}
	for _, l := range r.lists {
		fmt.Fprintf(b, "    <list field=\"%s\" lookup=\"%s\">etc/lists/%s</list>\n", l.Field, l.Lookup, l.List)
	}
	if r.time != "" {
		fmt.Fprintf(b, "    <time>%s</time>\n", r.time)
	}
	if r.weekday != "" {
		fmt.Fprintf(b, "    <weekday>%s</weekday>\n", r.weekday)
	}
	writeTail(b, r)
}

// decodersXML writes the decoder file without its header.
//
// The parent decoder neodesk matches the program name only. The program
// name comes from Wazuh's pre-decoder, which reads the RFC 3164 header
// (remoted has taken the <PRI> off before) and drops a pid
// ("neodesk[47]"); PCRE2 matches case-sensitively, where Wazuh's default
// matcher would also take "NeoDesk". The JSON plugin sits in a child,
// neodesk-json, on lines that start with "{": once a decoder has
// children, Wazuh runs only them, so a site's own child of neodesk would
// otherwise switch off the JSON decoding of every NeoDesk line. Alerts
// name the parent: decoder.name is neodesk either way.
func decodersXML() []byte {
	return []byte(`<decoder name="neodesk">
  <program_name type="pcre2">^neodesk$</program_name>
</decoder>

<decoder name="neodesk-json">
  <parent>neodesk</parent>
  <prematch type="pcre2">^{</prematch>
  <plugin_decoder>JSON_Decoder</plugin_decoder>
</decoder>
`)
}

// DeviceDecoder is the name of the decoder that takes the lines of a
// device audit file; alerts name it in decoder.name.
const DeviceDecoder = "neodesk-device"

// devicePrematch is what makes a line one of a device audit file: a
// NeoDesk event line, as the app writes it (integration first), whose
// event object has origin device. The event object holds no other
// object, so [^{}]* stays inside it: an origin elsewhere in a line (a
// server's ticket event says ticket.origin device) doesn't count. A
// value can't fake the unescaped quotes of the members, and the server's
// own events carry "origin":"server".
const devicePrematch = `^\{"integration":"neodesk",.*"event":\{[^{}]*"origin":"device"`

var devicePrematchRE = regexp.MustCompile(devicePrematch)

// jsonDecoder is the decoder that takes an event line sent as JSON (read
// from a file or through the API): the device decoder for a line of a
// device audit file, Wazuh's JSON decoder for every other.
func jsonDecoder(event string) string {
	if devicePrematchRE.MatchString(event) {
		return DeviceDecoder
	}
	return "json"
}

// deviceDecodersXML writes the device decoder file without its header.
//
// The parent neodesk-device takes a device audit line by its first bytes
// (devicePrematch). Its file loads before Wazuh's JSON decoder, and
// Wazuh hands a line to the first top-level decoder that matches. Once a
// decoder has children Wazuh runs only them, so the JSON plugin sits in a
// child, and two siblings of the same name add the session's ID server
// and relay without scheme, port, brackets or a trailing dot
// (catalogue.DecodedFields), so a CDB list of host names
// (neodesk-servers) finds them. The app writes host names in lower case;
// Wazuh's decoders can't change case, so the list holds them in lower
// case too. A sibling whose
// pattern doesn't match leaves the others' fields. (?| ) numbers both
// alternatives as one group. Measured on 4.14.11: a child of Wazuh's
// own json decoder instead would stop the JSON decoding of every other
// JSON line that it doesn't match.
func deviceDecodersXML() []byte {
	host := func(key, field string) string {
		return fmt.Sprintf(`<decoder name="neodesk-device-json">
  <parent>neodesk-device</parent>
  <regex type="pcre2">"%s":"(?:[a-z][a-z0-9+.-]*://)?(?|\[([0-9a-f:]+)\]|([^":/\[]+?))\.?(?=[:"/])</regex>
  <order>%s</order>
</decoder>
`, key, field)
	}
	return []byte(`<decoder name="` + DeviceDecoder + `">
  <prematch type="pcre2">` + devicePrematch + `</prematch>
</decoder>

<decoder name="neodesk-device-json">
  <parent>neodesk-device</parent>
  <plugin_decoder offset="after_parent">JSON_Decoder</plugin_decoder>
</decoder>

` + host("rendezvous_server", catalogue.DecodedFields[0]) + "\n" + host("relay_server", catalogue.DecodedFields[1]))
}

// build writes the files for a base and the hash of what it wrote.
func (s *source) build(base int) (bodies, string, error) {
	vectors, err := jsonLines(s.vectors)
	if err != nil {
		return bodies{}, "", err
	}
	sequences, err := jsonLines(s.sequences)
	if err != nil {
		return bodies{}, "", err
	}
	b := bodies{deviceDecoders: deviceDecodersXML(), decoders: decodersXML(), rules: rulesXML(s.rules, base, RulesFile),
		correlation: rulesXML(s.rules, base, CorrelationFile), endpoint: rulesXML(s.rules, base, EndpointFile),
		vectors: vectors, sequences: sequences, lists: listBodies()}
	return b, contentHash(b), nil
}
