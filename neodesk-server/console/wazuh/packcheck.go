package wazuh

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/pack"
)

// maxListedFailures is how many failed checks a run lists by name.
const maxListedFailures = 10

// blocking are Wazuh's warnings that a rule is dropped or skipped: a new
// one fails a change, as it does in the hand installer. 7616 (a rule's
// list is not loaded) and 1103 (a declared list is missing) count too.
var blocking = map[int]bool{1103: true, 7612: true, 7616: true, 7617: true, 7619: true}

// packCheck is one event of the spot check, in one way of sending it.
type packCheck struct {
	v    pack.Vector
	mode string
}

// The way the checks are sent, as the hand installer sends them.
const (
	checkJSONLocation   = "/var/lib/neodesk/wazuh/neodesk.json"
	checkSyslogHeader   = "Dec  5 10:15:00 desk-01 "
	checkSyslogLocation = "198.51.100.10"
)

func (ch packCheck) event() LogtestEvent {
	if ch.mode == pack.ModeSyslog {
		program := ch.v.Program
		if program == "" {
			program = "neodesk"
		}
		return LogtestEvent{Event: checkSyslogHeader + program + ": " + ch.v.Event, Format: "syslog", Location: checkSyslogLocation}
	}
	location := checkJSONLocation
	if ch.v.Location != "" {
		// a line of the device audit file is taken only from the file
		location = ch.v.Location
	}
	return LogtestEvent{Event: ch.v.Event, Format: "json", Location: location}
}

func (ch packCheck) name() string { return "[" + ch.mode + "] " + ch.v.Name }

// probe is the event a removal starts its logtest session with: it only
// reads the warnings of the ruleset on disk.
var probe = LogtestEvent{Event: `{"integration":"neodesk","neodesk":{"schema":1}}`, Format: "json", Location: checkJSONLocation}

