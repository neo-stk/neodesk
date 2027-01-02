package devices_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/config"
	"github.com/neo-stk/neodesk/neodesk-server/console/jsbind"
	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/replay"
	"github.com/neo-stk/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// recording is what testdata/node_<db>.json recorded: the rows to
// start from, the API server's table of answers, and each request with
// the answer of the Node console's route and the calls it made.
type recording struct {
	Dialect string           `json:"dialect"`
	Seed    []replay.Seed    `json:"seed"`
	Table   map[string]reply `json:"table"`
	Steps   []struct {
		Name   string           `json:"name"`
		Role   string           `json:"role"`
		Method string           `json:"method"`
		Path   string           `json:"path"`
		Body   *string          `json:"body"`
		API    map[string]reply `json:"api"`
		SQL    string           `json:"sql"`
		Status int              `json:"status"`
		Answer string           `json:"answer"`
		Rows   string           `json:"rows"`
		// StatusOnly marks a request that reached the end of the oracle's
		// app, whose 404 is its own: the status and the calls are compared.
		StatusOnly bool `json:"statusOnly"`
		Extra      struct {
			Calls []string `json:"calls"`
		} `json:"extra"`
	} `json:"steps"`
}

// reply is one answer of the made-up API server: JSON, text, no body, or
// a connection closed without an answer.
type reply struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
	Text   *string         `json:"text"`
	Hangup bool            `json:"hangup"`
}

// fakeAPI answers from the table of a recording, with the answers of the
// step in front of it, and remembers what it was asked.
type fakeAPI struct {
	table    map[string]reply
	mu       sync.Mutex
	override map[string]reply
	calls    []string
}

// metricNames names a device's usage as the API does now (the formats
// standard): the latest sample's *_usage are *_percent, a sample of the
// history has cpu_percent, memory_percent, disk_percent and at, and the
// system information's memory_gb is memory_bytes.
func metricNames(body string) string {
	body = storetest.UnitNames(body)
	body = memoryGB.ReplaceAllStringFunc(body, func(m string) string {
		gib, err := strconv.ParseFloat(memoryGB.FindStringSubmatch(m)[1], 64)
		if err != nil {
			return m
		}
		return `"memory_bytes":` + strconv.FormatInt(int64(math.Round(gib*(1<<30))), 10)
	})
	return metricsHistory.ReplaceAllStringFunc(body, func(history string) string {
		return historyNames.Replace(history)
	})
}

var (
	// memoryGB is the system information's memory in GiB, which the API
	// answers as memory_bytes
	memoryGB       = regexp.MustCompile(`"memory_gb":(-?[0-9.]+)`)
	metricsHistory = regexp.MustCompile(`"metrics_history":\[[^\]]*\]`)
	historyNames   = strings.NewReplacer(`{"cpu":`, `{"cpu_percent":`, `,"memory":`, `,"memory_percent":`,
		`,"disk":`, `,"disk_percent":`, `,"time":`, `,"at":`)
)

// unitQuery names the query parameter of a day's availability with its
// unit as the API reads it now; nodeQuery is the name Node sent.
var (
	unitQuery = strings.NewReplacer("tz_offset=", "tz_offset_minutes=", "tz_offset[", "tz_offset_minutes[", "tz_offset%5B", "tz_offset_minutes%5B")
	nodeQuery = strings.NewReplacer("tz_offset_minutes=", "tz_offset=", "tz_offset_minutes[", "tz_offset[", "tz_offset_minutes%5B", "tz_offset%5B")
	// renamedQuery and renamedMembers put the query parameters and members
	// the recordings name as before 4.0.0 under their names now
	// (docs/api-renames-4.0.0.md); the steps keep their recorded names
	renamedQuery   = strings.NewReplacer("sortBy", "sort_by", "sortOrder", "sort_order", "hasNotes", "has_notes", "includeDeleted", "include_deleted")
	renamedMembers = strings.NewReplacer(`"groupGuids":`, `"group_guids":`, `"folderId":`, `"folder_id":`, `"deviceIds":`, `"device_ids":`, `"newId":`, `"new_id":`,
		`"updatedDevices":`, `"updated_devices":`, `"updatedGroups":`, `"updated_groups":`, `"failedDevices":`, `"failed_devices":`, `"affectedGroups":`, `"affected_groups":`)
)

