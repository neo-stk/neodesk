package wazuh

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var updatePolicies = flag.Bool("update-policies", false, "rewrite the policy goldens in testdata/sca-policy")

// testServers are an installation's servers for the policy tests.
var testServers = ClientServers{IDServer: "desk.example.com", Relay: "relay.example.com:21117",
	Key: "OeVuKk5nlHiXp+APNn0Y3pC1Iwpwn44JGqrQCsWqmBw="}

// policyVariants are the kinds of device a policy is made for, by golden.
func policyVariants() map[string]PolicyTarget {
	off, on := false, true
	return map[string]PolicyTarget{
		"windows-desktop":                {OS: "windows", Product: ProductDesktop},
		"windows-desktop-unattended-off": {OS: "windows", Product: ProductDesktop, Unattended: &off},
		"windows-desktop-unattended-on":  {OS: "windows", Product: ProductDesktop, Unattended: &on},
		"windows-companion":              {OS: "windows", Product: ProductCompanion, Unattended: &off, InstallFile: true},
		"windows-headless":               {OS: "windows", Product: ProductHeadless},
		"linux-desktop":                  {OS: "linux", Product: ProductDesktop, Format: "deb"},
		"linux-desktop-unattended-off":   {OS: "linux", Product: ProductDesktop, Unattended: &off, Format: "rpm"},
		"linux-headless":                 {OS: "linux", Product: ProductHeadless, Unattended: &off, Format: "deb"},
		"linux-headless-rpm":             {OS: "linux", Product: ProductHeadless, Format: "rpm"},
		"linux-headless-unknown":         {OS: "linux", Product: ProductHeadless},
	}
}

// parsedPolicy is a policy as readPolicy reads it back.
type parsedPolicy struct {
	policy       map[string]string
	requirements map[string]string
	reqRules     []string
	checks       []parsedCheck
}

type parsedCheck struct {
	fields map[string]string
	rules  []string
}

// yamlScalar reads a YAML single-quoted scalar, or a plain word.
func yamlScalar(t *testing.T, v string) string {
	t.Helper()
	if !strings.HasPrefix(v, "'") {
		if !regexp.MustCompile(`^[a-z0-9]+$`).MatchString(v) {
			t.Fatalf("plain scalar %q", v)
		}
		return v
	}
	if len(v) < 2 || !strings.HasSuffix(v, "'") {
		t.Fatalf("unterminated scalar %q", v)
	}
	inner := v[1 : len(v)-1]
	if strings.Contains(strings.ReplaceAll(inner, "''", ""), "'") {
		t.Fatalf("a lone quote in %q", v)
	}
	return strings.ReplaceAll(inner, "''", "'")
}

// readPolicy reads the generated YAML back strictly: every line must be
// one the generator writes, every scalar quoted as YAML wants it.
func readPolicy(t *testing.T, text string) parsedPolicy {
	t.Helper()
	p := parsedPolicy{policy: map[string]string{}, requirements: map[string]string{}}
	section := ""
	var check *parsedCheck
	inRules := false
	keyValue := regexp.MustCompile(`^([a-z_]+): (.+)$`)
	for i, line := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "#"):
			continue
		case line == "policy:" || line == "requirements:" || line == "checks:":
			section, inRules = strings.TrimSuffix(line, ":"), false
			continue
		}
		if strings.ContainsAny(line, "\t\r") {
			t.Fatalf("line %d has a tab or CR: %q", i+1, line)
		}
		switch section {
		case "policy", "requirements":
			if line == "  rules:" && section == "requirements" {
				inRules = true
				continue
			}
			if inRules {
				if !strings.HasPrefix(line, "    - ") {
					t.Fatalf("line %d: %q", i+1, line)
				}
				p.reqRules = append(p.reqRules, yamlScalar(t, line[6:]))
				continue
			}
			m := keyValue.FindStringSubmatch(strings.TrimPrefix(line, "  "))
			if m == nil || !strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "   ") {
				t.Fatalf("line %d: %q", i+1, line)
			}
			if section == "policy" {
				p.policy[m[1]] = yamlScalar(t, m[2])
			} else {
				p.requirements[m[1]] = yamlScalar(t, m[2])
			}
		case "checks":
			switch {
			case strings.HasPrefix(line, "  - id: "):
				p.checks = append(p.checks, parsedCheck{fields: map[string]string{"id": line[8:]}})
				check, inRules = &p.checks[len(p.checks)-1], false
			case line == "    rules:" && check != nil:
				inRules = true
			case inRules && strings.HasPrefix(line, "      - "):
				check.rules = append(check.rules, yamlScalar(t, line[8:]))
			case check != nil && !inRules && strings.HasPrefix(line, "    ") && !strings.HasPrefix(line, "     "):
				m := keyValue.FindStringSubmatch(line[4:])
				if m == nil {
					t.Fatalf("line %d: %q", i+1, line)
				}
				check.fields[m[1]] = yamlScalar(t, m[2])
			default:
				t.Fatalf("line %d: %q", i+1, line)
			}
		default:
			t.Fatalf("line %d outside a section: %q", i+1, line)
		}
	}
	return p
}