// spotChecks picks the vectors an install sends through Wazuh's API. All
// of them (about 1800, each as a JSON line and as a syslog line) would
// take two hours at the default budget of 30 requests a minute, and
// Wazuh's API runs one event per request. CI sends every vector to both
// tested versions for the same bytes (contrib/wazuh/check.sh), so the
// install checks what only the real manager can show: that its ruleset
// takes the files, that the decoder answers, and that each part of the
// rule tree raises its rules. The pick: the first event row and the first
// audit row of each category, every row of level 10 and up, the first
// vector of every other case, and the first rows and the foreign event
// also as syslog lines.
func spotChecks(p *pack.Pack) ([]packCheck, error) {
	f, ok := p.File(pack.VectorsFile)
	if !ok {
		return nil, errors.New("the pack has no vectors")
	}
	var all []pack.Vector
	sc := bufio.NewScanner(bytes.NewReader(f.Data))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		var v pack.Vector
		if err := json.Unmarshal(sc.Bytes(), &v); err != nil {
			return nil, fmt.Errorf("a vector can't be read: %w", err)
		}
		all = append(all, v)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	var out []packCheck
	seen := map[string]bool{}
	add := func(v pack.Vector, mode string) {
		if len(v.Modes) > 0 && !slices.Contains(v.Modes, mode) {
			return
		}
		if key := mode + " " + v.Name; !seen[key] {
			seen[key] = true
			out = append(out, packCheck{v, mode})
		}
	}
	firstOf := map[string]bool{}
	for _, v := range all {
		category := ""
		if len(v.Groups) > 1 {
			category = v.Groups[1]
		}
		kind, _, _ := strings.Cut(v.Name, " ")
		var key string
		switch {
		case v.Case == pack.CaseRow:
			key = "row " + kind + " " + category
		default:
			key = "case " + v.Case
		}
		if !firstOf[key] {
			firstOf[key] = true
			add(v, pack.ModeJSON)
			if len(v.Modes) == 1 {
				add(v, v.Modes[0])
			}
		}
		if v.Case == pack.CaseRow && v.Level >= 10 {
			add(v, pack.ModeJSON)
		}
	}
	// The syslog decoder: the first event row, the first audit row, the
	// foreign event
	var firstEvent, firstAudit, foreign bool
	for _, v := range all {
		kind, _, _ := strings.Cut(v.Name, " ")
		switch {
		case v.Case == pack.CaseRow && kind == "event" && !firstEvent:
			firstEvent = true
			add(v, pack.ModeSyslog)
		case v.Case == pack.CaseRow && kind != "event" && !firstAudit:
			firstAudit = true
			add(v, pack.ModeSyslog)
		case v.Case == pack.CaseForeign && !foreign:
			foreign = true
			add(v, pack.ModeSyslog)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("the pack has no vectors")
	}
	return out, nil
}

// judge compares logtest's answer with what a check expects: the rule id,
// level, groups, compliance tags, MITRE ids and decoder. A site rule
// (inside Wazuh's range for custom rules, outside the pack's ids) that
// answers instead of the expected rule comes back as site: the caller
// passes it only when it hangs on the expected rule. A stock rule (below
// 100000) or none fails. The problem names only the pack's own rules and
// decoders: anything else is "another rule" or "another decoder".
func judge(ch packCheck, out *LogtestResult, base int) (problem string, site int) {
	want := "json"
	switch {
	case ch.mode == pack.ModeSyslog:
		want = "neodesk"
	case ch.v.Decoder != "":
		// a line of a device audit file: the pack's device decoder
		want = ch.v.Decoder
	}
	ours := func(id int) bool { return id >= base && id < base+catalogue.Size }
	got := describeAnswer(out, want, ours, ch.v.Groups)
	if !ch.v.AnyDecoder && out.Decoder != want {
		return "want decoder " + want + "; Wazuh answered " + got, 0
	}
	if ch.v.Offset == pack.NoRule {
		if out.Rule != nil && ours(out.Rule.ID) {
			return fmt.Sprintf("want no rule from %d to %d; Wazuh answered %s", base, base+catalogue.Size-1, got), 0
		}
		return "", 0
	}
	id := base + ch.v.Offset
	expect := fmt.Sprintf("want rule %d level %d groups %s", id, ch.v.Level, strings.Join(ch.v.Groups, ","))
	r := out.Rule
	if r == nil {
		return expect + "; Wazuh answered " + got, 0
	}
	if r.ID != id {
		if !ours(r.ID) && r.ID >= pack.CustomFirst && r.ID <= pack.CustomLast {
			return "", r.ID
		}
		return expect + "; Wazuh answered " + got, 0
	}
	if r.Level != ch.v.Level || !slices.Equal(r.Groups, ch.v.Groups) || !slices.Equal(r.PCIDSS, ch.v.PCIDSS) || !slices.Equal(r.GDPR, ch.v.GDPR) ||
		!slices.Equal(r.HIPAA, ch.v.HIPAA) || !slices.Equal(r.NIST80053, ch.v.NIST80053) || !slices.Equal(r.TSC, ch.v.TSC) || !slices.Equal(r.MITRE, ch.v.MITRE) {
		return expect + "; Wazuh answered " + got, 0
	}
	return "", 0
}

// describeAnswer says what logtest answered in numbers and the pack's own
// names: a rule of the pack by its id and level, its groups as the
// expected ones (named from the shipped vector) or as "other groups (n)",
// any other rule by its id and level only; the expected decoder by name
// and any other as "another decoder". Nothing the manager names reaches
// the text.
func describeAnswer(out *LogtestResult, want string, ours func(int) bool, expected []string) string {
	dec := "decoder " + want
	switch out.Decoder {
	case want:
	case "":
		dec = "no decoder"
	default:
		dec = "another decoder"
	}
	switch {
	case out.Rule == nil:
		return "no rule, " + dec
	case ours(out.Rule.ID):
		groups := "the expected groups " + strings.Join(expected, ",")
		if !slices.Equal(out.Rule.Groups, expected) {
			groups = fmt.Sprintf("other groups (%d)", len(out.Rule.Groups))
		}
		return fmt.Sprintf("rule %d level %d, %s, %s", out.Rule.ID, out.Rule.Level, groups, dec)
	default:
		return fmt.Sprintf("another rule (%d, level %d), %s", out.Rule.ID, out.Rule.Level, dec)
	}
}

// warnCounts counts warnings by their number and ids. Warnings without
// ids (two 1103s) are told apart by how many there are.
func warnCounts(ws []Warning) map[string]int {
	out := map[string]int{}
	for _, w := range ws {
		out[w.Key()]++
	}
	return out
}

// newWarnings are the blocking warnings beyond those there were before,
// by number, ids and count. A pack rule whose stock parent this manager
// lacks is left out, not a reason to stop (stockParentGone).
func newWarnings(before map[string]int, after []Warning, base int) []Warning {
	gone := stockParentGone(after, base)
	seen := map[string]int{}
	var out []Warning
	for _, w := range after {
		if !blocking[w.Code] {
			continue
		}
		if (w.Code == 7617 && len(w.IDs) == 2 || w.Code == 7619 && len(w.IDs) == 1) && gone[w.IDs[len(w.IDs)-1]] != 0 {
			continue
		}
		seen[w.Key()]++
		if seen[w.Key()] > before[w.Key()] {
			out = append(out, w)
		}
	}
	return out
}

func warningSentences(ws []Warning) string {
	parts := make([]string, 0, len(ws))
	for _, w := range ws {
		parts = append(parts, fmt.Sprintf("%s (Wazuh warning %d)", strings.TrimSuffix(w.Message, "."), w.Code))
	}
	return strings.Join(parts, "; ") + "."
}

// baseline checks that the manager's configuration loads before any
// change and reads the warnings of its ruleset as it is: a change is
// judged by the warnings it adds, not by those a site has already.
func (r *packRun) baseline(ev LogtestEvent) (map[string]int, bool) {
	v, err := r.cl.Validate(r.ctx)
	if err != nil {
		r.fail(PackStageBaseline, "", "NeoDesk could not check the configuration", err)
		r.rec.Error = "NeoDesk could not check the configuration before the change."
		return nil, false
	}
	if !v.OK {
		r.validationStages(PackStageBaseline, v, "The configuration doesn't load before any change")
		r.rec.Error = "Wazuh's configuration doesn't load before any change: fix that first."
		return nil, false
	}
	warnings, failed, err := r.session(ev)
	if err != nil {
		r.fail(PackStageBaseline, "", "NeoDesk could not start a logtest session", err)
		r.rec.Error = "NeoDesk could not read Wazuh's warnings before the change."
		return nil, false
	}
	if failed {
		r.add(PackStage{ID: PackStageBaseline, State: StateFailed, Warnings: warnings,
			Message: "Wazuh's ruleset doesn't load before any change: fix that first. The reason is in the manager's log (/var/ossec/logs/ossec.log)."})
		r.rec.Error = "Wazuh's ruleset doesn't load before any change: fix that first."
		return nil, false
	}
	msg := "The configuration loads; the ruleset loads without warnings."
	if len(warnings) > 0 {
		msg = fmt.Sprintf("The configuration loads; the ruleset loads with %s of its own, which NeoDesk leaves as they are.", englishCount(len(warnings), "warning", "warnings"))
	}
	r.add(PackStage{ID: PackStageBaseline, State: StateOK, Message: msg})
	return warnCounts(warnings), true
}

// session starts a logtest session with one event, reads the warnings of
// the ruleset it loaded from disk, and closes it.
func (r *packRun) session(ev LogtestEvent) ([]Warning, bool, error) {
	out, err := r.cl.Logtest(r.ctx, ev)
	if err != nil {
		return nil, false, err
	}
	if out.Token != "" {
		_ = r.cl.CloseLogtest(r.ctx, out.Token)
	}
	return out.Warnings, out.Errors, nil
}

func (r *packRun) validationStages(id string, v *Validation, msg string) {
	st := PackStage{ID: id, State: StateFailed, Message: msg + ". The reason is in the manager's log (/var/ossec/logs/ossec.log)."}
	if len(v.Codes) > 0 {
		st.Code = v.Codes[0]
		st.Message = fmt.Sprintf("%s (Wazuh error %d: %s). The reason is in the manager's log (/var/ossec/logs/ossec.log).", msg, st.Code, codeText(TargetAPI, st.Code, 200))
	}
	r.add(st)
}

// descends reports whether a site's rule hangs on want through site
// rules, by the rules' parents as Wazuh lists them. cache keeps what was
// read.
func (r *packRun) descends(id, want, base int, cache map[int][]int) bool {
	ours := func(n int) bool { return n >= base && n < base+catalogue.Size }
	seen := map[int]bool{}
	todo := []int{id}
	for depth := 0; len(todo) > 0 && depth < 8; depth++ {
		var ask []int
		for _, n := range todo {
			if _, ok := cache[n]; !ok {
				ask = append(ask, n)
			}
		}
		if len(ask) > 0 {
			got, err := r.cl.RuleParents(r.ctx, ask)
			if err != nil {
				return false
			}
			for _, n := range ask {
				cache[n] = got[n]
			}
		}
		var next []int
		for _, n := range todo {
			for _, p := range cache[n] {
				switch {
				case p == want:
					return true
				case seen[p] || ours(p) || p < pack.CustomFirst:
				default:
					seen[p] = true
					next = append(next, p)
				}
			}
		}
		todo = next
	}
	return false
}

// check runs the spot check through one logtest session. Its first event
// starts the session, which loads the rules, decoders and lists from
// disk: the files just uploaded, before analysisd runs them. The
// session's warnings are compared with those of before.
func (r *packRun) check(checks []packCheck, base int, before map[string]int) bool {
	r.at(PackStageLogtest)
	token := ""
	defer func() {
		if token != "" {
			_ = r.cl.CloseLogtest(r.ctx, token)
		}
	}()
	var failures, overrides []string
	parents := map[int][]int{}
	for i, ch := range checks {
		ev := ch.event()
		ev.Token = token
		out, err := r.cl.Logtest(r.ctx, ev)
		if err != nil {
			r.fail(PackStageLogtest, ch.name(), "NeoDesk could not run the event through logtest", err)
			return false
		}
		token = out.Token
		if i == 0 || len(out.Warnings) > 0 {
			// A session that ended starts again and loads the ruleset anew
			if out.Errors {
				r.add(PackStage{ID: PackStageWarnings, State: StateFailed, Warnings: out.Warnings,
					Message: "Wazuh's ruleset doesn't load with the change. The reason is in the manager's log (/var/ossec/logs/ossec.log)."})
				return false
			}
			if added := newWarnings(before, out.Warnings, base); len(added) > 0 {
				r.add(PackStage{ID: PackStageWarnings, State: StateFailed, Warnings: added,
					Message: "With the change Wazuh drops or skips rules it didn't before: " + warningSentences(added)})
				return false
			}
			if i == 0 {
				r.add(PackStage{ID: PackStageWarnings, State: StateOK, Message: "No new warning that Wazuh drops or skips a rule."})
				r.leftOut(out.Warnings, base)
			}
		}
		problem, site := judge(ch, out, base)
		if problem == "" && site != 0 {
			want := base + ch.v.Offset
			if r.descends(site, want, base, parents) {
				overrides = append(overrides, fmt.Sprintf("%s: rule %d of the site on %d", ch.name(), site, want))
			} else {
				problem = fmt.Sprintf("want rule %d; Wazuh answered another rule (%d) that doesn't hang on it", want, site)
			}
		}
		if problem != "" {
			failures = append(failures, ch.name())
			if len(failures) <= maxListedFailures {
				r.add(PackStage{ID: PackStageLogtest, Subject: ch.name(), State: StateFailed, Message: problem + "."})
			}
		}
	}
	if len(failures) > maxListedFailures {
		r.add(PackStage{ID: PackStageLogtest, State: StateFailed, Message: fmt.Sprintf("And %s failed.", englishCount(len(failures)-maxListedFailures, "more check", "more checks"))})
	}
	if len(failures) > 0 {
		return false
	}
	st := PackStage{ID: PackStageLogtest, State: StateOK, Message: fmt.Sprintf("%s raised the rules the pack expects.", englishCount(len(checks), "check", "checks"))}
	if len(overrides) > 0 {
		st.State = StateWarning
		st.Message = fmt.Sprintf("%s raised the rules the pack expects; in %d a rule of the site that hangs on the pack's answered instead (%s).",
			englishCount(len(checks), "check", "checks"), len(overrides), strings.Join(overrides, "; "))
	}
	r.add(st)
	return true
}

// listUse finds the lists a rule file looks up.
var listUse = regexp.MustCompile(`<list\b[^>]*>\s*etc/lists/([A-Za-z0-9_.-]+)\s*</list>`)

// neededLists are the lists a rule file looks up, by ListName.
func neededLists(data []byte) []string {
	seen := map[string]bool{}
	var out []string
	for _, m := range listUse.FindAllSubmatch(data, -1) {
		if n := ListName(string(m[1])); !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}
