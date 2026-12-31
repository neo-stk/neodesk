package contract

// The formats standard for numbers in the API (lead/formats/STANDARD.md,
// section 7): a number carries its unit in its name, _seconds, _bytes,
// _bps (bits per second), _percent and the others of the table. This test
// reads openapi.json and the recorded goldens and fails on a number whose
// name has no unit where it needs one. A number that needs none is a
// count, an id, a version, a port, a coordinate or a flag: unitless says
// which names those are. The device protocol and formats of others keep
// their names: unitExceptions, each with its reason.

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var (
	// wrongUnit are suffixes the standard has no place for.
	wrongUnit = regexp.MustCompile(`(_sec|_secs|_mb|_kb|_gb|_min|_mins|_kbps|_mbps)$`)
	// withUnit ends in a unit of the table, or is the unit itself.
	withUnit = regexp.MustCompile(`(^|_)(ms|seconds|minutes|hours|days|bytes|bps|percent|minor|count)$`)
	// needsUnit is a name that reads as a quantity with a unit: a time
	// span, a size, a rate or a load.
	needsUnit = regexp.MustCompile(`(^|_)(duration|timeout|interval|uptime|age|delay|latency|lag|ttl|grace|cooldown|size|memory|mem|disk|ram|swap|heap|rss|bandwidth|speed|throughput|cpu|usage|load|ratio|fraction|quota|free|used|avail|rx|tx|coverage|left|rate|bytes_[a-z]+)$`)
	// idLike names an identity or a position: no unit.
	idLike = regexp.MustCompile(`(^|_)(id|uid|gid|pid|port|version|revision|seq|index|code|type|level|priority|order|position|step|attempt|weekday|day|line|score|stratum|page|limit|offset|width|height|x|y|dx|dy|w|h|status|mode|color|digits)$`)
)

// unitless are the numbers without a unit that the rules above don't
// recognize: counts named by what they count without a plural, and
// numbers whose unit is the thing itself. Each name is reviewed: a time,
// a size, a rate or a share never goes here.
var unitless = map[string]bool{
	// counts named by an adjective or a state ("devices that are ...")
	"active": true, "all": true, "applied": true, "assigned": true, "banned": true,
	"blocked": true, "cancelled": true, "changed": true, "checked": true, "closed": true,
	"compliant": true, "connected": true, "converted": true, "critical": true, "degraded": true,
	"deleted": true, "disabled": true, "down": true, "enabled": true, "ended": true,
	"enforced": true, "failed": true, "held": true, "ignored": true, "in_progress": true,
	"keep": true, "kept": true, "logged": true, "mine": true, "non_compliant": true,
	"no_policy": true, "offline": true, "online": true, "open": true, "outside_scope": true,
	"queued": true, "ready": true, "recording": true, "removed": true, "resolved": true,
	"restored": true, "sealed": true, "sent": true, "set": true, "signed_out": true,
	"skipped": true, "stock": true, "stored": true, "unassigned": true, "unchanged": true,
	"unknown": true, "unread": true, "unreported": true, "unsupported": true, "up": true, "waiting": true,
	"with_policy": true, "acknowledged": true, "backed_up": true, "last_pruned": true,
	"suppressed": true,
	"last_sent":  true, "tickets_opened": true, "help_requests_resolved": true,
	"recordings_deleted": true, "recordings_kept": true, "peers_online_live": true,
	"relay_active": true, "agents_online": true, "total_online": true, "total_expired": true,
	"chunks_received": true, "commits_behind": true, "devices_checked": true,
	"devices_total": true, "devices_without_key": true, "contracts_expiring_30d": true,
	"peers_banned": true, "peers_critical": true, "peers_degraded": true, "peers_disabled": true,
	"peers_online": true, "peers_tcp": true, "peers_udp": true, "peers_ws": true,
	"peers_in_memory": true, "tcp": true, "udp": true, "ws": true, "max": true, "min": true,
	"value": true, "values": true, "average": true, "length": true, "to": true, "from": true,
	"group": true, "rule": true, "schema": true, "access_perm": true, "nat_type": true,
	"conn_type": true, "alarm_type": true, "owner": true, "batch": true, "entropy": true,
	"included_limit": true, "password_min_length": true, "condition_value": true,
	"threshold": true, "sort": true, "lowercase": true, "uppercase": true, "symbols": true,
	"charset_size": true, "uses_left": true, "page_size": true,
	"redacted": true, "max_text": true, "max_peer_one_ab": true, "direction": true,
	"x_rel": true, "y_rel": true,
	"low": true, "medium": true, "high": true, "synced": true, "total_inventoried": true,
	"devices_with_activity": true, "max_sessions_per_user": true, "recovery_codes_left": true,
	// counts by category or system in a report
	"software": true, "network": true, "hardware": true, "access": true, "linux": true,
	"windows": true, "macos": true, "other": true, "general": true, "android": true, "ios": true,
	// billing (part 2 of the standard): the unit is in the name already
	"included_minutes_used": true, "clock_offset_ms_at_start": true,
}

