package serverinfo

import (
	"encoding/base64"
	"encoding/json"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// The recorded Node answers that the Go console gives otherwise on
// purpose: Node's answer was a bug that is fixed here. Each list names
// its row of BUGS.md.

// shortKeyMasks are the masked API keys of the recorded key files of 16
// characters or fewer, by the name of the case (SI4). Node showed a key
// of 8 characters or fewer whole and the first and last 4 characters of
// any longer key; Go shows at most a quarter of a short key at each end.
var shortKeyMasks = map[string]string{
	"placeholder":   "YOU****KEY",
	"short":         "ab****34",
	"nine":          "ab****45",
	"spaces inside": "abc****jkl",
	"non ascii":     "äöü****efg",
	"invalid utf8":  "ab****h�",
	"nul":           "ab****ij",
}

// shortKeyCutMasks are the masked keys of the recorded keys that Node cut
// through a character, by the key (SI4). All of them have 16 characters
// or fewer, so a quarter at each end cuts through none of them.
var shortKeyCutMasks = map[string]string{
	"abc😀defghijk":  "abc****ijk",
	"abcdefghi😀jkl": "abc****jkl",
	"😀😀😀😀😀":         "😀****😀",
}

// Node's relay answers that UM4 fixes, and the parts of them.
var (
	// a URL taken for a bare IPv6 address: "[https://h:8443/x]:21117"
	nodeRelayOfURL = regexp.MustCompile(`^\[([hH][tT][tT][pP][sS]?://.*)\]:(.*)$`)
	// a port that is not valid kept, and a second one added: "r:0:21117"
	nodeRelayTwoPorts = regexp.MustCompile(`^([^:/\t\n\v\f\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]+):([0-9]+):(.*)$`)
	// the same for a bracketed IPv6 address: "[[fe80::1]:123456]:21117"
	nodeRelayIPv6TwoPorts = regexp.MustCompile(`^\[\[([0-9a-fA-F:]+)\]:([0-9]+)\]:(.*)$`)
	// a host name or bracketed IPv6 address with a port
	hostWithPort = regexp.MustCompile(`^([^:/\t\n\v\f\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]+|\[[0-9a-fA-F:]+\]):([0-9]+)$`)
)

// relayUM4 is the relay of a recorded Node answer as the fixed rule gives
// it (UM4). Node read a URL with a port as a bare IPv6 address and kept a
// port that is not valid, adding a second one. The fixed rule cuts a
// URL's scheme and path and drops a port that is not valid first, and is
// Node's rule (nodeRelayEndpoint) otherwise.
func relayUM4(node string) string {
	if m := nodeRelayOfURL.FindStringSubmatch(node); m != nil {
		address, _, _ := strings.Cut(trimHTTPScheme(m[1]), "/")
		if p := hostWithPort.FindStringSubmatch(address); p != nil && !isValidPort(p[2]) {
			address = p[1]
		}
		return nodeRelayEndpoint(address, m[2])
	}
	if m := nodeRelayIPv6TwoPorts.FindStringSubmatch(node); m != nil && !isValidPort(m[2]) {
		return "[" + m[1] + "]:" + m[3]
	}
	if m := nodeRelayTwoPorts.FindStringSubmatch(node); m != nil && !isValidPort(m[2]) {
		return m[1] + ":" + m[3]
	}
	return node
}

func isValidPort(digits string) bool {
	n, err := strconv.Atoi(digits)
	return err == nil && len(digits) <= 5 && n >= 1 && n <= 65535
}

// nodeRelayEndpoint is relayEndpointForHost as Node ran it, which the
// recorded vectors pin, with the port to add given.
func nodeRelayEndpoint(raw, relayPort string) string {
	if m := nodeRelayHostPort.FindStringSubmatch(raw); m != nil {
		if n, _ := strconv.Atoi(m[2]); n > 0 && n <= 65535 {
			return m[1] + ":" + strconv.Itoa(n)
		}
	}
	if m := nodeRelayIPv6.FindStringSubmatch(raw); m != nil {
		usePort := relayPort
		if m[2] != "" {
			if n, _ := strconv.Atoi(m[2]); n > 0 && n <= 65535 {
				usePort = strconv.Itoa(n)
			}
		}
		return "[" + m[1] + "]:" + usePort
	}
	if strings.Count(raw, ":") > 1 {
		return "[" + raw + "]:" + relayPort
	}
	host, _, _ := strings.Cut(trimHTTPScheme(raw), "/")
	return host + ":" + relayPort
}

var (
	nodeRelayHostPort = regexp.MustCompile(`^([^:/\t\n\v\f\r \x{a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]+):([0-9]{1,5})$`)
	nodeRelayIPv6     = regexp.MustCompile(`^\[([0-9a-fA-F:]+)\](?::([0-9]{1,5}))?$`)
)

// holdsIPv6Host reports whether the input of a recorded case holds an
// IPv6 address as a host: a text, or a part of one between white space,
// commas and "=", that is such an address after a scheme, a path and a
// port in brackets are cut off. Node cut such a host at its first colon;
// the SI3 fix reads it whole. Those cases may differ from Node's answers;
// TestNormalizeServerHostKeepsIPv6 and TestResolveIPv6Endpoints check
// what Go does with them.
func holdsIPv6Host(t testing.TB, input ...any) bool {
	t.Helper()
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	return anyIPv6Host(decoded)
}

func anyIPv6Host(v any) bool {
	switch t := v.(type) {
	case string:
		for _, part := range hostSeparators.Split(t, -1) {
			if isIPv6HostText(part) {
				return true
			}
		}
	case []any:
		for _, e := range t {
			if anyIPv6Host(e) {
				return true
			}
		}
	case map[string]any:
		for _, e := range t {
			if anyIPv6Host(e) {
				return true
			}
		}
	}
	return false
}

var (
	hostSeparators = regexp.MustCompile(`[\s\p{Z},=\x{feff}]+`)
	schemePrefix   = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*://`)
	bracketedHost  = regexp.MustCompile(`^\[([^\]]*)\](:[0-9]*)?$`)
)

func isIPv6HostText(text string) bool {
	host := schemePrefix.ReplaceAllString(text, "")
	host, _, _ = strings.Cut(host, "/")
	if m := bracketedHost.FindStringSubmatch(host); m != nil {
		host = m[1]
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.Is6()
}

// ipv6Cases lets the recorded cases whose input holds an IPv6 host
// differ from Node's answers (SI3); every other case must match them.
type ipv6Cases struct {
	t testing.TB
}

// mismatches is m for a case without an IPv6 host, and for a case with
// one a collector that drops its differences.
func (c *ipv6Cases) mismatches(m *mismatches, input ...any) *mismatches {
	c.t.Helper()
	if !holdsIPv6Host(c.t, input...) {
		return m
	}
	return &mismatches{t: dropped{c.t}}
}

// dropped takes the differences of a case with an IPv6 host.
type dropped struct{ testing.TB }

func (dropped) Helper()               {}
func (dropped) Errorf(string, ...any) {}
func (dropped) Fatalf(string, ...any) {}

// validateErrorSI7 is the error ValidateSettings gives where Node's error
// for the raw settings was nodeErr (SI7). Node answered a line break or
// NUL in the API address with invalid_public_host; where the ID server
// and the relay are fine, that error came from the API address, which Go
// answers with invalid_public_api_url.
func validateErrorSI7(raw map[string]any, nodeErr *string) *string {
	if nodeErr == nil || *nodeErr != ErrInvalidPublicHost.Error() {
		return nodeErr
	}
	in := endpointsInput(raw)
	if _, err := NormalizeSettings(PublicEndpointsInput{PublicServerID: in.PublicServerID, PublicRelayServer: in.PublicRelayServer}); err != nil {
		return nodeErr
	}
	apiErr := ErrInvalidPublicAPIURL.Error()
	return &apiErr
}

// envMirrorFailed reports a recorded save that Node refused only because
// the console's env file is a folder and could not be written, while the
// public endpoints file could (SI8).
func envMirrorFailed(nodeErr *string, durable, legacy textOrDir) bool {
	return nodeErr != nil && strings.HasPrefix(*nodeErr, "EISDIR") && legacy.Dir && !durable.Dir
}

// savedDespiteEnvFile is what such a save gives in Go (SI8): no error,
// the settings stored, read back and in the environment as validated.
// The env file stays as Node left it. The public endpoints file holds the
// saved settings: Node's run, whose environment kept the old values, had
// copied those into it when it read the settings back.
func savedDespiteEnvFile(t testing.TB, raw map[string]any, nodeEnv map[string]string, after *snapshot) (*string, *PublicEndpoints, PublicEndpoints, map[string]string) {
	t.Helper()
	saved, err := ValidateSettings(endpointsInput(raw))
	if err != nil {
		t.Fatalf("a save Node failed only at the env file does not validate: %v", err)
	}
	values := map[string]string{EnvPublicServerID: saved.PublicServerID, EnvPublicRelayServer: saved.PublicRelayServer, EnvPublicAPIURL: saved.PublicAPIURL}
	env := map[string]string{}
	for k, v := range nodeEnv {
		env[k] = v
	}
	for k, v := range values {
		env[k] = v
	}
	if after.Durable != nil && after.Durable.Bytes != nil {
		lines := strings.Split(string(decodeBase64(t, *after.Durable.Bytes)), "\n")
		for i, line := range lines {
			if key, _, found := strings.Cut(line, "="); found {
				if v, managed := values[key]; managed {
					lines[i] = key + "=" + v
				}
			}
		}
		text := base64.StdEncoding.EncodeToString([]byte(strings.Join(lines, "\n")))
		after.Durable.Bytes = &text
	}
	return nil, &saved, saved, env
}

// holdsSeveralAssignments reports whether a unit has an Environment= line
// that SI9 reads otherwise than Node: an indented one, which Node's reader
// skipped, or one whose value has a space, a tab or a quote that does not
// just wrap the whole value, which Node took as one assignment. Such
// units may differ from Node's answers;
// TestSystemdEnvironmentSeveralAssignmentsOnALine checks what Go does.
func holdsSeveralAssignments(unit string) bool {
	for _, line := range strings.FieldsFunc(unit, isJSLineEnd) {
		trimmed := httpx.TrimJS(line)
		if !strings.HasPrefix(trimmed, "Environment=") {
			continue
		}
		if !strings.HasPrefix(line, "Environment=") {
			return true
		}
		value := httpx.TrimJS(trimmed[len("Environment="):])
		if strings.ContainsAny(value, " \t") {
			return true
		}
		inner := value
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[len(value)-1] == value[0] {
			inner = value[1 : len(value)-1]
		}
		if strings.ContainsAny(inner, `"'`) {
			return true
		}
	}
	return false
}

// unitCases lets the recorded cases whose units hold such a line differ
// from Node's answers (SI9); every other case must match them.
func unitCases(m *mismatches, units ...string) *mismatches {
	for _, unit := range units {
		if holdsSeveralAssignments(unit) {
			return &mismatches{t: dropped{m.t}}
		}
	}
	return m
}

// composeEnvLine is an "environment:" line of a compose file.
var composeEnvLine = regexp.MustCompile(`^(` + jsSpaceClass + `+)environment:` + jsSpaceClass + `*$`)

// holdsOddComposeEnvironment reports whether a compose file has an
// "environment:" block that SI5 reads or writes otherwise than Node: one
// with a comment line, a line that is no "- " item (a mapping entry
// among them), or an item that is not indented by six spaces. Node wrote
// six spaces, put list items in front of a mapping, and ended the list at
// a comment. Such files may differ from Node's answers;
// TestPatchDockerComposeKeepsIndentMappingAndComments checks what Go does.
func holdsOddComposeEnvironment(compose string) bool {
	lines := strings.Split(compose, "\n")
	for i, line := range lines {
		m := composeEnvLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		indent := leadingJSSpace(m[1])
		for _, next := range lines[i+1:] {
			trimmed := httpx.TrimJS(next)
			if trimmed == "" {
				continue
			}
			if leadingJSSpace(next) <= indent && !strings.HasPrefix(trimmed, "-") && !strings.HasPrefix(trimmed, "#") {
				break
			}
			if !strings.HasPrefix(next, "      - ") || strings.HasPrefix(trimmed, "#") {
				return true
			}
		}
	}
	return false
}

// composeCases lets the recorded cases whose compose file has such a
// block differ from Node's answers (SI5); every other case must match.
func composeCases(m *mismatches, compose string) *mismatches {
	if holdsOddComposeEnvironment(compose) {
		return &mismatches{t: dropped{m.t}}
	}
	return m
}

// withoutCarriedComments reports whether got is Node's merge result with
// nothing but lines that are no KEY=value pair left out (SI6). Node
// carried the comment and blank lines above template keys the file has
// along to the next key it added; Go writes only those right above an
// added key.
func withoutCarriedComments(node, got string) bool {
	gotLines := strings.Split(got, "\n")
	j := 0
	for _, line := range strings.Split(node, "\n") {
		if j < len(gotLines) && line == gotLines[j] {
			j++
			continue
		}
		if entries := ParseEnvLines(line).Entries; len(entries) > 0 && entries[0].Type == EnvPair {
			return false
		}
	}
	return j == len(gotLines)
}

// onlyThisMachineReaches reports whether Node gave clients a host of the
// console's own API address that no client elsewhere reaches: a loopback
// address, 0.0.0.0, or a name without a dot (SI2).
func onlyThisMachineReaches(host string) bool {
	return strings.HasPrefix(host, "127.") || host == "[::1]" || host == "0.0.0.0" || host == "[::]" || !strings.Contains(host, ".")
}

// requestHostEndpoints is what Go gives where Node gave such a host while
// a request came (SI2): the request's host, and the relay and the API
// address that followed Node's host follow it; the client-facing host is
// the same. The answer without a request stays Node's.
func requestHostEndpoints(s *Service, req *RequestHost, node ResolvedEndpoints) (ResolvedEndpoints, string) {
	raw := req.ForwardedHost
	if raw == "" {
		raw = req.Host
	}
	out := node
	out.Host, out.Sources.Host = StripRequestHost(raw), SourceRequest
	if node.Sources.Relay == SourceConfig {
		out.Relay, out.Sources.Relay = s.RelayEndpointForHost(out.Host, ""), SourceRequest
	}
	if node.Sources.API == SourceConfig {
		out.API, out.Sources.API = s.APIURLForHost(out.Host, s.DefaultUseHTTPS()), SourceRequest
	}
	return out, out.Host
}
