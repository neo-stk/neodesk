package wazuh

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/logging"
	"github.com/neo-stk/neodesk/neodesk-server/policy/unattended"
)

// The configuration-check (SCA) policy for the NeoDesk client (plan part
// E; W83, W90; docs/wazuh-agent-job.md, "The policy file"). NeoDesk
// generates it from its own settings, written here from scratch, and the
// agent job places it next to the agent's ossec.conf, where Wazuh's agent
// runs it like any of its policies: its results show in the device's
// configuration checks and its score.
//
// One text per connection and device kind: the OS (Windows, Linux), the
// product (NeoDesk Desktop, the Companion, NeoDesk Headless) and the
// device's access policy (none, unattended access on, off). The file name
// carries a short hash of the text, so a changed policy is a changed
// name, which the device's report shows the rollout.
//
// What it checks, with where the client keeps each value (read in
// neo-stk/neodesk-client and hbb_common on 2026-12-08):
//
//   - The ID server and the key are this installation's. NeoDesk Desktop
//     keeps them in its options file <app>2.toml ([options]
//     custom-rendezvous-server, key; hbb_common config.rs Config2 and the
//     option names in keys). The Companion and NeoDesk Headless take them
//     from their install-time file (server=, key=; onboard/companion.rs
//     apply_to, which makes them fixed options): Windows Headless
//     %ProgramData%\NeoDesk Headless\neodesk-install.txt
//     (headless/windows.rs), Linux Headless /etc/neodesk/neodesk-install.txt
//     (headless.rs INSTALL_FILE), the Companion neodesk-install.txt in its
//     program folder (platform/windows.rs companion_install_file_text; the
//     MSI's default folder, which INSTALLFOLDER can move). Only the MSI
//     with SERVER= writes that file and makes the installed Companion
//     (companion=Y, the identity's "companion"): a Companion without it,
//     built by the console's generator, keeps its server in the signed
//     config, which no check can read, and gets no policy (W93).
//   - No relay of someone else's: the options file names no relay-server
//     but this installation's (an empty one means the ID server's host).
//   - Unattended access as the server decides it for the device
//     (policy/unattended Evaluate: the organization's connection mode,
//     then the device's access policy), for NeoDesk Desktop only: when
//     that is off, nobody gets in by the permanent password without the
//     person's Allow (verification-method use-temporary-password, or
//     approve-mode click, or no permanent password in <app>.toml). When
//     it is on, or neither a mode nor an access policy says anything,
//     there is no check. Desktop itself applies the server's decision
//     only to callers the server vouches for; its permanent password
//     follows its own options, which is what the check looks at. The Companion has no
//     password login (its unattended access is NeoDesk's own rule, held
//     in memory), and Headless has nobody to ask.
//   - The client's version is not below the connection's minimum, only
//     when one is set. On Windows, NeoDesk Desktop and Headless keep it in
//     HKLM\SOFTWARE\NeoDesk\<app name>, value Version, for the exe
//     installer, the MSI and an update alike (#1018); clients from before
//     that have no such value and fail the check. The Companion's version
//     counts on its own (1.0 and up), so it gets no version check. On
//     Linux the package's version as the device's own package
//     manager prints it (dpkg-query or rpm, by the system's name; packages
//     neodesk and neodesk-headless): the only commands in the policy, with
//     no text of the device or the job in them. A Linux system whose name
//     doesn't say its package format gets no version check, and Headless
//     from the tar.gz has no package and fails it. A pre-release of the
//     minimum itself is older than it (1.6.0-rc.4, 1.6.0~rc.4 in a package,
//     fails a minimum of 1.6.0); one of a later version passes.
//
// A check that can't apply to a kind of install is left out of that
// kind's text, never shown as "not applicable" or failed (W93).
//
// The config folders: Windows services keep their config in
// %ProgramData%\<app name>\config (hbb_common config/service_dir.rs);
// Linux keeps the root service's in /root/.config/neodeskdesktop
// (res/DEBIAN/postrm lists the folders). macOS gets no policy until the
// job runs there (#885).
//
// Values from NeoDesk's settings are checked against a strict pattern
// before they go into the text: a host name or IPv4 address, a key of 32
// bytes in base64, a version X.Y.Z. A value that doesn't fit leaves its
// check out and is named in Warnings; nothing else of it reaches the text.

