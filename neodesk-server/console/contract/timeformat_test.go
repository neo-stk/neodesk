package contract

// The formats standard for API timestamps (lead/formats/STANDARD.md,
// section 7): every instant in an answer is RFC 3339 in UTC with
// milliseconds and Z, "2026-12-02T14:03:05.123Z", and an unset one is
// null. This test reads what the API says it answers, openapi.json, and
// what it answered, the recorded goldens, and fails on any time in another
// shape. The device protocol keeps its own shapes: those fields are in
// timeExceptions, each with its reason.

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
	// isoMillis is the one shape of an instant.
	isoMillis = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}Z$`)
	// dateOnly is a date that is no instant, in a field named *_date.
	dateOnly = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	// wallClock is a clock reading that is no instant, in a field named
	// *_time ("08:00").
	wallClock = regexp.MustCompile(`^\d{2}:\d{2}$`)
	// dateTimeShape is any text that reads as a date with a time, in
	// whatever form: the value shape that gives a time away whatever
	// the field is called.
	dateTimeShape = regexp.MustCompile(`^[+-]?\d{4,6}-\d{2}-\d{2}[T ]\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|z|[+-]\d{2}(:?\d{2})?| UTC)?$`)
	// isoMillisClass is isoMillis as the goldens' volatile marks write
	// the class of a string (format.go: digits 9, letters A).
	isoMillisClass = "9999-99-99A99:99:99.999A"
	// timeClass is a volatile mark's format or pattern that reads as a
	// date with a time: one that starts with it, not text that names a
	// time somewhere inside (an error message, a report's default title).
	timeClass = regexp.MustCompile(`^\^?9999-99-99[A ]99:99`)
)

// Field names that hold a time, whatever value they have: *_at and *At,
// *_time (an instant, or a wall clock as HH:MM), *_date (a date alone),
// and these.
var timeNames = map[string]bool{
	"at": true, "time": true, "timestamp": true, "ts": true, "date": true,
	"since": true, "until": true, "expires": true, "created": true,
	"updated": true, "modified": true, "lastmodified": true, "mtime": true,
	"servernow": true, "server_time": true, "last_seen": true,
	"last_login": true, "last_used": true, "last_online": true,
	"last_heartbeat": true, "first_seen": true, "generated": true,
	"not_after": true, "not_before": true, "valid_from": true,
	"valid_until": true, "since_time": true, "lastseen": true,
	"lastlogin": true, "started": true, "finished": true,
	"deadline": true, "cert_modified": true, "last_check": true,
	// Instants named as durations: what these are is a time.
	"created_ms": true, "updated_ms": true, "until_ms": true,
	"paused_until_ms": true,
}

// isTimeName reports whether a field of that name holds a time.
func isTimeName(name string) bool {
	lower := strings.ToLower(name)
	switch {
	case timeNames[lower]:
		return true
	case strings.HasSuffix(lower, "_at"), strings.HasSuffix(lower, "_time"), strings.HasSuffix(lower, "_date"):
		return true
	case len(name) > 2 && strings.HasSuffix(name, "At") && !strings.HasSuffix(name, "Format"):
		return true
	case len(name) > 4 && strings.HasSuffix(name, "Date"):
		return true
	}
	return false
}

// A timeException is a field that keeps another shape, where the request
// is matched by Endpoint ("METHOD path", a regular expression over the
// whole of it) and the field by its name.
type timeException struct {
	Endpoint string
	Field    string
	Reason   string
}

const chatV1 = "chat version 1, milliseconds as older agents and console pages read them"

// timeExceptions are the fields of the device protocol that keep their
// shape (DEVICE-PROTOCOL.md): stock RustDesk, signed values, and what
// released clients read until part 6 changes them together with the
// client. "*" as the field is every field of the endpoint.
var timeExceptions = []timeException{
	{`POST /api/heartbeat`, "modified_at", "stock RustDesk heartbeat cursor, whole milliseconds"},
	{`openapi /api/heartbeat`, "modified_at", "stock RustDesk heartbeat cursor, whole milliseconds"},
	// A chat socket without v=3 speaks version 1, which keeps its frames
	// for older agents and console pages (routes/chat/PROTOCOL.md,
	// section 11); version 3 has the API's times
	{`GET /ws/chat(-operator)?/[^?]*(\?token=[^&]*)?`, "timestamp", chatV1},
	{`GET /ws/chat(-operator)?/[^?]*(\?token=[^&]*)?`, "server_time", chatV1},
	{`GET /ws/remote-viewer/.*`, "ts", "the remote agent's own frame clock, relayed as the agent sent it"},
	{`POST /api/toolkit/jwt-decode`, "date", "the decoded expiry of any token, years past 9999 too, as JavaScript writes them"},
	{`(?i:GET /api/(nd/)?inventory/.*)`, "installed_at", "the install date the device reports for a program, a date alone"},
	{`[A-Z]+ /api/maintenance/windows.*`, "start_time", `a weekly window's wall clock (HH:MM), "" for a window that is not weekly: no instant`},
}

