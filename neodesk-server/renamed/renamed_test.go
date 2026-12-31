package renamed

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// answerNames are the names the formats standard renamed in answers (the
// release notes), with the request fields of Fields that are distinctive.
// Generic old names (size, timeout, duration, uptime, cpu, ...) are left
// out here: they are names of other fields too, and cpu_usage,
// memory_usage and disk_usage are the alert conditions' values.
var answerNames = []string{
	"duration_secs", "total_active_secs", "total_secs", "total_idle_secs", "cooldown_secs",
	"duration_min", "grace_min", "hold_grace_min", "uptime_secs", "compliance_rate", "avg_latency",
	"memory_alloc_mb", "memory_sys_mb", "avg_uptime_secs", "avg_beat_age_secs",
	"bandwidth_bytes_transferred", "relay_total_relayed", "total_relayed", "time_since_last_beat_secs",
	"memory_total_mb", "memory_used_mb", "max_bandwidth_mbps", "bandwidth_mbps", "bytes_up", "bytes_down",
	"daysLeft", "secondsLeft", "errorRate", "memTotal", "heapUsed", "heapTotal", "memoryUsage", "nodeUptime",
	"bytesTransferred", "net_rx_bps", "net_tx_bps", "avg_ram_mb", "conn_timeout_sec", "idle_lock_timeout",
	"max_session_duration", "heartbeat_interval", "bandwidth_kb", "max_kbps", "frame_loss", "artifact_size",
	"total_bytes_transferred", "tz_offset",
	// the times of part 1 (#580): Unix milliseconds under a _ms name
	"start_ms", "end_ms", "run_start_ms", "run_end_ms", "created_ms", "updated_ms", "until_ms",
	"paused_until_ms", "started_ms", "ended_ms", "last_ms", "hold_ms", "failing_since_ms",
	"last_success_ms", "last_failure_ms", "next_ms",
	// the settings of the bridges and the SDKs
	"heartbeat_sec", "poll_interval_sec", "reconnect_sec", "timeout_sec", "max_reconnect",
	"heartbeatSec", "reconnectSec", "maxReconnect",
}

// jsonOnly are old names that code uses for other things too (a
// translation key, a form's own field), so they are looked for only as
// members of JSON: openapi.json, the goldens and ndcli's commands.
var jsonOnly = map[string]bool{"expires_in": true, "timeout_sec": true,
	// the console's components and session state keep these names for
	// their own props; the API's members are snake_case
	"appName": true, "logoType": true, "fontHeading": true, "fontBody": true,
	// the browser's copy of the accessibility settings
	// (neodesk_accessibility_v2, read by /console-boot.js) keeps these
	"reduceMotion": true, "moreContrast": true, "underlineLinks": true, "readableFont": true,
	"noSingleKeyShortcuts": true, "pauseLiveUpdates": true}

// oldTexts are texts of the API that changed with the formats standard:
// the old text and what it is now.
var oldTexts = map[string]string{
	"neodesk_<type>_<YYYY-MM-DD>.csv": "<type>-report-<YYYY-MM-DD>.csv",
}

// stillUsed are old names that stay in a file on purpose, by file (or
// the folder it is in) and name, with the reason.
var stillUsed = map[string]string{
	// what a device sends (DEVICE-PROTOCOL.md, changes with the client in
	// part 6): the goldens hold the reports the cases send
	"neodesk-server/console/contract/testdata/golden/cases/activity-device duration_secs": "a device's activity report",
	"neodesk-server/console/contract/testdata/golden/cases/inventory-device uptime_secs":  "a device's telemetry",
	"web-ui/src/lib/devices/panel/MetricsTab.svelte duration_min":                         "a translation key",
	// the tables that refuse a setting under its old name
	"sdks/python/neodesk_cdap/config.py heartbeat_sec":     "the refusal of the old key",
	"sdks/python/neodesk_cdap/config.py poll_interval_sec": "the refusal of the old key",
	"sdks/python/neodesk_cdap/config.py reconnect_sec":     "the refusal of the old key",
	"sdks/python/neodesk_cdap/config.py timeout_sec":       "the refusal of the old key",
	"sdks/python/tests/test_config.py poll_interval_sec":   "the test of that refusal",
	"web-ui/src/lib/devices/panel-logic.ts uptime_secs":    "the device's hardware report as it sent it",
	// the generator takes a profile's name under its legacy names too
	// (ValidateBranding), which this case sends
	"neodesk-server/console/contract/testdata/golden/cases/generator appName": "the generator's legacy input",
}

// skipped are folders of goldens that hold the console's texts, whose
// keys are translation keys, not members of the API.
var skipped = []string{
	"neodesk-server/console/contract/testdata/golden/cases/console-strings",
	"neodesk-server/console/contract/testdata/golden/cases/i18n",
}