// SCA policy constants.
const (
	// SCAPolicyID is the policy's id in Wazuh.
	SCAPolicyID = "neodesk_client"
	// SCACheckFirst and SCACheckLast are the range of NeoDesk's own check
	// ids (Wazuh asks custom policies to stay above 100000).
	SCACheckFirst = 950000
	SCACheckLast  = 950099
	// MaxSCAPolicy is the largest text the client takes (256 KiB).
	MaxSCAPolicy = 256 << 10
)

// The checks' ids.
const (
	checkIDServer   = 950001
	checkRelay      = 950002
	checkKey        = 950003
	checkUnattended = 950004
	checkVersion    = 950005
)

// The products a policy is made for (the client's product SKU).
const (
	ProductDesktop   = "neodesk-desktop"
	ProductCompanion = "neodesk-companion"
	ProductHeadless  = "neodesk-headless"
)

// ClientServers are this installation's servers as clients are given
// them: the ID server's and the relay's host (a port is dropped) and the
// public key. Empty: not known.
type ClientServers struct {
	IDServer string
	Relay    string
	Key      string
}

// PolicyTarget is the kind of device a policy is for.
type PolicyTarget struct {
	// OS is "windows" or "linux"
	OS string
	// Product is ProductDesktop, ProductCompanion or ProductHeadless
	Product string
	// Unattended is the device's access policy: nil for none, else
	// whether it allows unattended access
	Unattended *bool
	// Format is a Linux device's package format, "deb" or "rpm" (from
	// its system's name, linuxFormat); "" leaves the version check out
	// there: a rule for the other package manager would read "not
	// applicable" and hide an old version
	Format string
	// InstallFile: a Companion that has its install-time file, which the
	// MSI writes with SERVER= and which makes it the installed Companion
	// (companion=Y, the identity's "companion"). One built by the
	// console's generator has none: its server is in the signed config,
	// which no check can read, so it gets no policy
	InstallFile bool
}

// linuxFormat is the package format of a Linux system by its name, ""
// when the name doesn't say.
func linuxFormat(osText string) string {
	l := strings.ToLower(osText)
	for _, deb := range []string{"ubuntu", "debian", "mint", "raspbian", "pop!_os", "kali", "elementary", "zorin"} {
		if strings.Contains(l, deb) {
			return "deb"
		}
	}
	for _, rpm := range []string{"fedora", "centos", "red hat", "rhel", "rocky", "alma", "suse", "oracle linux", "amazon linux"} {
		if strings.Contains(l, rpm) {
			return "rpm"
		}
	}
	return ""
}

// ClientPolicy is a generated policy as the job carries it.
type ClientPolicy struct {
	Name    string `json:"name"`
	SHA256  string `json:"sha256"`
	Content string `json:"content"`
}

// Warnings of a policy's values: the check is left out.
const (
	WarnIDServerUnset   = "id_server_unset"
	WarnIDServerInvalid = "id_server_invalid"
	WarnRelayInvalid    = "relay_invalid"
	WarnKeyUnset        = "key_unset"
	WarnKeyInvalid      = "key_invalid"
	WarnVersionInvalid  = "min_version_invalid"
)

// ErrNoPolicyFor is a device kind NeoDesk makes no policy for.
var ErrNoPolicyFor = errors.New("wazuh: NeoDesk makes no configuration-check policy for this system or product")

// productFiles are where a product keeps what the policy checks.
type productFiles struct {
	// options is the options file (TOML, [options]); secrets the main
	// config file with the permanent password
	options, secrets string
	// install is the install-time file that fixes the ID server and the
	// key, "" when the options file holds them
	install string
	// versionKey is the registry key with the installed version in its
	// value Version (Windows), packages the package names (Linux);
	// neither: no version check
	versionKey string
	packages   []string
	// unattended: the password options decide unattended access
	unattended bool
	label      string
}

