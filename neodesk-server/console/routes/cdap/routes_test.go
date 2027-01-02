package cdap_test

import (
	"bytes"
	"encoding/json"
	"github.com/neo-stk/neodesk/neodesk-server/internal/noderoles"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/goapi"
	"github.com/neo-stk/neodesk/neodesk-server/console/goapipath"
	"github.com/neo-stk/neodesk/neodesk-server/console/goapipath/proxytest"
	"github.com/neo-stk/neodesk/neodesk-server/console/httpx"
	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
	"github.com/neo-stk/neodesk/neodesk-server/console/restart"
	"github.com/neo-stk/neodesk/neodesk-server/console/routes/cdap"
)

// vector is a proxytest vector with what the vectors of this group add:
// the restart transaction file after a request to the gateway switch.
type vector struct {
	proxytest.Vector
	State *string `json:"state"`
}

// The id of a transaction and its times are those of the run.
var (
	transactionID = regexp.MustCompile(`"id": ?"[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}"`)
	nowISO        = regexp.MustCompile(`"(createdAt|updatedAt|updated_at)": ?"20[0-9]{2}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{3}Z"`)
	restartTimes  = strings.NewReplacer(`"startedAt":`, `"started_at":`, `"updatedAt":`, `"updated_at":`)
)

func normalize(text string) string {
	text = transactionID.ReplaceAllString(text, `"id":"<id>"`)
	return nowISO.ReplaceAllString(text, `"$1":"<now>"`)
}

func describe(text *string) string {
	if text == nil {
		return "(no file)"
	}
	return normalize(*text)
}