// TestOldNamesAreGone: no old name of the release notes is a member of
// openapi.json, an answer of the contract goldens or ndcli's commands, or
// a key or property of the web console, its unit and e2e tests, the SDKs
// and the bridges.
func TestOldNamesAreGone(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, n := range answerNames {
		names[n] = true
	}
	for _, f := range Fields {
		switch {
		case f.Old == "size", f.Old == "timeout", f.Old == "duration":
		case strings.ToLower(f.Old) != f.Old:
			// 4.0.0's camelCase names: the console keeps camelCase for
			// its own variables, and the contract tests hold that no
			// request or answer of a renamed group has one
			// (TestRenamedGroupsAreSnakeCase)
		default:
			names[f.Old] = true
		}
	}
	alternatives := make([]string, 0, len(names))
	for n := range names {
		alternatives = append(alternatives, regexp.QuoteMeta(n))
	}
	sort.Strings(alternatives)
	list := strings.Join(alternatives, "|")
	var inCode []string
	for _, n := range alternatives {
		if !jsonOnly[n] {
			inCode = append(inCode, n)
		}
	}
	codeList := strings.Join(inCode, "|")
	// a member of JSON: "name": (also inside JSON held as text, \"name\":)
	jsonMember := regexp.MustCompile(`\\?"(` + list + `)\\?"\s*:`)
	// a key or a property in code: name: name?: .name ['name'] "name":
	codeMember := regexp.MustCompile(`(?:^|[^A-Za-z0-9_.])(` + codeList + `)\??\s*:|\.(` + codeList + `)\b|\[['"](` + codeList + `)['"]\]|["'](` + codeList + `)["']\s*:`)

	var problems []string
	check := func(rel string, re *regexp.Regexp) {
		raw, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(raw), -1) {
			name := ""
			for _, g := range m[1:] {
				if g != "" {
					name = g
				}
			}
			if _, ok := stillUsed[rel+" "+name]; ok {
				continue
			}
			if _, ok := stillUsed[filepath.Dir(rel)+" "+name]; ok {
				continue
			}
			problems = append(problems, rel+": "+name)
		}
	}
	walk := func(dir string, ext []string, re *regexp.Regexp) {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "node_modules" || d.Name() == "lang" || d.Name() == "__pycache__" || d.Name() == "dist" {
					return filepath.SkipDir
				}
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			for _, dir := range skipped {
				if strings.HasPrefix(rel, dir+"/") {
					return nil
				}
			}
			for _, e := range ext {
				if strings.HasSuffix(path, e) {
					check(rel, re)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	check("neodesk-server/openapi/openapi.json", jsonMember)
	problems = append(problems, proseProblems(t, filepath.Join(root, "neodesk-server/openapi/openapi.json"), list)...)
	check("neodesk-server/ndcli/commands.json", jsonMember)
	walk("neodesk-server/console/contract/testdata/golden", []string{".json"}, jsonMember)
	walk("web-ui/src", []string{".ts", ".svelte"}, codeMember)
	walk("web-ui/e2e", []string{".ts"}, codeMember)
	walk("web-ui/tests", []string{".ts"}, codeMember)
	walk("sdks", []string{".ts", ".py", ".mts", ".js"}, codeMember)
	walk("bridges", []string{".ts", ".py", ".go", ".js"}, codeMember)
	walk("bridges", []string{".json"}, jsonMember)

	seen := map[string]int{}
	for _, p := range problems {
		seen[p]++
	}
	var lines []string
	for p, n := range seen {
		lines = append(lines, p+" ×"+strconv.Itoa(n))
	}
	sort.Strings(lines)
	if len(lines) > 0 {
		t.Errorf("%d places still use a renamed name:\n  %s", len(lines), strings.Join(lines, "\n  "))
	}
}

// proseProblems lists the old names and texts in the descriptions,
// summaries and examples of openapi.json: what a reader of the API is
// told, besides the names of its members. list holds the old names as
// alternatives of a regular expression.
func proseProblems(t *testing.T, path, list string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var spec any
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	word := regexp.MustCompile(`(?:^|[^A-Za-z0-9_])(` + list + `)(?:[^A-Za-z0-9_]|$)`)
	var problems []string
	var text func(v any, where string)
	text = func(v any, where string) {
		switch x := v.(type) {
		case string:
			for _, m := range word.FindAllStringSubmatch(x, -1) {
				problems = append(problems, "neodesk-server/openapi/openapi.json "+where+": "+m[1])
			}
			for old, now := range oldTexts {
				if strings.Contains(x, old) {
					problems = append(problems, "neodesk-server/openapi/openapi.json "+where+": "+old+" (now "+now+")")
				}
			}
		case map[string]any:
			for k, e := range x {
				text(e, where+"."+k)
			}
		case []any:
			for i, e := range x {
				text(e, where+"["+strconv.Itoa(i)+"]")
			}
		}
	}
	var walk func(v any, where string)
	walk = func(v any, where string) {
		switch x := v.(type) {
		case map[string]any:
			for k, e := range x {
				switch k {
				case "description", "summary", "example", "examples":
					text(e, where+"."+k)
				default:
					walk(e, where+"."+k)
				}
			}
		case []any:
			for i, e := range x {
				walk(e, where+"["+strconv.Itoa(i)+"]")
			}
		}
	}
	walk(spec, "")
	return problems
}