// unitExceptions are numbers that keep their names: the device protocol
// (DEVICE-PROTOCOL.md), signed manifests and the formats of others the
// API passes on.
var unitExceptions = []timeException{
	{`(?i).*cdap.*`, "duration", "an audio frame's length in milliseconds as the device's agent sends it; no agent in this repo sends audio, so the name can't change with them"},
	{`(?i)(GET|openapi) /api/(nd/|inventory/)?inventory/.*`, "total_gb", "a disk of the hardware report as the device sends it (DEVICE-PROTOCOL.md, part 6)"},
	{`(?i)(GET|openapi) /api/(nd/|inventory/)?inventory/.*`, "used_gb", "a disk of the hardware report as the device sends it (DEVICE-PROTOCOL.md, part 6)"},
	{`(?i)GET /api/nd/inventory/.*`, "toString", "a member the case's device report sends, given back as it came"},
	{`(?i).*companion.*`, "size", "the signed Companion release manifest (DEVICE-PROTOCOL.md, must not change)"},
	{`(POST|openapi) /api/toolkit/jwt-decode`, "*", "the claims of any token as it holds them (exp, iat: RFC 7519)"},
	{`(GET|openapi) /api/cdap-studio/templates.*`, "*", "a flow's node settings, the flow's own data"},
	{`([A-Z]+|openapi) /api/desktop/layout.*`, "*", "the desktop layout a person saved, their own data"},
	{`(POST|openapi) /api/network/http`, "*", "what the checked address answered"},
	{`(GET|openapi) /api/chat/messages/\{?[^/]*\}?/trail`, "size", "a chat attachment's size: the chat WebSocket's attachments change with the client (DEVICE-PROTOCOL.md, part 6)"},
	{`GET /ws/chat.*`, "file_size", "the chat WebSocket changes with the client (DEVICE-PROTOCOL.md, part 6)"},
	{`(GET|openapi) /scim/v2/ServiceProviderConfig`, "maxPayloadSize", "SCIM's own name (RFC 7643)"},
	{`GET /api/auth/login-page`, "overlay", "the branding as it was saved, its own data"},
	{`GET /api/device-fields`, "help", "a case stores numbers where text belongs and the answer gives them back"},
	{`GET /api/device-fields`, "key", "a case stores numbers where text belongs and the answer gives them back"},
	{`GET /api/device-fields`, "label", "a case stores numbers where text belongs and the answer gives them back"},
	{`GET /api/device-fields`, "text", "a case stores numbers where text belongs and the answer gives them back"},
	{`POST /api/network/ping`, "host", "the case sends a number as the host and the answer gives it back"},
	{`POST /api/toolkit/base64`, "*", "the text to encode as the request gave it"},
	{`(GET|openapi) /api/panel/settings/sources`, "default", "a setting's default value, of whatever the setting holds"},
}

// fieldName is a member name of the API: a key that is data, like an
// operating system's name in a count by system, is none.
var fieldName = regexp.MustCompile(`^[a-z][A-Za-z0-9_]*$`)

func unitExcepted(endpoint, field string) bool {
	for _, e := range unitExceptions {
		if e.covers(endpoint, field) {
			return true
		}
	}
	return false
}

// snakeName is a camelCase name in snake case: heapUsedBytes is
// heap_used_bytes.
func snakeName(name string) string {
	var b strings.Builder
	for i, r := range name {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				b.WriteByte('_')
			}
			r += 'a' - 'A'
		}
		b.WriteRune(r)
	}
	return b.String()
}

// unitProblem says what is wrong with the name of a number, "" for
// nothing.
func unitProblem(name string) string {
	snake := snakeName(name)
	switch {
	case wrongUnit.MatchString(snake):
		return "named with " + wrongUnit.FindString(snake) + ": the standard writes _seconds, _minutes, _bytes or _bps"
	case withUnit.MatchString(snake), isTimeName(name), unitless[snake], snake == "total":
		return ""
	case strings.HasSuffix(snake, "_total"):
		// a total counts, but a heap's or a disk's total is a size
		if needsUnit.MatchString(strings.TrimSuffix(snake, "_total")) {
			return "a quantity without its unit (_seconds, _bytes, _bps, _percent, ...)"
		}
		return ""
	case needsUnit.MatchString(snake):
		return "a quantity without its unit (_seconds, _bytes, _bps, _percent, ...)"
	case idLike.MatchString(snake), strings.HasPrefix(snake, "is_"), strings.HasPrefix(snake, "has_"):
		return ""
	case strings.HasSuffix(snake, "s") && !strings.HasSuffix(snake, "ss"):
		// a plural noun counts what it names
		return ""
	}
	return "a number without a unit that is no known count, id, version, port, coordinate or flag"
}