func (e timeException) covers(endpoint, field string) bool {
	if e.Field != "*" && !strings.EqualFold(e.Field, field) {
		return false
	}
	return regexp.MustCompile(`^(?:` + e.Endpoint + `)$`).MatchString(endpoint)
}

func excepted(endpoint, field string) bool {
	for _, e := range timeExceptions {
		if e.covers(endpoint, field) {
			return true
		}
	}
	return false
}

// timeProblem says what is wrong with a value at a field, "" for nothing.
func timeProblem(field string, value any) string {
	lower := strings.ToLower(field)
	named := isTimeName(field)
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		switch {
		case isoMillis.MatchString(v):
			return ""
		case v == volatilePlaceholder:
			return ""
		case named && strings.HasSuffix(lower, "_date") && dateOnly.MatchString(v):
			return ""
		case named && strings.HasSuffix(lower, "_time") && wallClock.MatchString(v):
			return ""
		case dateTimeShape.MatchString(v):
			return fmt.Sprintf("%q is a time in another shape than 2026-12-02T14:03:05.123Z", v)
		case named && v == "":
			return `"" for an unset time, want null`
		case named && (dateOnly.MatchString(v) || wallClock.MatchString(v)):
			return fmt.Sprintf("%q is a date or clock reading in a field not named *_date or *_time", v)
		}
	case float64:
		if named {
			return fmt.Sprintf("%v is a time as a number, want 2026-12-02T14:03:05.123Z", v)
		}
	}
	return ""
}

// markProblem says what is wrong with a volatile mark at a field: the
// class its strings had in the recordings, or that they were numbers.
func markProblem(field string, mark VolatileMark) string {
	class := mark.Format
	if class == "" {
		class = mark.Pattern
	}
	if timeClass.MatchString(class) && class != isoMillisClass {
		return fmt.Sprintf("recorded as %q, want %s", class, isoMillisClass)
	}
	if class == "" && !mark.Integer && !mark.Elements && !mark.AnyOrder && isTimeName(field) {
		return "a bare volatile mark, which lets any value pass: record again so the mark has the time's format (null too where it was null)"
	}
	if mark.Integer && isTimeName(field) && !strings.HasSuffix(strings.ToLower(field), "_ms") {
		return "recorded as a number, want 2026-12-02T14:03:05.123Z"
	}
	if mark.Integer && timeNames[strings.ToLower(field)] {
		return "recorded as a number, want 2026-12-02T14:03:05.123Z"
	}
	return ""
}

// walkJSON calls visit for every field of v and its path.
func walkJSON(v any, path string, visit func(path, field string, value any)) {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			visit(path+"."+k, k, x[k])
			walkJSON(x[k], path+"."+k, visit)
		}
	case []any:
		for i, e := range x {
			walkJSON(e, fmt.Sprintf("%s[%d]", path, i), visit)
		}
	}
}