// TestVectors replays what routes/cdap.routes.js of the Node console
// answered, asked the API server and wrote into the restart transaction
// file (testdata/vectors.json, see testdata/README.md).
func TestVectors(t *testing.T) {
	// Node's role table (internal/noderoles): the operator and viewer here
	// have the rights they had before the technician role was narrowed
	noderoles.Use(t)
	raw, err := os.ReadFile(filepath.Join("testdata", "vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var vectors []vector
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatal(err)
	}
	if len(vectors) < 1900 {
		t.Fatalf("%d vectors, the file should hold more than 1900", len(vectors))
	}

	dataDir := filepath.Join(t.TempDir(), "data")
	statePath := filepath.Join(dataDir, ".restart-transaction.json")
	// The device layer knows dev-1 and keeps it outside the scope of the
	// viewer and the operator
	scoped := withScope(t, nil)
	w := proxytest.NewWorld(t, func(d *kit.Deps) {
		d.Restart = restart.New(restart.Options{DataDir: dataDir, GoAPI: d.GoAPI})
		scoped(d)
	})

	failures, spelledDifferently, fixed := 0, 0, map[string]int{}
	for i, v := range vectors {
		for bug, changes := range fixes {
			if changes(&v) {
				fixed[bug]++
			}
		}
		// since 4.0.0 the switch answers its restart transaction as
		// restart_required, as the other settings that need a restart do
		v.Body = strings.Replace(v.Body, `"restart_required":true,"restartRequired":`, `"restart_required":`, 1)
		if v.Request.Method == "STATE" {
			if v.Request.Body == nil {
				if err := os.Remove(statePath); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				continue
			}
			if err := os.MkdirAll(dataDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(statePath, []byte(*v.Request.Body), 0o600); err != nil {
				t.Fatal(err)
			}
			continue
		}
		rec, calls := w.Do(v.Request, v.API)
		var problems []string
		if rec.Code != v.Status {
			problems = append(problems, "status "+strconv.Itoa(rec.Code)+", want "+strconv.Itoa(v.Status))
		}
		if got := rec.Header().Get("Content-Type"); got != v.Type {
			problems = append(problems, "Content-Type "+strconv.Quote(got)+", want "+strconv.Quote(v.Type))
		}
		// The switch's restart transaction names its times in snake_case
		// since 4.0.0
		nodeBody := v.Body
		if strings.HasPrefix(strings.ToLower(v.Request.Path), "/api/cdap/toggle") {
			nodeBody = restartTimes.Replace(nodeBody)
		}
		if got, want := normalize(rec.Body.String()), normalize(nodeBody); got != want {
			problems = append(problems, "body "+strconv.Quote(got)+"\n      want "+strconv.Quote(want))
		}
		if got, want := describeCalls(calls), describeCalls(v.Calls); got != want {
			problems = append(problems, "API calls "+got+"\n      want "+want)
		} else if len(calls) > 0 && calls[0].URL != v.Calls[0].URL {
			spelledDifferently++
		}
		if strings.HasPrefix(strings.ToLower(v.Request.Path), "/api/cdap/toggle") {
			var have *string
			if file, err := os.ReadFile(statePath); err == nil {
				text := string(file)
				have = &text
			}
			if describe(have) != describe(v.State) {
				problems = append(problems, "transaction file:\n"+describe(have)+"\n      want:\n"+describe(v.State))
			}
		}
		if len(problems) > 0 {
			failures++
			if failures <= 20 {
				body := ""
				if v.Request.Body != nil {
					body = " " + *v.Request.Body
				}
				api, _ := json.Marshal(v.API)
				t.Errorf("vector %d: %s %s%s (API answers %s):\n  %s", i, v.Request.Method, v.Request.Path, body, api, strings.Join(problems, "\n  "))
			}
		}
	}
	if failures > 20 {
		t.Errorf("%d of %d vectors differ; the first 20 are shown", failures, len(vectors))
	}
	// Only hand-made queries of the alerts route are spelled differently
	if spelledDifferently > 10 {
		t.Errorf("%d calls reached the API server in another spelling than the Node console's", spelledDifferently)
	}
	t.Logf("%d vectors, %d of them with a query for the API server spelled differently", len(vectors), spelledDifferently)
	for bug := range fixes {
		if fixed[bug] == 0 {
			t.Errorf("the fix of %s changes no vector", bug)
		}
		t.Logf("%d vectors changed by the fix of %s", fixed[bug], bug)
	}
}

// fixes are the changes a bug fix made on purpose to what the Node
// console answered. Each turns a vector it changes into the Go console's
// answer and reports that it did.
var fixes = map[string]func(v *vector) bool{
	// The routes of one device check the device scope after the sign-in
	// and the permission: a viewer's or an operator's request for dev-1
	// that Node let through is refused with 403 before the API server is
	// asked.
	"RC8": func(v *vector) bool {
		if !scopeRefuses(v) {
			return false
		}
		v.Status, v.Type, v.Body, v.Calls = 403, "application/json; charset=utf-8", `{"success":false,"error":"errors.forbidden"}`, nil
		return true
	},
	// A call the API server failed is answered with its status and its
	// body, 500 {"error": message} without an answer or with an empty one,
	// where Node answered 200 {"success":false, error}.
	"RC7": keepsTheAPIStatus,
	// The gateway switch joins the restart transaction before it saves:
	// where Node saved the setting and then failed to toggle, the console
	// reads the setting, is refused and saves nothing. A pending
	// transaction that is not the operator's is a 409.
	"RC4": func(v *vector) bool {
		if !strings.HasPrefix(strings.ToLower(v.Request.Path), "/api/cdap/toggle") || v.Body != `{"success":false,"error":"Failed to toggle CDAP"}` {
			return false
		}
		v.Calls = v.Calls[:1]
		if foreignPending(v.State, v.Request.Session.UserID) {
			v.Status = 409
		}
		return true
	},
	// A device ID the API client's path guard refuses ("." or "..", or
	// ".." inside it) is 400, where Node answered 200 with success false
	// (#724).
	"#724": func(v *vector) bool {
		if v.Status != 200 || !strings.HasPrefix(v.Request.Path, "/api/cdap/devices/") ||
			!strings.Contains(v.Body, `"success":false`) ||
			!strings.Contains(v.Body, "Invalid API path segment") && !strings.Contains(v.Body, "parent-directory segments") {
			return false
		}
		v.Status = 400
		return true
	},
	// The way back of the gateway switch is the setting's value when the
	// API server named it as text, else "N", never its whole answer.
	"RC5": returnsToText,
	// Reading the gateway needs View CDAP devices, as on the API server:
	// a server admin's read that Node let through is refused with the
	// permission's 403 before the API server is asked.
	"L393": func(v *vector) bool {
		session := v.Request.Session
		if session == nil || session.User.Role != "server_admin" || v.Request.Method != "GET" || v.Status != 200 {
			return false
		}
		v.Status, v.Type, v.Body, v.Calls = 403, "application/json; charset=utf-8", `{"success":false,"error":"Permission denied: cdap.view"}`, nil
		return true
	},
}

// scopeRefuses reports whether the console refuses a vector for the
// device scope (RC8): a viewer's or an operator's request for dev-1 that
// Node let through.
func scopeRefuses(v *vector) bool {
	session := v.Request.Session
	return session != nil && (session.User.Role == "viewer" || session.User.Role == "operator") &&
		v.Status != 401 && v.Status != 403 && deviceRoute.MatchString(v.Request.Path)
}

// keepsTheAPIStatus is the fix of RC7 on a vector of a gateway route
// whose call the API server failed: its status and body, or 500 with the
// call's message.
func keepsTheAPIStatus(v *vector) bool {
	if v.API == nil || len(v.Calls) == 0 || v.Status != 200 || scopeRefuses(v) ||
		strings.HasPrefix(strings.ToLower(v.Request.Path), "/api/cdap/toggle") ||
		(!v.API.Hang && v.API.Status >= 200 && v.API.Status < 300) {
		return false
	}
	var node struct {
		Success *bool  `json:"success"`
		Error   string `json:"error"`
	}
	if json.Unmarshal([]byte(v.Body), &node) != nil || node.Success == nil || *node.Success {
		return false
	}
	status := http.StatusInternalServerError
	var body any = goapipath.ErrorBody{Error: node.Error}
	if !v.API.Hang {
		status = v.API.Status
		var data any = v.API.Body
		if parsed, err := goapi.Parse([]byte(v.API.Body)); err == nil {
			data = parsed
		}
		if goapi.Truthy(data) {
			body = data
		}
	}
	rec := httptest.NewRecorder()
	goapipath.WriteJSON(rec, httptest.NewRequest(http.MethodGet, "/", nil), status, body)
	v.Status, v.Type, v.Body = status, rec.Header().Get("Content-Type"), rec.Body.String()
	return true
}

// returnsToText is the fix of RC5 on a transaction file: the gateway
// switch's way back is the "value" of the API server's answer when it is
// text, else "N". Node took the value when the answer had one, else the
// whole answer. A way back that an earlier change set stays.
func returnsToText(v *vector) bool {
	if v.State == nil || v.API == nil || !strings.HasPrefix(strings.ToLower(v.Request.Path), "/api/cdap/toggle") {
		return false
	}
	parsed, err := goapi.Parse([]byte(*v.State))
	state, isObject := parsed.(*goapi.Object)
	if err != nil || !isObject {
		return false
	}
	// The setting as the API server answered it: JSON, or the text itself
	var answer any = v.API.Body
	if read, err := goapi.Parse([]byte(v.API.Body)); err == nil {
		answer = read
	}
	nodeWay, goWay := answer, any("N")
	if o, isObject := answer.(*goapi.Object); isObject && o.Get("value") != nil {
		nodeWay = o.Get("value")
		if text, isText := nodeWay.(string); isText {
			goWay = text
		}
	}
	nodeText, _ := httpx.Marshal(goapipath.Plain(nodeWay))
	changes, _ := state.Get("changes").([]any)
	changed := false
	for _, item := range changes {
		entry, _ := item.(*goapi.Object)
		rollback, _ := entry.Get("rollback").(*goapi.Object)
		if entry.Get("key") != "cdap-enabled" || rollback == nil {
			continue
		}
		if stored, _ := httpx.Marshal(goapipath.Plain(rollback.Get("value"))); string(stored) == string(nodeText) && nodeWay != goWay {
			rollback.Set("value", goWay)
			changed = true
		}
	}
	if !changed {
		return false
	}
	compact, err := httpx.Marshal(goapipath.Plain(state))
	var text bytes.Buffer
	if err != nil || json.Indent(&text, compact, "", "  ") != nil {
		return false
	}
	rewritten := text.String()
	v.State = &rewritten
	return true
}

// foreignPending reports whether a transaction file holds a pending
// transaction that is not the account's: its userId is not the account's
// id as text.
func foreignPending(state *string, userID int64) bool {
	if state == nil {
		return false
	}
	var parsed struct {
		Phase  string `json:"phase"`
		UserID any    `json:"userId"`
	}
	if json.Unmarshal([]byte(*state), &parsed) != nil || parsed.Phase != "pending" {
		return false
	}
	owner, isText := parsed.UserID.(string)
	return !isText || owner != strconv.FormatInt(userID, 10)
}

// deviceRoute is the address of a route of the device dev-1.
var deviceRoute = regexp.MustCompile(`(?i)^/api/cdap/devices/dev-1(/(manifest|state|linked|command|link))?/?(\?.*)?$`)

var listIndex = regexp.MustCompile(`\[[0-9]+\]`)

// describeCalls writes the calls the API server got, with the query of
// each as the API server reads it. The client in package goapi spells two
// things differently from the Node console's client, which change nothing
// for the API server: it escapes a comma, and it writes a list that holds
// an object as name[] where the Node client wrote name[0].
func describeCalls(calls []proxytest.Call) string {
	out := make([]proxytest.Call, len(calls))
	for i, call := range calls {
		out[i] = call
		path, query, hasQuery := strings.Cut(call.URL, "?")
		if !hasQuery {
			continue
		}
		var pairs []string
		for _, pair := range strings.Split(query, "&") {
			name, value, _ := strings.Cut(pair, "=")
			name, _ = url.QueryUnescape(name)
			value, _ = url.QueryUnescape(value)
			pairs = append(pairs, strconv.Quote(listIndex.ReplaceAllString(name, "[]"))+"="+strconv.Quote(value))
		}
		out[i].URL = path + "?" + strings.Join(pairs, "&")
	}
	text, _ := json.Marshal(out)
	return string(text)
}

func TestRegisteredRoutes(t *testing.T) {
	d := &kit.Deps{Router: kit.NewRouter(), Log: kit.NewLogger("error", true)}
	cdap.Register(d)
	var got []string
	for _, route := range d.Router.Routes() {
		got = append(got, route.Method+" "+route.Path)
	}
	want := []string{
		"GET /api/cdap/status",
		"GET /api/cdap/devices",
		"GET /api/cdap/devices/{id}",
		"GET /api/cdap/devices/{id}/manifest",
		"GET /api/cdap/devices/{id}/state",
		"POST /api/cdap/devices/{id}/command",
		"POST /api/cdap/toggle",
		"GET /api/cdap/alerts",
		"GET /api/cdap/devices/{id}/linked",
		"POST /api/cdap/devices/{id}/link",
	}
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("registered routes:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