// goldenUnitProblems lists the numbers of the goldens under dir whose
// names lack their unit.
func goldenUnitProblems(t *testing.T, dir string) []string {
	t.Helper()
	var problems []string
	seen := map[string]bool{}
	err := filepath.WalkDir(dir, func(file string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(file, ".json") {
			return err
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		var g goldenTimes
		if err := json.Unmarshal(raw, &g); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		endpoint := strings.ToUpper(g.Request.Method) + " " + g.Request.Path
		name, _ := filepath.Rel(dir, file)
		report := func(field, problem string) {
			line := fmt.Sprintf("%s (%s) %s: %s", filepath.ToSlash(name), endpoint, field, problem)
			if problem != "" && fieldName.MatchString(field) && !unitExcepted(endpoint, field) && !excepted(endpoint, field) && !seen[line] {
				seen[line] = true
				problems = append(problems, line)
			}
		}
		for _, a := range g.Answers {
			for _, m := range a.Volatile {
				if m.Integer {
					field := lastField(m.Path)
					report(field, unitProblem(field))
				}
			}
			if a.Body.Kind == "json" {
				walkJSON(a.Body.JSON, "", func(_, field string, value any) {
					if _, isNumber := value.(float64); isNumber {
						report(field, unitProblem(field))
					}
				})
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(problems)
	return problems
}

// openAPIUnitProblems lists the number properties of openapi.json whose
// names lack their unit.
func openAPIUnitProblems(t *testing.T, raw []byte) []string {
	t.Helper()
	var spec any
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	var problems []string
	var walk func(v any, where, endpoint string)
	walk = func(v any, where, endpoint string) {
		switch x := v.(type) {
		case map[string]any:
			if props, ok := x["properties"].(map[string]any); ok {
				for name, p := range props {
					schema, _ := p.(map[string]any)
					if !isNumberSchema(schema) {
						continue
					}
					if problem := unitProblem(name); problem != "" && !unitExcepted("openapi "+endpoint, name) && !excepted("openapi "+endpoint, name) {
						problems = append(problems, fmt.Sprintf("%s.properties.%s: %s", where, name, problem))
					}
				}
			}
			keys := make([]string, 0, len(x))
			for k := range x {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				next := endpoint
				switch where {
				case ".paths":
					next = k
				case ".components.schemas":
					next = "#/components/schemas/" + k
				}
				walk(x[k], where+"."+k, next)
			}
		case []any:
			for i, e := range x {
				walk(e, fmt.Sprintf("%s[%d]", where, i), endpoint)
			}
		}
	}
	walk(spec, "", "")
	sort.Strings(problems)
	return problems
}

// isNumberSchema reports whether a schema is a number or an integer,
// alone or with null.
func isNumberSchema(schema map[string]any) bool {
	switch t := schema["type"].(type) {
	case string:
		return t == "integer" || t == "number"
	case []any:
		for _, e := range t {
			if e == "integer" || e == "number" {
				return true
			}
		}
	}
	return false
}

func TestAPIUnitsInOpenAPI(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "openapi", "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	if problems := openAPIUnitProblems(t, raw); len(problems) > 0 {
		t.Errorf("%d numbers of openapi.json have no unit in their name:\n  %s", len(problems), strings.Join(problems, "\n  "))
	}
}

func TestAPIUnitsInGoldens(t *testing.T) {
	if problems := goldenUnitProblems(t, filepath.Join("testdata", "golden")); len(problems) > 0 {
		t.Errorf("%d answers have numbers without a unit in their name:\n  %s", len(problems), strings.Join(problems, "\n  "))
	}
}

// The check finds every name the standard refuses and lets the others
// through.
func TestUnitProblemsFindEveryName(t *testing.T) {
	for _, name := range []string{"uptime_secs", "timeout_sec", "memory_total_mb", "size_kb", "grace_min",
		"bandwidth_mbps", "uptime", "cpu", "size", "timeout", "heapTotal", "errorRate", "frob"} {
		if unitProblem(name) == "" {
			t.Errorf("%s passes", name)
		}
	}
	for _, name := range []string{"uptime_seconds", "size_bytes", "timeout_ms", "cpu_percent", "received_bps",
		"heapUsedBytes", "devices", "device_id", "port", "is_online", "x", "created_at", "online", "retry_count"} {
		if problem := unitProblem(name); problem != "" {
			t.Errorf("%s: %s", name, problem)
		}
	}
}

// A planted golden with uptime_secs fails the check over a folder of
// goldens, and the folder passes without it.
func TestGoldenUnitCheckFailsOnAPlantedName(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) {
		golden := `{"id":"x","request":{"method":"GET","path":"/api/x"},"answers":[{"roles":["admin"],"status":200,"body":{"kind":"json","json":` + body + `}}]}`
		if err := os.WriteFile(filepath.Join(dir, "x.json"), []byte(golden), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"uptime_seconds":5,"devices":3}`)
	if problems := goldenUnitProblems(t, dir); len(problems) != 0 {
		t.Fatalf("a golden with units fails: %q", problems)
	}
	write(`{"uptime_secs":5,"devices":3}`)
	if problems := goldenUnitProblems(t, dir); len(problems) != 1 || !strings.Contains(problems[0], "uptime_secs") {
		t.Fatalf("a planted uptime_secs gives %q", problems)
	}
}