// lastField is the name of the field a volatile mark's path ends in.
func lastField(path string) string {
	path = strings.TrimSuffix(path, "[*]")
	path = strings.TrimSuffix(path, "[#]")
	if i := strings.LastIndexAny(path, ".~"); i >= 0 {
		path = path[i+1:]
	}
	if i := strings.Index(path, "["); i >= 0 {
		path = path[:i]
	}
	return path
}

type goldenTimes struct {
	Request struct {
		Method string `json:"method"`
		Path   string `json:"path"`
	} `json:"request"`
	Answers []struct {
		Volatile []VolatileMark `json:"volatile"`
		Body     struct {
			Kind string `json:"kind"`
			JSON any    `json:"json"`
		} `json:"body"`
	} `json:"answers"`
}

// goldenTimeProblems lists the times in the goldens under dir that are
// in another shape, one line each.
func goldenTimeProblems(t *testing.T, dir string) []string {
	t.Helper()
	var problems []string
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
		seen := map[string]bool{}
		report := func(field, where, problem string) {
			line := fmt.Sprintf("%s (%s) %s: %s", filepath.ToSlash(name), endpoint, where, problem)
			if problem != "" && !excepted(endpoint, field) && !seen[line] {
				seen[line] = true
				problems = append(problems, line)
			}
		}
		for _, a := range g.Answers {
			for _, m := range a.Volatile {
				field := lastField(m.Path)
				report(field, m.Path, markProblem(field, m))
			}
			if a.Body.Kind != "json" {
				continue
			}
			walkJSON(a.Body.JSON, "", func(path, field string, value any) {
				report(field, strings.TrimPrefix(path, "."), timeProblem(field, value))
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return problems
}

// openAPITimeProblems lists the fields of the description that hold a
// time and are not described as one: a string without format date-time
// (date for *_date), a number, or an example in another shape.
func openAPITimeProblems(t *testing.T, raw []byte) []string {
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
					if problem := schemaProblem(name, schema); problem != "" && !excepted("openapi "+endpoint, name) {
						problems = append(problems, fmt.Sprintf("%s.properties.%s: %s", where, name, problem))
					}
				}
			}
			for _, key := range []string{"example", "default"} {
				if s, ok := x[key].(string); ok && dateTimeShape.MatchString(s) && !isoMillis.MatchString(s) {
					problems = append(problems, fmt.Sprintf("%s.%s: %q is a time in another shape", where, key, s))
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
				if k == "example" || k == "examples" {
					walkJSON(x[k], where+"."+k, func(path, field string, value any) {
						if problem := timeProblem(field, value); problem != "" && !excepted("openapi "+endpoint, field) {
							problems = append(problems, fmt.Sprintf("%s: %s", path, problem))
						}
					})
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

// schemaProblem says what is wrong with the schema of a field that holds
// a time.
func schemaProblem(name string, schema map[string]any) string {
	if schema == nil || !isTimeName(name) {
		return ""
	}
	if _, ok := schema["$ref"]; ok {
		return ""
	}
	types := map[string]bool{}
	switch ty := schema["type"].(type) {
	case string:
		types[ty] = true
	case []any:
		for _, e := range ty {
			if s, ok := e.(string); ok {
				types[s] = true
			}
		}
	}
	lower := strings.ToLower(name)
	switch {
	case types["integer"] || types["number"]:
		return "a time as a number, want a string with format date-time"
	case types["string"]:
		format, _ := schema["format"].(string)
		switch {
		case strings.HasSuffix(lower, "_date"):
			if format != "date" {
				return "a date without format date"
			}
		case strings.HasSuffix(lower, "_time") && schema["pattern"] != nil:
			// A wall clock, HH:MM
		case format != "date-time":
			return "a time without format date-time"
		}
	}
	return ""
}

func TestAPITimestampsInOpenAPI(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "openapi", "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	if problems := openAPITimeProblems(t, raw); len(problems) > 0 {
		t.Errorf("%d fields of openapi.json hold a time in another shape than 2026-12-02T14:03:05.123Z:\n  %s",
			len(problems), strings.Join(problems, "\n  "))
	}
}

func TestAPITimestampsInGoldens(t *testing.T) {
	if problems := goldenTimeProblems(t, filepath.Join("testdata", "golden")); len(problems) > 0 {
		t.Errorf("%d answers hold a time in another shape than 2026-12-02T14:03:05.123Z:\n  %s",
			len(problems), strings.Join(problems, "\n  "))
	}
}

// The check finds a time in another shape by its name and by its value,
// and lets the shapes the standard allows through.
func TestTimeProblemsFindEveryShape(t *testing.T) {
	bad := map[string]any{
		"created_at":  "2026-12-02 14:03:05",
		"updated_at":  "2026-12-02T14:03:05Z",
		"expires_at":  "2026-12-02T14:03:05.123456Z",
		"createdAt":   float64(1764684185000),
		"server_time": float64(1764684185000),
		"last_login":  "",
		"anything":    "2026-12-02T15:03:05+01:00",
		"note":        "2026-12-02 14:03:05 UTC",
		"installed":   "2026-12-02 14:03",
		"day_at":      "2026-12-02",
		"lastSeen":    float64(1764684185000),
		"started":     float64(1764684185),
		"deadline":    "2026-12-02 14:03:05",
		"backupDate":  "2026-12-02T14:03:05Z",
	}
	for field, value := range bad {
		if timeProblem(field, value) == "" {
			t.Errorf("%s: %#v passes", field, value)
		}
	}
	good := map[string]any{
		"created_at":          "2026-12-02T14:03:05.123Z",
		"revoked_at":          nil,
		"start_date":          "2026-12-02",
		"schedule_start_time": "08:00",
		"note":                "Call me at 14:03 on 2026-12-02",
		"timeout_ms":          float64(2500),
		"count":               float64(3),
	}
	for field, value := range good {
		if problem := timeProblem(field, value); problem != "" {
			t.Errorf("%s: %#v: %s", field, value, problem)
		}
	}
	if markProblem("created_at", VolatileMark{Path: "data[*].created_at", Format: "9999-99-99 99:99:99"}) == "" {
		t.Error("a volatile time recorded as SQLite text passes")
	}
	if markProblem("createdAt", VolatileMark{Path: "session.createdAt", Integer: true}) == "" {
		t.Error("a volatile time recorded as a number passes")
	}
	if markProblem("created_at", VolatileMark{Path: "data[*].created_at", Pattern: `^9999-99-99A99:99:99(\\.9{1,9})?A$`}) == "" {
		t.Error("a volatile time recorded as a pattern of RFC 3339 without milliseconds passes")
	}
	if markProblem("error", VolatileMark{Path: "error", Format: "aaaa aaaa, aaaa 9999-99-99A99:99:99.999A"}) != "" {
		t.Error("a volatile text that names a time inside fails")
	}
	if markProblem("banned_at", VolatileMark{Path: "devices[*].banned_at"}) == "" {
		t.Error("a bare volatile mark at a time passes: the replay takes any value there")
	}
	if markProblem("banned_at", VolatileMark{Path: "devices[*].banned_at", Format: isoMillisClass, Nullable: true}) != "" {
		t.Error("a time in the API's shape that may be null fails")
	}
	if markProblem("created_at", VolatileMark{Path: "created_at", Format: isoMillisClass}) != "" {
		t.Error("a volatile time in the API's shape fails")
	}
}

// A planted golden in an old shape fails the check over a folder of
// goldens.
func TestGoldenTimeCheckFailsOnAPlantedTime(t *testing.T) {
	dir := t.TempDir()
	planted := `{"id":"x/y","request":{"method":"GET","path":"/api/x"},"recordings":1,"answers":[{"roles":["admin"],"status":200,` +
		`"body":{"kind":"json","json":{"data":[{"created_at":"2026-12-02 14:03:05"}]}}}]}`
	if err := os.MkdirAll(filepath.Join(dir, "cases", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cases", "x", "y.json"), []byte(planted), 0o644); err != nil {
		t.Fatal(err)
	}
	problems := goldenTimeProblems(t, dir)
	if len(problems) != 1 || !strings.Contains(problems[0], "created_at") {
		t.Errorf("planted golden gives %q", problems)
	}
}