// renamedPath is a recorded path with its query parameters' names now.
func renamedPath(path string) string {
	route, query, ok := strings.Cut(path, "?")
	if !ok {
		return path
	}
	return route + "?" + renamedQuery.Replace(query)
}

// unsetDeviceTimes are a device's times Node answered as "" when unset.
var unsetDeviceTimes = regexp.MustCompile(`"(created_at|last_online)":""`)

func (a *fakeAPI) step(override map[string]reply) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.override, a.calls = override, nil
}

func (a *fakeAPI) taken() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls
}

func (a *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	key := r.Method + " " + r.RequestURI
	a.mu.Lock()
	call := key
	if len(raw) > 0 {
		call += " " + string(raw)
	}
	a.calls = append(a.calls, call)
	// the API server's answers are keyed by Node's query (tz_offset)
	key = nodeQuery.Replace(key)
	answer, ok := a.override[key]
	if !ok {
		answer, ok = a.table[key]
	}
	a.mu.Unlock()
	if !ok {
		answer = reply{Status: http.StatusNotFound, Body: json.RawMessage(`{"error":"not found"}`)}
	}
	if answer.Hangup {
		panic(http.ErrAbortHandler)
	}
	if answer.Text != nil {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(answer.Status)
		_, _ = io.WriteString(w, *answer.Text)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(answer.Status)
	var body bytes.Buffer
	if len(answer.Body) > 0 {
		_ = json.Compact(&body, answer.Body)
	}
	_, _ = w.Write(body.Bytes())
}

// randomGUID is a guid the database or the console made up during a run.
var randomGUID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}`)

func normalize(s string) string {
	return randomGUID.ReplaceAllString(replay.Normalize(s), "<guid>")
}

// rows returns the rows of a query as the JSON Node's drivers gave:
// objects with the columns in order.
func rows(t *testing.T, db *store.DB, query string) string {
	t.Helper()
	res, err := db.Query(context.Background(), query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer res.Close()
	columns, _ := res.Columns()
	var out []string
	for res.Next() {
		cells := make([]jsbind.Cell, len(columns))
		dest := make([]any, len(columns))
		for i := range cells {
			dest[i] = &cells[i]
		}
		if err := res.Scan(dest...); err != nil {
			t.Fatal(err)
		}
		parts := make([]string, len(columns))
		for i, column := range columns {
			name, _ := json.Marshal(column)
			value, _ := cells[i].MarshalJSON()
			parts[i] = string(name) + ":" + string(value)
		}
		out = append(out, "{"+strings.Join(parts, ",")+"}")
	}
	return "[" + strings.Join(out, ",") + "]"
}

// TestNodeAnswers replays what the Node console's device routes answered
// with the real database adapter, on SQLite and PostgreSQL
// (testdata/node_*.json): lists, one device with what the console adds to
// it, groups and members, tags, every write, odd values of every JSON
// type, failures of the API server. The Go routes must answer the same,
// byte for byte, make the same calls to the API server and leave the same
// rows, except for the steps a bug fix changed (fixed_test.go): those
// must be the Go console's answers in testdata/node_<db>_fixed.json.
func TestNodeAnswers(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		file := "node_" + db.Dialect().String()
		raw, err := os.ReadFile(filepath.Join("testdata", file+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var rec recording
		if err := json.Unmarshal(raw, &rec); err != nil {
			t.Fatal(err)
		}
		recordFixed, fixes := recordingFixed(), fixesOf(file)
		var fixed map[string]fixedAnswer
		if !recordFixed {
			fixed = loadFixed(t, file)
		}
		answers := map[string]fixedAnswer{}
		names := make([]string, len(rec.Steps))
		api := &fakeAPI{table: rec.Table}
		w := routetest.New(t, routetest.Options{DB: db, API: api, Env: raisedLimits, Config: nodeLanguages})
		ctx := context.Background()
		for _, s := range rec.Seed {
			args := make([]any, len(s.Params))
			for i, p := range s.Params {
				args[i] = p
				if f, ok := p.(float64); ok && f == float64(int64(f)) {
					args[i] = int64(f)
				}
			}
			if _, err := db.Exec(ctx, s.SQL, args...); err != nil {
				t.Fatalf("seed %s: %v", s.SQL, err)
			}
		}
		agents := map[string]*routetest.Agent{}
		failed := 0
		for i, step := range rec.Steps {
			names[i] = step.Name
			key := stepKey(i, step.Name)
			_, isFixed := fixes[key]
			if isFixed && !recordFixed {
				f := fixed[key]
				step.Status, step.Answer, step.Rows, step.Extra.Calls, step.StatusOnly = f.Status, f.Answer, f.Rows, f.Calls, false
			}
			if step.SQL != "" && !strings.HasPrefix(step.SQL, "SELECT") {
				if _, err := db.Exec(ctx, step.SQL); err != nil {
					t.Fatalf("step %d %s: %v", i, step.Name, err)
				}
				continue
			}
			if step.SQL != "" {
				got := rows(t, db, step.SQL)
				if isFixed && recordFixed {
					answers[key] = fixedAnswer{Rows: normalize(got)}
					continue
				}
				if normalize(got) != normalize(step.Rows) {
					t.Errorf("step %d %s:\n node: %s\n   go: %s", i, step.Name, step.Rows, got)
				}
				continue
			}
			a := agents[step.Role]
			if a == nil {
				if step.Role == "signed-out" {
					a = w.SignedOut()
				} else {
					a = w.As(step.Role)
				}
				agents[step.Role] = a
			}
			api.step(step.API)
			body := ""
			if step.Body != nil {
				body = renamedMembers.Replace(*step.Body)
			}
			got := a.Do(step.Method, unitQuery.Replace(renamedPath(step.Path)), body, "Accept", "application/json")
			calls := api.taken()
			if isFixed && recordFixed {
				answers[key] = fixedAnswer{Status: got.Status, Answer: normalize(got.Body), Calls: normalizeAll(calls)}
				continue
			}
			// The formats standard: what the console reads from its own
			// tables has the API's times; what it passes on from the
			// stand-in API server is as that sent it, but a device's unset
			// created_at and last_online, which are null
			nodeAnswer := renamedMembers.Replace(metricNames(unsetDeviceTimes.ReplaceAllString(sincePrivacyRule(sinceFO1(step.Answer)), `"$1":null`)))
			same := got.Status == step.Status && (step.StatusOnly || normalize(got.Body) == normalize(nodeAnswer) ||
				normalize(got.Body) == normalize(storetest.SQLiteTimes(nodeAnswer))) &&
				normalize(strings.Join(calls, "\n")) == normalize(unitQuery.Replace(strings.Join(step.Extra.Calls, "\n")))
			if same {
				continue
			}
			if failed++; failed <= 30 {
				t.Errorf("step %d %s\n node: %d %s\n       calls %q\n   go: %d %s\n       calls %q", i, step.Name,
					step.Status, step.Answer, step.Extra.Calls, got.Status, got.Body, calls)
			}
		}
		if failed > 30 {
			t.Errorf("%d more steps differ", failed-30)
		}
		checkListed(t, file, names)
		if recordFixed {
			writeFixed(t, file, answers)
		}
	})
}

// raisedLimits are the rate limits of the test instances, so the replay
// is not throttled.
var raisedLimits = map[string]string{
	"RATE_LIMIT_MAX": "1000000", "PANEL_READ_RATE_LIMIT_MAX": "1000000", "WIDGET_RATE_LIMIT_MAX": "1000000",
}

// nodeLanguages gives the console the language files of the source tree.
func nodeLanguages(cfg *config.Config) {
	cfg.LangDir = filepath.Join("..", "..", "static", "files", "lang")
}

// sinceFO1 is an answer the Node console recorded as the console gives it
// since the language files have errors.forbidden (BUGS FO1): the
// sentence in place of the name of the text.
func sinceFO1(answer string) string {
	return strings.ReplaceAll(answer, `"error":"errors.forbidden"`, `"error":"You don't have access to this device."`)
}

// sincePrivacyRule is an answer the Node console recorded as the console
// gives it since a rule can set privacy mode and the device audit file:
// enable-privacy-mode, nd-audit-file and nd-audit-file-names follow
// enable-block-input in the rule's permission_keys.
func sincePrivacyRule(answer string) string {
	return strings.ReplaceAll(answer, `"enable-block-input"]`, `"enable-block-input","enable-privacy-mode","nd-audit-file","nd-audit-file-names"]`)
}