// ruleTarget is a rule's type and target: f: a file, r: a registry key,
// c: a command (Wazuh's SCA rule types, "not " negating the rule).
var ruleTarget = regexp.MustCompile(`^(not )?(f|r|c):(\S.*)$`)

// checkRule checks a rule against Wazuh's SCA rule grammar as far as Go
// can: a type and target, then " -> " and content checks; for a registry
// rule a value name between them; content checks joined by " && ", each
// r:REGEX, !r:REGEX or n:REGEX compare OP NUMBER, every regex a valid
// regular expression (Go's syntax is a subset of PCRE2's) with no quote
// characters; no other operator words anywhere.
func checkRule(t *testing.T, rule string, existence bool) {
	t.Helper()
	parts := strings.Split(rule, " -> ")
	m := ruleTarget.FindStringSubmatch(parts[0])
	if m == nil {
		t.Fatalf("rule %q: no type and target", rule)
	}
	kind, target := m[2], m[3]
	if strings.Contains(target, "->") || strings.Contains(target, "&&") || strings.ContainsAny(target, "'\"$\n") {
		t.Fatalf("rule %q: target %q", rule, target)
	}
	switch kind {
	case "f":
		if !strings.HasPrefix(target, "/") && !regexp.MustCompile(`^C:\\`).MatchString(target) {
			t.Fatalf("rule %q: a file's path is absolute", rule)
		}
	case "r":
		if !strings.HasPrefix(target, `HKEY_LOCAL_MACHINE\`) {
			t.Fatalf("rule %q: registry key", rule)
		}
	case "c":
		// The only commands are the package managers' version queries
		if !regexp.MustCompile(`^(dpkg-query -W|rpm -q) [a-z-]+$`).MatchString(target) {
			t.Fatalf("rule %q: command %q", rule, target)
		}
	}
	if existence {
		if len(parts) != 1 {
			t.Fatalf("requirement %q is not an existence check", rule)
		}
		return
	}
	// A check may test a file's or a registry key's existence alone
	if len(parts) == 1 {
		if kind != "f" && kind != "r" {
			t.Fatalf("rule %q: only a file or a registry key exists alone", rule)
		}
		return
	}
	content := parts[1:]
	if kind == "r" {
		if len(content) > 2 || !regexp.MustCompile(`^[A-Za-z]+$`).MatchString(content[0]) {
			t.Fatalf("rule %q: registry value", rule)
		}
		// A registry value may be checked for its existence alone
		if len(content) == 1 {
			return
		}
		content = content[1:]
	}
	if len(content) != 1 {
		t.Fatalf("rule %q: %d content parts", rule, len(content))
	}
	for _, op := range strings.Split(content[0], " && ") {
		var expr string
		switch {
		case strings.HasPrefix(op, "r:"):
			expr = op[2:]
		case strings.HasPrefix(op, "!r:"):
			expr = op[3:]
		case strings.HasPrefix(op, "n:"):
			n := regexp.MustCompile(`^n:(\S+) compare (<|<=|==|!=|>=|>) (\d+)$`).FindStringSubmatch(op)
			if n == nil {
				t.Fatalf("rule %q: numeric check %q", rule, op)
			}
			expr = n[1]
			if re := regexp.MustCompile(expr); re.NumSubexp() != 1 {
				t.Fatalf("rule %q: a numeric check has one group", rule)
			}
		default:
			t.Fatalf("rule %q: content check %q", rule, op)
		}
		if strings.ContainsAny(expr, " '\"") {
			t.Fatalf("rule %q: regex %q holds a space or a quote", rule, expr)
		}
		if _, err := regexp.Compile(expr); err != nil {
			t.Fatalf("rule %q: %v", rule, err)
		}
	}
}

// checkPolicy reads a policy back and checks its shape: the policy's
// fields, the file name, requirements, NeoDesk's check ids, conditions
// and every rule's grammar.
func checkPolicy(t *testing.T, p *ClientPolicy) parsedPolicy {
	t.Helper()
	got := readPolicy(t, p.Content)
	if got.policy["id"] != SCAPolicyID || got.policy["file"] != p.Name || got.policy["name"] == "" || got.policy["description"] == "" ||
		got.policy["regex_type"] != "pcre2" || len(got.policy) != 5 {
		t.Errorf("policy section %v", got.policy)
	}
	if got.requirements["condition"] != "any" || got.requirements["title"] == "" || len(got.reqRules) == 0 {
		t.Errorf("requirements %v %v", got.requirements, got.reqRules)
	}
	for _, r := range got.reqRules {
		checkRule(t, r, true)
	}
	seen := map[int]bool{}
	for _, c := range got.checks {
		id, err := strconv.Atoi(c.fields["id"])
		if err != nil || id < SCACheckFirst || id > SCACheckLast || seen[id] {
			t.Errorf("check id %q", c.fields["id"])
		}
		seen[id] = true
		if !slices.Contains([]string{"all", "any", "none"}, c.fields["condition"]) || c.fields["title"] == "" || len(c.rules) == 0 {
			t.Errorf("check %v", c.fields)
		}
		for _, r := range c.rules {
			checkRule(t, r, false)
		}
	}
	sum := sha256.Sum256([]byte(p.Content))
	if p.SHA256 != hex.EncodeToString(sum[:]) || len(p.Content) > MaxSCAPolicy || strings.ContainsRune(p.Content, 0) {
		t.Errorf("sha256 %s, %d bytes", p.SHA256, len(p.Content))
	}
	if !regexp.MustCompile(`^neodesk-client-[0-9a-f]{8}\.yml$`).MatchString(p.Name) {
		t.Errorf("name %q", p.Name)
	}
	return got
}

func checkIDs(p parsedPolicy) []int {
	var ids []int
	for _, c := range p.checks {
		id, _ := strconv.Atoi(c.fields["id"])
		ids = append(ids, id)
	}
	return ids
}

// The policy for each system and product is its golden, reads back as
// Wazuh's grammar wants it, and checks what the variant should: the
// unattended check only for Desktop with unattended access off, the
// version check where a key or the package manager has the version (not
// Windows Headless).
func TestThePolicyOfEachSystemAndProduct(t *testing.T) {
	want := map[string][]int{
		"windows-desktop":                {checkIDServer, checkRelay, checkKey, checkVersion},
		"windows-desktop-unattended-off": {checkIDServer, checkRelay, checkKey, checkUnattended, checkVersion},
		"windows-desktop-unattended-on":  {checkIDServer, checkRelay, checkKey, checkVersion},
		"windows-companion":              {checkIDServer, checkRelay, checkKey},
		"windows-headless":               {checkIDServer, checkRelay, checkKey, checkVersion},
		"linux-desktop":                  {checkIDServer, checkRelay, checkKey, checkVersion},
		"linux-desktop-unattended-off":   {checkIDServer, checkRelay, checkKey, checkUnattended, checkVersion},
		"linux-headless":                 {checkIDServer, checkRelay, checkKey, checkVersion},
		"linux-headless-rpm":             {checkIDServer, checkRelay, checkKey, checkVersion},
		"linux-headless-unknown":         {checkIDServer, checkRelay, checkKey},
	}
	names := map[string]string{}
	for name, target := range policyVariants() {
		p, err := GeneratePolicy(testServers, "1.6.0", target)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := checkPolicy(t, p)
		if ids := checkIDs(got); !slices.Equal(ids, want[name]) {
			t.Errorf("%s: checks %v, want %v", name, ids, want[name])
		}
		golden := filepath.Join("testdata", "sca-policy", name+".yml")
		if *updatePolicies {
			if err := os.MkdirAll(filepath.Dir(golden), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(golden, []byte(p.Content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		raw, err := os.ReadFile(golden)
		if err != nil {
			t.Fatalf("%v (run with -update-policies)", err)
		}
		if string(raw) != p.Content {
			t.Errorf("%s differs from its golden (run with -update-policies and read the diff)", name)
		}
		names[name] = p.Name
	}
	// Each kind of device has its own text, so its own name, but for an
	// access policy that changes nothing (unattended access on)
	seen := map[string]string{}
	for _, variant := range slices.Sorted(func(yield func(string) bool) {
		for v := range names {
			if !yield(v) {
				return
			}
		}
	}) {
		name := names[variant]
		if other, ok := seen[name]; ok && !(other == "windows-desktop" && variant == "windows-desktop-unattended-on") {
			t.Errorf("%s and %s share %s", variant, other, name)
		}
		seen[name] = variant
	}
	// macOS, the Companion on Linux, a Companion without its install-time
	// file (built by the console's generator) and other products get none
	for _, target := range []PolicyTarget{{OS: "macos", Product: ProductDesktop}, {OS: "linux", Product: ProductCompanion},
		{OS: "windows", Product: ProductCompanion},
		{OS: "windows", Product: "neodesk-support-app"}, {OS: "", Product: ProductDesktop}} {
		if _, err := GeneratePolicy(testServers, "", target); !errors.Is(err, ErrNoPolicyFor) {
			t.Errorf("%+v: %v", target, err)
		}
	}
}

// The checks match what they should on the lines the client writes: the
// regular expressions taken from the policy, run on the lines.
func TestThePolicysChecksMatchTheClientsLines(t *testing.T) {
	p, err := GeneratePolicy(testServers, "1.6.0", policyVariants()["windows-desktop-unattended-off"])
	if err != nil {
		t.Fatal(err)
	}
	rules := map[int][]string{}
	for _, c := range readPolicy(t, p.Content).checks {
		id, _ := strconv.Atoi(c.fields["id"])
		rules[id] = c.rules
	}
	type op struct {
		re  *regexp.Regexp
		neg bool
	}
	ops := func(rule string) []op {
		parts := strings.Split(rule, " -> ")
		var out []op
		for _, o := range strings.Split(parts[len(parts)-1], " && ") {
			neg := strings.HasPrefix(o, "!")
			o = strings.TrimPrefix(o, "!")
			expr := strings.TrimPrefix(o, "r:")
			if strings.HasPrefix(o, "n:") {
				expr = strings.SplitN(o[2:], " compare ", 2)[0]
			}
			out = append(out, op{regexp.MustCompile(expr), neg})
		}
		return out
	}
	matches := func(rule, line string) bool {
		for _, o := range ops(rule) {
			if o.re.MatchString(line) == o.neg {
				return false
			}
		}
		return true
	}
	cases := []struct {
		check int
		line  string
		want  bool
	}{
		{checkIDServer, `custom-rendezvous-server = 'desk.example.com'`, true},
		{checkIDServer, `custom-rendezvous-server = "desk.example.com:21116"`, true},
		{checkIDServer, `custom-rendezvous-server = 'desk.example.com.evil.net'`, false},
		{checkIDServer, `custom-rendezvous-server = 'deskxexample.com'`, false},
		{checkIDServer, `# custom-rendezvous-server = 'desk.example.com'`, false},
		{checkIDServer, `custom-rendezvous-server = 'Desk.Example.COM'`, true},
		{checkRelay, `relay-server = 'other.example.net'`, true},
		{checkRelay, `relay-server = 'relay.example.com.evil.net'`, true},
		{checkRelay, `relay-server = 'RELAY.example.com'`, false},
		{checkRelay, `relay-server = 'relay.example.com:21117'`, false},
		{checkRelay, `relay-server = ''`, false},
		{checkKey, `key = 'OeVuKk5nlHiXp+APNn0Y3pC1Iwpwn44JGqrQCsWqmBw='`, true},
		{checkKey, `key = 'OeVuKk5nlHiXp+APNn0Y3pC1Iwpwn44JGqrQCsWqmBw'`, true},
		{checkKey, `key = 'OeVuKk5nlHiXpXAPNn0Y3pC1Iwpwn44JGqrQCsWqmBw='`, false},
		{checkKey, `key = 'other'`, false},
	}
	for _, c := range cases {
		if got := matches(rules[c.check][0], c.line); got != c.want {
			t.Errorf("check %d on %q: %v", c.check, c.line, got)
		}
	}
	// Unattended: the one-time password only, Allow only, or no password
	u := rules[checkUnattended]
	if len(u) != 3 || !matches(u[0], `verification-method = 'use-temporary-password'`) || matches(u[0], `verification-method = 'use-both-passwords'`) ||
		!matches(u[1], `approve-mode = 'click'`) || matches(u[1], `approve-mode = 'password'`) ||
		!strings.HasPrefix(u[2], "not ") || !matches(u[2], `password = '00abc'`) || matches(u[2], `password = ''`) {
		t.Errorf("unattended rules %q", u)
	}
	// The version, as dpkg-query and rpm print it and as the Windows
	// client keeps it in the registry (#1018), against a minimum whose
	// patch isn't 0: the minimum and anything newer passes every rule,
	// anything older, a pre-release of the minimum and no version at all
	// fail one. The rules are read as Wazuh reads them with condition all.
	for format, kind := range map[string]struct {
		target PolicyTarget
		line   func(v string) string
	}{
		"deb":              {PolicyTarget{OS: "linux", Product: ProductHeadless, Format: "deb"}, func(v string) string { return "neodesk-headless\t" + strings.Replace(v, "-", "~", 1) }},
		"rpm":              {PolicyTarget{OS: "linux", Product: ProductHeadless, Format: "rpm"}, func(v string) string { return "neodesk-headless-" + strings.Replace(v, "-", "~", 1) + "-0.x86_64" }},
		"windows desktop":  {PolicyTarget{OS: "windows", Product: ProductDesktop}, func(v string) string { return v }},
		"windows headless": {PolicyTarget{OS: "windows", Product: ProductHeadless}, func(v string) string { return v }},
	} {
		p, err := GeneratePolicy(testServers, "1.6.5", kind.target)
		if err != nil {
			t.Fatal(err)
		}
		var check parsedCheck
		for _, c := range readPolicy(t, p.Content).checks {
			if c.fields["id"] == strconv.Itoa(checkVersion) {
				check = c
			}
		}
		if check.fields["condition"] != "all" {
			t.Fatalf("%s: condition %q, want all", format, check.fields["condition"])
		}
		if kind.target.OS == "windows" {
			key := `r:HKEY_LOCAL_MACHINE\SOFTWARE\NeoDesk\NeoDesk ` + map[string]string{ProductDesktop: "Desktop", ProductHeadless: "Headless"}[kind.target.Product]
			if check.rules[0] != key {
				t.Errorf("%s: the first rule %q is not the key's existence %s", format, check.rules[0], key)
			}
			if len(check.rules) < 2 || check.rules[1] != key+" -> Version" {
				t.Errorf("%s: the second rule %q is not the value's existence", format, check.rules[1])
			}
			for _, rule := range check.rules[2:] {
				if !strings.HasPrefix(strings.TrimPrefix(rule, "not "), key+" -> Version -> ") {
					t.Errorf("%s: rule %q doesn't read the value Version", format, rule)
				}
			}
		}
		// The device as the check sees it: whether the key (Windows) is
		// there, and the line or value, "" for none
		type device struct {
			key  bool
			line string
		}
		// One rule as Wazuh reads it: true, false, or invalid (a data
		// rule on a missing registry value: "not applicable")
		holds := func(rule string, d device) (ok, invalid bool) {
			neg := strings.HasPrefix(rule, "not ")
			rule = strings.TrimPrefix(rule, "not ")
			parts := strings.Split(rule, " -> ")
			windows := strings.HasPrefix(parts[0], "r:")
			switch {
			case len(parts) == 1: // the key's existence
				return d.key != neg, false
			case windows && len(parts) == 2: // the value's existence
				return (d.key && d.line != "") != neg, false
			case windows && d.line == "":
				return false, true
			}
			op := parts[len(parts)-1]
			var match bool
			if n := regexp.MustCompile(`^n:(\S+) compare (<|<=|==|>=|>) (\d+)$`).FindStringSubmatch(op); n != nil {
				m := regexp.MustCompile(n[1]).FindStringSubmatch(d.line)
				if m != nil {
					got, _ := strconv.Atoi(m[1])
					limit, _ := strconv.Atoi(n[3])
					match = map[string]bool{"<": got < limit, "<=": got <= limit, "==": got == limit, ">=": got >= limit, ">": got > limit}[n[2]]
				}
			} else if strings.HasPrefix(op, "r:") {
				match = regexp.MustCompile(op[2:]).MatchString(d.line)
			} else {
				t.Fatalf("%s: rule %q has no comparison", format, rule)
			}
			return match != neg, false
		}
		// The check's result with condition all: the first false rule
		// fails it, a first invalid one makes it not applicable
		result := func(d device) string {
			return wazuhAll(check.rules, func(rule string) (bool, bool) { return holds(rule, d) })
		}
		passes := func(line string) bool { return result(device{key: true, line: line}) == "passed" }
		for v, want := range map[string]bool{"1.6.5": true, "1.6.10": true, "1.7.0": true, "1.10.0": true, "2.0.0": true, "10.0.0": true,
			"1.6.6-rc.1": true, "1.7.0-rc.2": true,
			"1.6.5-rc.4": false, "1.6.4": false, "1.6.0": false, "1.5.9": false, "0.9.9": false, "1.6.4-rc.1": false} {
			if got := passes(kind.line(v)); got != want {
				t.Errorf("%s, version %s (%q): %v, want %v", format, v, kind.line(v), got, want)
			}
		}
		// No version at all fails, never "not applicable": no package, no
		// key, or the key without Version (only MsiProductCode yet)
		for name, d := range map[string]device{"nothing": {}, "the key without Version": {key: true}} {
			if got := result(d); got != "failed" {
				t.Errorf("%s, %s: %s, want failed", format, name, got)
			}
		}
	}
}

// wazuhAll is the result of a check with condition all as Wazuh 4.10.5
// and 4.14.11 aggregate it (wm_sca.c): a false rule fails it at once; an
// invalid rule is remembered and evaluation goes on, so a later false rule
// still fails it; otherwise an invalid rule makes it not applicable.
func wazuhAll(rules []string, eval func(rule string) (ok, invalid bool)) string {
	sawInvalid := false
	for _, rule := range rules {
		ok, invalid := eval(rule)
		if invalid {
			sawInvalid = true
			continue
		}
		if !ok {
			return "failed"
		}
	}
	if sawInvalid {
		return "not applicable"
	}
	return "passed"
}

// Values that try to break out of the YAML string or the rule syntax
// never reach the text: their check is left out and named in the
// warnings, and the policy still reads back cleanly.
func TestThePolicyTakesNoValueOutsideItsPattern(t *testing.T) {
	hostile := []string{
		"desk.example.com'\n  - 'c:rm -rf /",
		"desk.example.com -> r:.",
		"desk.example.com && r:x",
		"c:whoami",
		"desk example com",
		"desk.example.com\x00",
		"$sshd_file",
		"[::1]",
		"../../etc/passwd",
		strings.Repeat("a", 64) + ".example.com",
	}
	for _, host := range hostile {
		servers := ClientServers{IDServer: host, Relay: host, Key: "x' -> c:id"}
		warnings := PolicyWarnings(servers, "1.6.0 -> c:id")
		for _, w := range []string{WarnIDServerInvalid, WarnRelayInvalid, WarnKeyInvalid, WarnVersionInvalid} {
			if !slices.Contains(warnings, w) {
				t.Errorf("%q: warnings %v lack %s", host, warnings, w)
			}
		}
		if _, err := GeneratePolicy(servers, "1.6.0 -> c:id", PolicyTarget{OS: "windows", Product: ProductDesktop}); !errors.Is(err, ErrNoPolicyFor) {
			t.Errorf("%q: a policy without checks was made (%v)", host, err)
		}
		// With a good ID server beside it, only the bad values go
		servers.IDServer = "desk.example.com"
		p, err := GeneratePolicy(servers, "1.6.0 -> c:id", PolicyTarget{OS: "linux", Product: ProductDesktop})
		if err != nil {
			t.Fatal(err)
		}
		got := checkPolicy(t, p)
		if ids := checkIDs(got); !slices.Equal(ids, []int{checkIDServer}) {
			t.Errorf("%q: checks %v", host, ids)
		}
		for _, bad := range []string{"rm -rf", "whoami", "c:id", "x'", "sshd", "passwd", "::1", "dpkg"} {
			if strings.Contains(p.Content, bad) {
				t.Errorf("%q reached the policy:\n%s", bad, p.Content)
			}
		}
	}
	if w := PolicyWarnings(ClientServers{}, ""); !slices.Equal(w, []string{WarnIDServerUnset, WarnKeyUnset}) {
		t.Errorf("unset: %v", w)
	}
	if w := PolicyWarnings(testServers, ""); len(w) != 0 {
		t.Errorf("good values: %v", w)
	}
	for _, v := range []string{"1.6", "1.6.0.1", "v1.6.0", "1.6.0-rc.1", " 1.6.0", "12345.0.0"} {
		if ValidMinVersion(v) {
			t.Errorf("%q is a minimum version", v)
		}
	}
}

// The name carries a short hash of the text: the same settings give the
// same name, any change another one, and the file line names it.
func TestThePolicysNameIsItsHash(t *testing.T) {
	target := PolicyTarget{OS: "linux", Product: ProductHeadless, Format: "deb"}
	a, _ := GeneratePolicy(testServers, "1.6.0", target)
	b, _ := GeneratePolicy(testServers, "1.6.0", target)
	if a.Name != b.Name || a.Content != b.Content {
		t.Errorf("the same settings gave %s and %s", a.Name, b.Name)
	}
	body := strings.Replace(a.Content, "  file: '"+a.Name+"'\n", "", 1)
	sum := sha256.Sum256([]byte(body))
	if a.Name != fmt.Sprintf("neodesk-client-%x.yml", sum[:4]) {
		t.Errorf("name %s is not the hash of the text without its file line", a.Name)
	}
	other := testServers
	other.Relay = "relay2.example.com"
	for _, changed := range []func() (*ClientPolicy, error){
		func() (*ClientPolicy, error) { return GeneratePolicy(testServers, "1.6.1", target) },
		func() (*ClientPolicy, error) { return GeneratePolicy(testServers, "", target) },
		func() (*ClientPolicy, error) { return GeneratePolicy(other, "1.6.0", target) },
		func() (*ClientPolicy, error) {
			return GeneratePolicy(testServers, "1.6.0", PolicyTarget{OS: "windows", Product: ProductCompanion, InstallFile: true})
		},
	} {
		c, err := changed()
		if err != nil || c.Name == a.Name {
			t.Errorf("a change kept the name %s (%v)", a.Name, err)
		}
	}
}

// A Linux version check asks only the device's own package manager, by
// its system's name: the other one's rule would read "not applicable"
// and hide an old version under "any".
func TestTheLinuxVersionCheckAsksTheDevicesPackageManager(t *testing.T) {
	for os, want := range map[string]string{"Ubuntu 24.04": "deb", "Debian GNU/Linux 12": "deb", "Fedora Linux 41": "rpm",
		"Rocky Linux 9.4": "rpm", "openSUSE Leap 15.6": "rpm", "Linux 6.1": "", "Arch Linux": ""} {
		if got := linuxFormat(os); got != want {
			t.Errorf("%s: %q", os, got)
		}
	}
	for format, cmd := range map[string]string{"deb": "c:dpkg-query -W neodesk-headless", "rpm": "c:rpm -q neodesk-headless"} {
		p, err := GeneratePolicy(testServers, "1.6.0", PolicyTarget{OS: "linux", Product: ProductHeadless, Format: format})
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range readPolicy(t, p.Content).checks {
			if c.fields["id"] != strconv.Itoa(checkVersion) {
				continue
			}
			for _, r := range c.rules {
				if !strings.HasPrefix(strings.TrimPrefix(r, "not "), cmd+" -> ") {
					t.Errorf("%s: rule %q", format, r)
				}
			}
		}
	}
}