// winVersionKey is where the Windows client keeps its installed version
// (the client's install_commands.rs version_subkey).
func winVersionKey(app string) string { return `HKEY_LOCAL_MACHINE\SOFTWARE\NeoDesk\` + app }

func filesFor(t PolicyTarget) (productFiles, error) {
	winConfig := func(app string) (string, string) {
		dir := `C:\ProgramData\` + app + `\config\`
		return dir + app + "2.toml", dir + app + ".toml"
	}
	const linuxDir = "/root/.config/neodeskdesktop/"
	switch t.OS + "/" + t.Product {
	case "windows/" + ProductDesktop:
		o, s := winConfig("NeoDesk Desktop")
		return productFiles{options: o, secrets: s, versionKey: winVersionKey("NeoDesk Desktop"), unattended: true, label: "NeoDesk Desktop"}, nil
	case "windows/" + ProductCompanion:
		// Only the MSI's Companion has the install-time file. Its version
		// counts on its own, so no version check
		if !t.InstallFile {
			return productFiles{}, ErrNoPolicyFor
		}
		o, s := winConfig("NeoDesk Companion")
		return productFiles{options: o, secrets: s, install: `C:\Program Files\NeoDesk Companion\neodesk-install.txt`, label: "NeoDesk Companion"}, nil
	case "windows/" + ProductHeadless:
		o, s := winConfig("NeoDesk Headless")
		return productFiles{options: o, secrets: s, install: `C:\ProgramData\NeoDesk Headless\neodesk-install.txt`,
			versionKey: winVersionKey("NeoDesk Headless"), label: "NeoDesk Headless"}, nil
	case "linux/" + ProductDesktop:
		return productFiles{options: linuxDir + "NeoDesk Desktop2.toml", secrets: linuxDir + "NeoDesk Desktop.toml",
			packages: []string{"neodesk"}, unattended: true, label: "NeoDesk Desktop"}, nil
	case "linux/" + ProductHeadless:
		return productFiles{options: linuxDir + "NeoDesk Desktop2.toml", secrets: linuxDir + "NeoDesk Desktop.toml",
			install: "/etc/neodesk/neodesk-install.txt", packages: []string{"neodesk-headless"}, label: "NeoDesk Headless"}, nil
	}
	return productFiles{}, ErrNoPolicyFor
}

// policyHost is a host name (letters, digits, hyphens, dots) or an IPv4
// address, at most 253 characters: what goes into the policy.
var policyHost = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)

// policyKey is a key of 32 bytes in base64, with or without its "=".
var policyKey = regexp.MustCompile(`^[A-Za-z0-9+/]{43}=?$`)

// policyVersion is a minimum version.
var policyVersion = regexp.MustCompile(`^(\d{1,4})\.(\d{1,4})\.(\d{1,4})$`)

// ValidMinVersion reports whether v is a minimum version a connection
// may hold: empty, or X.Y.Z.
func ValidMinVersion(v string) bool { return v == "" || policyVersion.MatchString(v) }

// policyHostOf is a server's host without its port, "" when it is no host
// the policy takes.
func policyHostOf(server string) string {
	h := strings.TrimSpace(server)
	if i := strings.LastIndex(h, ":"); i > 0 && !strings.Contains(h[:i], ":") {
		if _, err := strconv.Atoi(h[i+1:]); err == nil {
			h = h[:i]
		}
	}
	h = strings.TrimSuffix(h, ".")
	if len(h) > 253 || !policyHost.MatchString(h) {
		return ""
	}
	if a, err := netip.ParseAddr(h); err == nil && !a.Is4() {
		return ""
	}
	return strings.ToLower(h)
}

// PolicyWarnings are the warnings of a connection's policy values.
func PolicyWarnings(servers ClientServers, minVersion string) []string {
	out := []string{}
	switch {
	case strings.TrimSpace(servers.IDServer) == "":
		out = append(out, WarnIDServerUnset)
	case policyHostOf(servers.IDServer) == "":
		out = append(out, WarnIDServerInvalid)
	}
	if strings.TrimSpace(servers.Relay) != "" && policyHostOf(servers.Relay) == "" {
		out = append(out, WarnRelayInvalid)
	}
	switch k := strings.TrimSpace(servers.Key); {
	case k == "":
		out = append(out, WarnKeyUnset)
	case !policyKey.MatchString(k):
		out = append(out, WarnKeyInvalid)
	}
	if !ValidMinVersion(strings.TrimSpace(minVersion)) {
		out = append(out, WarnVersionInvalid)
	}
	return out
}

// yamlQuote is a YAML single-quoted scalar: only ' needs doubling.
func yamlQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// q is a regular expression (PCRE2) matching s literally. The values
// that reach it passed the patterns above, so it only escapes . and +.
func q(s string) string { return regexp.QuoteMeta(s) }

// quoteChars are TOML's two string quotes, written as escapes so the rule
// holds no quote character.
const quoteChars = `[\x22\x27]`

type policyCheck struct {
	id                                         int
	title, description, rationale, remediation string
	condition                                  string
	rules                                      []string
}

// GeneratePolicy writes the policy for a device kind from this
// installation's servers and the connection's minimum version (""
// leaves the version check out). A value that fails its pattern leaves
// its check out.
func GeneratePolicy(servers ClientServers, minVersion string, t PolicyTarget) (*ClientPolicy, error) {
	f, err := filesFor(t)
	if err != nil {
		return nil, err
	}
	var checks []policyCheck
	opt := func(name, value string) string {
		return `r:^\s*` + q(name) + `\s*=\s*` + quoteChars + value + quoteChars + `\s*$`
	}
	install := func(name, value string) string { return `r:^\s*` + q(name) + `\s*=\s*` + value + `\s*$` }
	if host := policyHostOf(servers.IDServer); host != "" {
		value := `(?i:` + q(host) + `)(:\d{1,5})?`
		rule := "f:" + f.options + " -> " + opt("custom-rendezvous-server", value)
		where := "the options file " + f.options
		if f.install != "" {
			rule = "f:" + f.install + " -> " + install("server", value)
			where = "the install-time file " + f.install
		}
		checks = append(checks, policyCheck{id: checkIDServer, title: f.label + " uses this installation's ID server",
			description: "The ID server in " + where + " is " + host + ".",
			rationale:   "A client on another ID server takes sessions this installation doesn't see or control.",
			remediation: "Join the device to this installation again, or set its ID server to " + host + ".",
			condition:   "all", rules: []string{rule}})
	}
	if host := policyHostOf(servers.Relay); host != "" || strings.TrimSpace(servers.Relay) == "" {
		if host == "" {
			host = policyHostOf(servers.IDServer)
		}
		if host != "" {
			checks = append(checks, policyCheck{id: checkRelay, title: f.label + " uses no relay of someone else's",
				description: "The options file " + f.options + " names no relay server but " + host + " (none means the ID server's host).",
				rationale:   "A relay of someone else's carries the session's traffic.",
				remediation: "Clear the relay server in the client's network settings, or set it to " + host + ".",
				condition:   "none",
				rules: []string{"f:" + f.options + " -> " + `r:^\s*relay-server\s*=\s*` + quoteChars + `[^\x22\x27\s]` + " && " +
					`!r:^\s*relay-server\s*=\s*` + quoteChars + `(?i:` + q(host) + `)(:\d{1,5})?` + quoteChars + `\s*$`}})
		}
	}
	if k := strings.TrimSpace(servers.Key); policyKey.MatchString(k) {
		value := q(strings.TrimSuffix(k, "=")) + `=?`
		rule := "f:" + f.options + " -> " + opt("key", value)
		where := "the options file " + f.options
		if f.install != "" {
			rule = "f:" + f.install + " -> " + install("key", value)
			where = "the install-time file " + f.install
		}
		checks = append(checks, policyCheck{id: checkKey, title: f.label + " checks this installation's key",
			description: "The key in " + where + " is this installation's public key.",
			rationale:   "Without the server's key the client can't tell this installation's servers from someone else's.",
			remediation: "Join the device to this installation again.",
			condition:   "all", rules: []string{rule}})
	}
	if f.unattended && t.Unattended != nil && !*t.Unattended {
		checks = append(checks, policyCheck{id: checkUnattended, title: f.label + " lets nobody in by its permanent password",
			description: "The device's access policy in NeoDesk switches unattended access off: the client asks for the one-time password only, or lets sessions in by Allow only, or has no permanent password.",
			rationale:   "A permanent password lets a session in without anyone at the device.",
			remediation: "In the client's security settings, use the one-time password only, or remove the permanent password.",
			condition:   "any",
			rules: []string{"f:" + f.options + " -> " + opt("verification-method", "use-temporary-password"),
				"f:" + f.options + " -> " + opt("approve-mode", "click"),
				"not f:" + f.secrets + " -> " + `r:^\s*password\s*=\s*` + quoteChars + `[^\x22\x27]`}})
	}
	if t.OS == "linux" && t.Format != "deb" && t.Format != "rpm" {
		f.packages = nil
	}
	if m := policyVersion.FindStringSubmatch(strings.TrimSpace(minVersion)); m != nil && (f.versionKey != "" || len(f.packages) > 0) {
		major, minor, patch := trimZeros(m[1]), trimZeros(m[2]), trimZeros(m[3])
		// One source of the version: its existence first, so a device
		// without it fails the check (Wazuh reads a missing key or package
		// in a comparison as "not applicable"), then nothing older than the
		// minimum, and no pre-release of the minimum itself (1.6.0-rc.4
		// before 1.6.0; 1.6.1-rc.1 is newer than 1.6.0). The registry keeps
		// the app's version ("1.6.1-rc.2"), deb and rpm put "~" before the
		// pre-release ("1.6.1~rc.2", client build.py package_version).
		var exists, src, head, pre string
		if f.versionKey != "" {
			exists, src, head, pre = "r:"+f.versionKey, "r:"+f.versionKey+" -> Version -> ", "^", "-"
		} else {
			// The package manager's own line: "<name>\t<version>" from
			// dpkg-query, "<name>-<version>-<release>.<arch>" from rpm
			p := f.packages[0]
			cmd, sep := "c:dpkg-query -W "+p, `\s+`
			if t.Format == "rpm" {
				cmd, sep = "c:rpm -q "+p, `-`
			}
			exists, src, head, pre = cmd+` -> r:^`+q(p)+sep+`\d+\.\d+\.\d+`, cmd+" -> ", `^`+q(p)+sep, "~"
		}
		rules := []string{exists}
		if f.versionKey != "" {
			// The value's existence on its own: a key without it (the MSI
			// writes the key before the service writes Version) then
			// fails; a data rule on a missing value is "not applicable"
			rules = append(rules, "r:"+f.versionKey+" -> Version", src+`r:^\d+\.\d+\.\d+`)
		}
		rules = append(rules,
			"not "+src+`n:`+head+`(\d+)\. compare < `+major,
			"not "+src+`n:`+head+major+`\.(\d+)\. compare < `+minor,
			"not "+src+`n:`+head+major+`\.`+minor+`\.(\d+) compare < `+patch,
			"not "+src+`r:`+head+major+`\.`+minor+`\.`+patch+pre)
		v := major + "." + minor + "." + patch
		checks = append(checks, policyCheck{id: checkVersion, title: f.label + " is version " + v + " or newer",
			description: "The installed client is not older than the minimum version set on the Wazuh connection in NeoDesk.",
			rationale:   "Older clients lack fixes the installation asks for.",
			remediation: "Update the client to version " + v + " or newer.",
			condition:   "all", rules: rules})
	}
	if len(checks) == 0 {
		return nil, ErrNoPolicyFor
	}
	requirements := []string{"f:" + f.options}
	if f.install != "" {
		requirements = append(requirements, "f:"+f.install)
	}
	body := policyText("", f.label, requirements, checks)
	sum := sha256.Sum256([]byte(body))
	name := "neodesk-client-" + hex.EncodeToString(sum[:4]) + ".yml"
	content := policyText(name, f.label, requirements, checks)
	full := sha256.Sum256([]byte(content))
	return &ClientPolicy{Name: name, SHA256: hex.EncodeToString(full[:]), Content: content}, nil
}

func trimZeros(n string) string {
	v, _ := strconv.Atoi(n)
	return strconv.Itoa(v)
}

// policyText is the policy's YAML. name "" leaves the file line out: the
// text the name's hash is taken of.
func policyText(name, label string, requirements []string, checks []policyCheck) string {
	var b strings.Builder
	line := func(indent int, key, value string) {
		fmt.Fprintf(&b, "%s%s: %s\n", strings.Repeat(" ", indent), key, value)
	}
	b.WriteString("# Generated by NeoDesk for this installation. Changes are replaced.\n")
	b.WriteString("policy:\n")
	line(2, "id", yamlQuote(SCAPolicyID))
	if name != "" {
		line(2, "file", yamlQuote(name))
	}
	line(2, "name", yamlQuote("NeoDesk client settings ("+label+")"))
	line(2, "description", yamlQuote("Checks that "+label+" on this device uses this installation's servers and follows its settings."))
	line(2, "regex_type", yamlQuote("pcre2"))
	b.WriteString("requirements:\n")
	line(2, "title", yamlQuote(label+" is installed"))
	line(2, "description", yamlQuote("The policy runs where the client's files are."))
	line(2, "condition", "any")
	b.WriteString("  rules:\n")
	for _, r := range requirements {
		b.WriteString("    - " + yamlQuote(r) + "\n")
	}
	b.WriteString("checks:\n")
	for _, c := range checks {
		fmt.Fprintf(&b, "  - id: %d\n", c.id)
		line(4, "title", yamlQuote(c.title))
		line(4, "description", yamlQuote(c.description))
		line(4, "rationale", yamlQuote(c.rationale))
		line(4, "remediation", yamlQuote(c.remediation))
		line(4, "condition", c.condition)
		b.WriteString("    rules:\n")
		for _, r := range c.rules {
			b.WriteString("      - " + yamlQuote(r) + "\n")
		}
	}
	return b.String()
}

// clientServers are this installation's servers, empty when not known.
func (s *Service) clientServers(ctx context.Context) ClientServers {
	if s.o.ClientServers == nil {
		return ClientServers{}
	}
	return s.o.ClientServers(ctx)
}

// viewServers are clientServers for a connection's view, read once a
// minute at most: the key may come from the Go server, and a view must
// not ask it on every read. Jobs and rollout runs read them fresh.
func (s *Service) viewServers(ctx context.Context) ClientServers {
	if s.o.ClientServers == nil {
		return ClientServers{}
	}
	now := s.o.Now()
	s.servers.mu.Lock()
	defer s.servers.mu.Unlock()
	if !s.servers.at.IsZero() && now.Sub(s.servers.at) < time.Minute && !now.Before(s.servers.at) {
		return s.servers.v
	}
	s.servers.v, s.servers.at = s.o.ClientServers(ctx), now
	return s.servers.v
}

// serversCache keeps the last read of this installation's servers.
type serversCache struct {
	mu sync.Mutex
	at time.Time
	v  ClientServers
}

// serversKnown reports whether the values the policy names can be read
// now: a moment without the ID server or the key judges no device by
// its policy, so a value that comes back changes no name (W93). A value
// that is there and fails its pattern counts as known.
func serversKnown(servers ClientServers) bool {
	return strings.TrimSpace(servers.IDServer) != "" && strings.TrimSpace(servers.Key) != ""
}

// productOf is the policy's product for a client's product SKU, "" for
// one it has none for. The Companion's earlier SKU was neodesk-support
// (api/fleet_targets.go isCompanionSKU).
func productOf(sku string) string {
	switch sku {
	case ProductDesktop, ProductHeadless:
		return sku
	case ProductCompanion, "neodesk-support":
		return ProductCompanion
	}
	return ""
}

// unattendedOf is whether the server lets callers in unattended on the
// device, as policy/unattended.Evaluate decides it: the organization's
// connection mode first (ask_always: off; unattended: on), then the
// device's access policy row. nil when neither says anything (no mode,
// no row): the policy then has no unattended check. An organization
// policy that can't be read is off, as the server refuses then.
// Of a device's several organizations the strictest answer counts, as in
// its heartbeat.
func unattendedOf(modes []orgModeOf, row *bool) *bool {
	off, on := false, true
	answers := make([]string, 0, len(modes))
	for _, m := range modes {
		answers = append(answers, unattended.DeviceAccess(m.mode, m.known, row))
	}
	switch unattended.Strictest(answers) {
	case unattended.AccessOn:
		return &on
	case unattended.AccessOff:
		return &off
	}
	return nil
}

// orgModeOf is what orgMode answers.
type orgModeOf struct {
	mode  string
	known bool
}

// orgModes are the connection modes of a device's organizations, one ""
// for a device in none.
func (s *Service) orgModes(ctx context.Context, orgIDs []string) []orgModeOf {
	if len(orgIDs) == 0 {
		return []orgModeOf{{known: true}}
	}
	out := make([]orgModeOf, 0, len(orgIDs))
	for _, id := range orgIDs {
		mode, known := s.orgMode(ctx, id)
		out = append(out, orgModeOf{mode, known})
	}
	return out
}

// orgMode is an organization's connection mode as the unattended rule
// reads it; known is false when its policy can't be read. "" (known) for
// a device without an organization or a server without the table.
func (s *Service) orgMode(ctx context.Context, orgID string) (mode string, known bool) {
	if orgID == "" {
		return "", true
	}
	var raw string
	err := s.o.DB.QueryRow(ctx, `SELECT value FROM org_settings WHERE org_id = ? AND key = 'policy_connection'`, orgID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || (err != nil && noTable(err)) || (err == nil && raw == "") {
		return "", true
	}
	if err != nil {
		return "", false
	}
	var parsed any
	if json.Unmarshal([]byte(raw), &parsed) != nil {
		return "", false
	}
	mode, _, err = unattended.OrgInputs(map[string]any{"connection": parsed})
	return mode, err == nil
}

// noTable reports a database without the table (a console without the
// API server's tables, as in some tests).
func noTable(err error) bool {
	return strings.Contains(err.Error(), "no such table") || strings.Contains(err.Error(), "does not exist")
}

// accessSavedSQL is the condition for an access policy row an
// administrator saved, on SQLite and PostgreSQL alike (their save stamps
// updated_at, as db.AccessPolicy.SavedByAdmin reads it).
const accessSavedSQL = `COALESCE(CAST(updated_at AS TEXT), '') <> ''`

// accessRow is the device's access policy row's unattended_enabled, nil
// without a row an administrator saved (or without the table): the row
// the device's own password report makes is no rule (#1017).
func (s *Service) accessRow(ctx context.Context, deviceID string) *bool {
	var on bool
	if err := s.o.DB.QueryRow(ctx, `SELECT unattended_enabled FROM access_policies WHERE peer_id = ? AND `+accessSavedSQL, deviceID).Scan(&on); err != nil {
		return nil
	}
	return &on
}

// devicePolicy is the policy the connection's jobs carry for a device:
// nil when the connection's switch is off, the device's system or
// product has none, or nothing of this installation fits a check. A
// single device's job carries the policy as it is at that moment.
func (s *Service) devicePolicy(ctx context.Context, c *Connection, deviceID string, orgIDs []string, osText string) *ClientPolicy {
	if !c.SCAPolicy {
		return nil
	}
	f := s.deviceFacts(deviceID)
	t := PolicyTarget{OS: osFamily(osText), Product: productOf(f.Product), Unattended: unattendedOf(s.orgModes(ctx, orgIDs), s.accessRow(ctx, deviceID)),
		Format: linuxFormat(osText), InstallFile: f.Companion}
	p, err := GeneratePolicy(s.clientServers(ctx), c.ClientMinVersion, t)
	if err != nil {
		return nil
	}
	s.notePolicyFile(ctx, p)
	return p
}

// deviceFacts are the fleet's facts of the device (its product and
// whether it is the installed Companion); empty when they can't be read.
func (s *Service) deviceFacts(deviceID string) FleetFacts {
	if s.fleet == nil {
		return FleetFacts{}
	}
	facts, err := s.fleet.Facts([]string{deviceID})
	if err != nil {
		return FleetFacts{}
	}
	return facts[deviceID]
}

// policyWarnings are the connection's policy warnings while its switch is
// on; none while it is off.
func (s *Service) policyWarnings(ctx context.Context, c *Connection) []string {
	if !c.SCAPolicy {
		return []string{}
	}
	return PolicyWarnings(s.viewServers(ctx), c.ClientMinVersion)
}

// HandPolicy is the policy for an agent NeoDesk doesn't manage, for the
// system os and the product: without an access policy, so without the
// unattended-access check. ErrNoPolicyFor for a kind NeoDesk makes none
// for, or when nothing of this installation fits a check.
func (s *Service) HandPolicy(ctx context.Context, c *Connection, os, product, format string) (*ClientPolicy, error) {
	// A hand install of the Companion is the MSI's, with its install-time
	// file: the only kind the policy has checks for
	return GeneratePolicy(s.clientServers(ctx), c.ClientMinVersion, PolicyTarget{OS: os, Product: product, Format: format,
		InstallFile: product == ProductCompanion})
}

// ReasonPolicy is why a device gets a job while its agent is fine: the
// policy file it reports is not the one it should have.
const ReasonPolicy = "policy"

// policyDiffers reports whether the device's report names another policy
// than it should have. The report must say (a client that doesn't name
// its policy is never judged by it), come from an agent NeoDesk manages,
// and be newer than the device's last job, which may have placed the
// right one already.
func policyDiffers(f rolloutFacts) bool {
	r := f.Report
	if !f.PolicyKnown || r == nil || r.Policy == nil || !r.Managed || *r.Policy == f.WantPolicy {
		return false
	}
	return f.Job == nil || f.ReportMS > f.Job.UpdatedMS
}

// policyNames are the names of the policies the devices should have,
// by device: none while the connection's switch is off. One policy is
// generated per kind of device. known is false when the switch is on but
// this installation's ID server or key, or the devices' access policies,
// can't be read now: then no device is judged by its policy this run (W93).
func (s *Service) policyNames(ctx context.Context, c *Connection, ids []string, orgs map[string][]string, osTexts []string, fleet map[string]FleetFacts) (map[string]string, bool) {
	out := map[string]string{}
	if !c.SCAPolicy || len(ids) == 0 {
		return out, true
	}
	servers := s.clientServers(ctx)
	if !serversKnown(servers) {
		return out, false
	}
	access := map[string]bool{}
	err := inSets(ids, func(marks string, args []any) error {
		rows, err := s.o.DB.Query(ctx, `SELECT peer_id, unattended_enabled FROM access_policies WHERE `+accessSavedSQL+` AND peer_id IN (`+marks+`)`, args...)
		if err != nil {
			if noTable(err) {
				return nil // a server without the table has no access policies
			}
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var on sql.NullBool
			if err := rows.Scan(&id, &on); err != nil {
				return err
			}
			if on.Valid {
				access[id] = on.Bool
			}
		}
		return rows.Err()
	})
	if err != nil {
		logging.Logf("Wazuh", "%s: the devices' access policies could not be read, this run leaves the policies as they are: %v", Label(c), err)
		return out, false
	}
	modes := map[string][]orgModeOf{}
	names := map[string]string{}
	for i, id := range ids {
		orgKey := strings.Join(orgs[id], "\x00")
		m, ok := modes[orgKey]
		if !ok {
			m = s.orgModes(ctx, orgs[id])
			modes[orgKey] = m
		}
		var row *bool
		if on, ok := access[id]; ok {
			row = &on
		}
		t := PolicyTarget{OS: osFamily(osTexts[i]), Product: productOf(fleet[id].Product), Format: linuxFormat(osTexts[i]),
			Unattended: unattendedOf(m, row), InstallFile: fleet[id].Companion}
		key := fmt.Sprintf("%s|%s|%s|%v|%v", t.OS, t.Product, t.Format, t.InstallFile, t.Unattended != nil)
		if t.Unattended != nil {
			key += fmt.Sprint(*t.Unattended)
		}
		name, ok := names[key]
		if !ok {
			if p, err := GeneratePolicy(servers, c.ClientMinVersion, t); err == nil {
				name = p.Name
			}
			names[key] = name
		}
		out[id] = name
	}
	return out, true
}
