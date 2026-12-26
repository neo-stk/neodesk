package neopbx_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

const base = "/api/integrations/neopbx"

// fakePBX stands in for NeoPBX's API: its users, extensions, the live
// call state and the call route, with one API token. The numbers come
// from the range Germany keeps for made-up numbers.
type fakePBX struct {
	*httptest.Server

	mu      sync.Mutex
	token   string
	calls   []map[string]string
	ringing bool
	// paths are the paths NeoPBX was asked for, in order
	paths []string
	// state, when set, is the whole live state; queues are the queues as
	// NeoPBX lists them and queueLive the live view of queue 5. Without
	// queues the token may not read them.
	state, queues, queueLive string
	// redirect, when set, answers every request with 302 to it
	redirect string
}

func newFakePBX(t *testing.T) *fakePBX {
	f := &fakePBX{token: "npt_test_token"}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.paths = append(f.paths, r.URL.Path)
		if f.redirect != "" {
			http.Redirect(w, r, f.redirect+r.URL.RequestURI(), http.StatusFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+f.token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		ok := func(status int, data string) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"success":true,"data":` + data + `}`))
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/users":
			ok(200, `{"items":[{"id":"7","email":"clara@fernhill.example"},{"id":"8","email":"other@fernhill.example"},`+
				`{"id":"9","email":"op@fernhill.example"}],"total":3,"limit":50,"offset":0}`)
		case "GET /api/extensions":
			ok(200, `{"items":[{"id":"3","number":"200","account_id":"7"},{"id":"4","number":"201","account_id":null},`+
				`{"id":"5","number":"202","account_id":"9"}],"total":3,"limit":200,"offset":0}`)
		case "POST /api/calls":
			var b map[string]string
			_ = json.NewDecoder(r.Body).Decode(&b)
			f.calls = append(f.calls, b)
			ok(http.StatusCreated, `{"id":"c-1"}`)
		case "GET /api/queues", "GET /api/queues/5/live":
			if f.queues == "" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			ok(200, map[bool]string{true: f.queueLive, false: f.queues}[strings.HasSuffix(r.URL.Path, "/live")])
		case "GET /api/call-control/state":
			if f.state != "" {
				ok(200, f.state)
				return
			}
			calls := `[]`
			if f.ringing {
				calls = `[{"id":"c-9","state":"ringing","direction":"inbound","from":{"extension":"","name":"","number":"+493023125700"},` +
					`"to":{"extension":"200","name":"Clara Fernhill","number":"200"},"started_at":"2026-12-06T11:00:00+01:00"},` +
					`{"id":"c-10","state":"ringing","direction":"inbound","from":{"extension":"","name":"","number":"+493023125701"},` +
					`"to":{"extension":"201","name":"","number":"201"},"started_at":"2026-12-06T10:00:01.000Z"}]`
			}
			ok(200, `{"connected":true,"calls":`+calls+`,"devices":[],"extensions":[]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakePBX) madeCalls() []map[string]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]string(nil), f.calls...)
}

// asked reports whether NeoPBX was asked for path.
func (f *fakePBX) asked(path string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, p := range f.paths {
		if p == path {
			return true
		}
	}
	return false
}

func (f *fakePBX) set(fn func(f *fakePBX)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func decode(t *testing.T, a routetest.Answer, into any) {
	t.Helper()
	if a.Status != http.StatusOK {
		t.Fatalf("status %d: %s", a.Status, a.Body)
	}
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal([]byte(a.Body), &env); err != nil {
		t.Fatalf("%s: %v", a.Body, err)
	}
	if err := json.Unmarshal(env.Data, into); err != nil {
		t.Fatalf("%s: %v", env.Data, err)
	}
}

// world is a console with people with phone numbers and their computers,
// and the fake NeoPBX, not linked yet.
func world(t *testing.T) (*routetest.World, *fakePBX) {
	t.Helper()
	return worldWith(t, nil)
}

// worldWith is world with role overrides.
func worldWith(t *testing.T, roles routetest.Overrides) (*routetest.World, *fakePBX) {
	t.Helper()
	db := storetest.Migrated(t)
	api := routetest.NewAPI()
	api.On("GET /api/peers", 200, `{"peers":[`+
		`{"id":"481516234","hostname":"VOGEL-LAPTOP","os":"Windows","user":"nora.vogel","live_online":true},`+
		`{"id":"481516235","hostname":"VOGEL-EMPFANG","os":"Windows","user":"NORA.VOGEL"},`+
		`{"id":"623142","hostname":"HARTMANN-PC","os":"Windows","user":"emil.hartmann"}]}`)
	api.On("GET /api/remote-targets?org_id=&include_disabled=true", 200, `{"targets":[]}`)
	o := routetest.Options{DB: db, API: api}
	if roles != nil {
		o.Roles = roles
	}
	w := routetest.New(t, o)
	w.Server.Deps().Integrations.UseGuard(&integrations.Guard{AllowLoopback: true})
	ctx := context.Background()
	for _, row := range [][]any{
		{101, "nora.vogel", "Nora", "Vogel", "nora.vogel@vogel-bau.example", "+49 30 23125700"},
		{102, "emil.hartmann", "Emil", "Hartmann", "emil@hartmann-stb.example", "030 23125701"},
		{103, "no.phone", "", "", "", ""},
	} {
		if _, err := db.Exec(ctx, `INSERT INTO users (id, username, password_hash, role, first_name, last_name, email, phone) VALUES (?, ?, 'x', 'viewer', ?, ?, ?, ?)`, row...); err != nil {
			t.Fatal(err)
		}
	}
	// The admin is the person who calls: its address is Clara's at NeoPBX
	if _, err := db.Exec(ctx, `UPDATE users SET email = 'clara@fernhill.example' WHERE username = 'e2e_admin'`); err != nil {
		t.Fatal(err)
	}
	return w, newFakePBX(t)
}

// link links the console to f; more adds members to the body, such as
// `,"match_email":true`.
func link(t *testing.T, w *routetest.World, f *fakePBX, more ...string) {
	t.Helper()
	a := w.As("admin").Do("PUT", base, `{"enabled":true,"url":"`+f.URL+`","token":"npt_test_token"`+strings.Join(more, "")+`}`)
	if a.Status != 200 {
		t.Fatalf("link: %d %s", a.Status, a.Body)
	}
}

func TestTheSettingsNeedServerConfigAndNeverShowTheToken(t *testing.T) {
	w, f := world(t)
	admin := w.As("admin")
	if a := w.As("operator").Do("GET", base, ""); a.Status != http.StatusForbidden {
		t.Errorf("operator reads the settings: %d", a.Status)
	}
	if a := w.As("operator").Do("PUT", base, `{"enabled":false}`); a.Status != http.StatusForbidden {
		t.Errorf("operator changes the settings: %d", a.Status)
	}
	if a := admin.Do("PUT", base, `{"enabled":true,"url":"`+f.URL+`"}`); a.Status != http.StatusBadRequest || !strings.Contains(a.Body, `"incomplete"`) {
		t.Errorf("on without a token: %d %s", a.Status, a.Body)
	}
	if a := admin.Do("PUT", base, `{"url":"ftp://pbx.example"}`); a.Status != http.StatusBadRequest || !strings.Contains(a.Body, `"address"`) {
		t.Errorf("an ftp address: %d %s", a.Status, a.Body)
	}
	link(t, w, f)
	a := admin.Do("GET", base, "")
	var v struct {
		Enabled  bool   `json:"enabled"`
		URL      string `json:"url"`
		TokenSet bool   `json:"token_set"`
	}
	decode(t, a, &v)
	if !v.Enabled || v.URL != f.URL || !v.TokenSet || strings.Contains(a.Body, "npt_test_token") {
		t.Errorf("settings %s", a.Body)
	}
	var stored string
	if err := w.DB.QueryRow(context.Background(), "SELECT value FROM settings WHERE key = 'neopbx_link'").Scan(&stored); err != nil || strings.Contains(stored, "npt_test_token") {
		t.Errorf("the stored token is not sealed: %v %s", err, stored)
	}
	// The mask keeps the token; another host drops it, so the link cannot stay on
	if a := admin.Do("PUT", base, `{"token":"********"}`); a.Status != 200 || !strings.Contains(a.Body, `"token_set":true`) {
		t.Errorf("the mask: %d %s", a.Status, a.Body)
	}
	if a := admin.Do("PUT", base, `{"url":"https://pbx.other.example"}`); a.Status != http.StatusBadRequest {
		t.Errorf("a new host keeps the token: %d %s", a.Status, a.Body)
	}
	if a := admin.Do("PUT", base, `{"url":"`+strings.Replace(f.URL, "http://", "https://", 1)+`","token":"********"}`); a.Status != http.StatusBadRequest {
		t.Errorf("another scheme keeps the token: %d %s", a.Status, a.Body)
	}
	if a := admin.Do("PUT", base, `{"enabled":false,"url":"https://pbx.other.example"}`); a.Status != 200 || !strings.Contains(a.Body, `"token_set":false`) {
		t.Errorf("a new host: %d %s", a.Status, a.Body)
	}
	found := false
	for _, row := range w.AuditRows() {
		if strings.Contains(row, "neopbx_link_changed") {
			found = true
			if strings.Contains(row, "npt_test_token") {
				t.Errorf("the audit entry holds the token: %s", row)
			}
		}
	}
	if !found {
		t.Errorf("no audit entry: %v", w.AuditRows())
	}
}

func TestTheTestSaysWhetherNeoPBXTakesTheToken(t *testing.T) {
	w, f := world(t)
	link(t, w, f)
	var res struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	decode(t, w.As("admin").Do("POST", base+"/test", "{}"), &res)
	if !res.OK {
		t.Errorf("test %+v", res)
	}
	f.set(func(f *fakePBX) { f.token = "npt_another" })
	decode(t, w.As("admin").Do("POST", base+"/test", "{}"), &res)
	if res.OK || res.Error != "sign_in" {
		t.Errorf("a refused token %+v", res)
	}
}

type contact struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Email   string `json:"email"`
	OpenURL string `json:"open_url"`
	Devices []struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		Online     bool   `json:"online"`
		ConnectURL string `json:"connect_url"`
	} `json:"devices"`
}

func TestContactsFindPeopleByTheirPhoneWithTheirComputers(t *testing.T) {
	w, _ := world(t)
	admin := w.As("admin")
	var page struct {
		Items []contact `json:"items"`
		Total int       `json:"total"`
	}
	decode(t, admin.Do("GET", base+"/contacts?number=%2B493023125700", ""), &page)
	if page.Total != 1 || page.Items[0].Name != "Nora Vogel" || page.Items[0].ID != "101" || !strings.HasSuffix(page.Items[0].OpenURL, "/users/101") {
		t.Fatalf("nora: %+v", page)
	}
	devs := page.Items[0].Devices
	if len(devs) != 2 || devs[0].Name != "VOGEL-LAPTOP" || !devs[0].Online || devs[1].Online ||
		!strings.HasSuffix(devs[0].ConnectURL, "/remote/481516234") {
		t.Errorf("nora's computers %+v", devs)
	}
	// A number written without its country matches
	decode(t, admin.Do("GET", base+"/contacts?number=%2B493023125701", ""), &page)
	if page.Total != 1 || page.Items[0].Name != "Emil Hartmann" || len(page.Items[0].Devices) != 1 {
		t.Errorf("emil: %+v", page)
	}
	// "(0)" after the country is not part of the number
	for _, spelling := range []string{"+49 (0) 30 23125700", "0049(0)30 23125700"} {
		if _, err := w.DB.Exec(context.Background(), `UPDATE users SET phone = ? WHERE id = 101`, spelling); err != nil {
			t.Fatal(err)
		}
		decode(t, admin.Do("GET", base+"/contacts?number=%2B493023125700", ""), &page)
		if page.Total != 1 || page.Items[0].ID != "101" {
			t.Errorf("nora as %s: %+v", spelling, page)
		}
	}
	decode(t, admin.Do("GET", base+"/contacts?number=%2B493023125799", ""), &page)
	if page.Total != 0 {
		t.Errorf("nobody: %+v", page)
	}
	decode(t, admin.Do("GET", base+"/contacts?q=hartm", ""), &page)
	if page.Total != 1 || page.Items[0].Email != "emil@hartmann-stb.example" {
		t.Errorf("search: %+v", page)
	}
	if a := admin.Do("GET", base+"/contacts?number=030", ""); a.Status != http.StatusBadRequest {
		t.Errorf("a number that is not E.164: %d", a.Status)
	}
	if a := admin.Do("GET", base+"/contacts", ""); a.Status != http.StatusBadRequest {
		t.Errorf("nothing to look for: %d", a.Status)
	}
	if a := w.SignedOut().Do("GET", base+"/contacts?number=%2B493023125700", ""); a.Status != http.StatusUnauthorized {
		t.Errorf("signed out: %d", a.Status)
	}
	// People are accounts: a viewer sees devices but not accounts
	if a := w.As("viewer").Do("GET", base+"/contacts?number=%2B493023125700", ""); a.Status != http.StatusForbidden {
		t.Errorf("viewer: %d %s", a.Status, a.Body)
	}
}

func TestClickToCallUsesThePersonsExtension(t *testing.T) {
	w, f := world(t)
	admin := w.As("admin")
	if a := admin.Do("POST", base+"/call", `{"number":"+49 30 23125700"}`); a.Status != http.StatusConflict || !strings.Contains(a.Body, `"off"`) {
		t.Errorf("without a link: %d %s", a.Status, a.Body)
	}
	link(t, w, f, `,"match_email":true`)
	var me struct {
		Enabled   bool   `json:"enabled"`
		Extension string `json:"extension"`
	}
	decode(t, admin.Do("GET", base+"/me", ""), &me)
	if !me.Enabled || me.Extension != "200" {
		t.Errorf("me %+v", me)
	}
	var started struct {
		CallID    string `json:"call_id"`
		Extension string `json:"extension"`
	}
	decode(t, admin.Do("POST", base+"/call", `{"number":"+49 30 23125700"}`), &started)
	if started.CallID != "c-1" || started.Extension != "200" {
		t.Errorf("started %+v", started)
	}
	if made := f.madeCalls(); len(made) != 1 || made[0]["extension_id"] != "3" || made[0]["number"] != "+493023125700" {
		t.Errorf("made %v", made)
	}
	if a := admin.Do("POST", base+"/call", `{"number":"+49 30 <script>"}`); a.Status != http.StatusBadRequest {
		t.Errorf("a number that does not read: %d", a.Status)
	}
	// An account NeoPBX does not know has no extension, until the settings name one
	op := w.As("operator")
	if a := op.Do("POST", base+"/call", `{"number":"+493023125700"}`); a.Status != http.StatusConflict || !strings.Contains(a.Body, `"no_extension"`) {
		t.Errorf("operator without an extension: %d %s", a.Status, a.Body)
	}
	operator := strconv.FormatInt(routetest.RoleIDs["operator"], 10)
	if a := admin.Do("PUT", base, `{"extensions":{"`+operator+`":"201"}}`); a.Status != 200 {
		t.Fatalf("extensions: %d %s", a.Status, a.Body)
	}
	decode(t, op.Do("POST", base+"/call", `{"number":"+49 (0) 30 23125700"}`), &started)
	if made := f.madeCalls(); len(made) != 2 || made[1]["number"] != "+493023125700" || made[1]["extension_id"] != "4" || started.Extension != "201" {
		t.Errorf("operator's call %v, %+v", made, started)
	}
	if a := admin.Do("PUT", base, `{"extensions":{"x":"201"}}`); a.Status != http.StatusBadRequest {
		t.Errorf("an extension for no account: %d", a.Status)
	}
	calls := 0
	for _, row := range w.AuditRows() {
		if strings.Contains(row, "neopbx_call_started") {
			calls++
		}
	}
	if calls != 2 {
		t.Errorf("audit entries of calls: %d in %v", calls, w.AuditRows())
	}
}

func TestAnIncomingCallShowsTheCallerAndTheirComputers(t *testing.T) {
	w, f := world(t)
	admin := w.As("admin")
	var page struct {
		Items []struct {
			CallID    string    `json:"call_id"`
			Number    string    `json:"number"`
			StartedAt string    `json:"started_at"`
			People    []contact `json:"people"`
		} `json:"items"`
	}
	decode(t, admin.Do("GET", base+"/incoming", ""), &page)
	if len(page.Items) != 0 {
		t.Errorf("without a link: %+v", page)
	}
	link(t, w, f, `,"match_email":true`)
	decode(t, admin.Do("GET", base+"/incoming", ""), &page)
	if len(page.Items) != 0 {
		t.Errorf("nothing rings: %+v", page)
	}
	f.set(func(f *fakePBX) { f.ringing = true })
	// A save forgets the shared state at once
	if a := admin.Do("PUT", base, `{"enabled":true}`); a.Status != 200 {
		t.Fatal(a.Body)
	}
	decode(t, admin.Do("GET", base+"/incoming", ""), &page)
	if len(page.Items) != 1 || page.Items[0].CallID != "c-9" || page.Items[0].Number != "+493023125700" {
		t.Fatalf("ringing at 200: %+v", page)
	}
	// NeoPBX's time in another offset comes back in UTC with milliseconds
	if got := page.Items[0].StartedAt; got != "2026-12-06T10:00:00.000Z" {
		t.Errorf("started_at %q", got)
	}
	if p := page.Items[0].People; len(p) != 1 || p[0].Name != "Nora Vogel" || len(p[0].Devices) != 2 {
		t.Errorf("the caller %+v", p)
	}
}

// TestAnIncomingCallShowsWhereverThePhonesRing: a call to a ring group, a
// menu, a call flow or a queue names no extension it was sent to (#947).
// The admin's extension is 200 (id 3) with the devices 31 and 32.
func TestAnIncomingCallShowsWhereverThePhonesRing(t *testing.T) {
	const outside = `"from":{"extension_id":"","extension":"","number":"+493023125700"},"started_at":"2026-12-06T10:00:00.000Z"`
	const devices = `"devices":[{"id":"31","extension_id":"3"},{"id":"32","extension_id":"3"},{"id":"41","extension_id":"4"}]`
	state := func(calls string) string { return `{"connected":true,"calls":[` + calls + `],` + devices + `}` }
	const queues = `{"items":[{"id":"4","live":{"waiting":1,"agents":{"ringing":0}}},{"id":"5","live":{"waiting":2,"agents":{"ringing":1}}},{"id":"6","live":null}],"total":3}`
	queued := state(`{"id":"c-1","state":"routing","direction":"inbound","to":{"number":"+493023125000"},"ringing_device_ids":[],"from":{"number":"+493023125799"},"started_at":"2026-12-06T09:59:00.000Z"},` +
		`{"id":"c-2","state":"routing","direction":"inbound","to":{"number":"+493023125000"},"ringing_device_ids":[],` + outside + `}`)
	live := func(ext string) string {
		return `{"callers":[{"number":"+493023125799","ringing_extension_ids":[]},{"number":"+493023125700","ringing_extension_ids":["` + ext + `"]}]}`
	}
	for _, c := range []struct {
		name, state, queues, queueLive, want string
	}{
		{name: "ring group", want: "c-1",
			state: state(`{"id":"c-1","state":"ringing","direction":"inbound","to":{"extension":"","number":"+493023125000"},"ringing_device_ids":["41","32"],` + outside + `}`)},
		{name: "someone else's phone",
			state: state(`{"id":"c-1","state":"ringing","direction":"inbound","to":{"extension":"","number":"+493023125000"},"ringing_device_ids":["41"],` + outside + `}`)},
		{name: "one's own click to call",
			state: state(`{"id":"c-1","state":"ringing","direction":"internal","from":{"extension_id":"3","extension":"200"},"to":{"number":"+493023125700"},"ringing_device_ids":["31"],"started_at":"2026-12-06T10:00:00.000Z"}`)},
		{name: "queue", want: "c-2", state: queued, queues: queues, queueLive: live("3")},
		{name: "queue ringing another agent", state: queued, queues: queues, queueLive: live("4")},
		{name: "queue without queue.view", state: queued},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, f := world(t)
			link(t, w, f, `,"match_email":true`)
			f.set(func(f *fakePBX) { f.state, f.queues, f.queueLive = c.state, c.queues, c.queueLive })
			var page struct {
				Items []struct {
					CallID string `json:"call_id"`
					Number string `json:"number"`
				} `json:"items"`
			}
			decode(t, w.As("admin").Do("GET", base+"/incoming", ""), &page)
			got := ""
			for _, it := range page.Items {
				got += it.CallID
				if it.Number != "+493023125700" {
					t.Errorf("number %q", it.Number)
				}
			}
			if got != c.want {
				t.Errorf("calls %q, want %q", got, c.want)
			}
		})
	}
}

type meAnswer struct {
	Enabled   bool   `json:"enabled"`
	Extension string `json:"extension"`
	Error     string `json:"error"`
}

func meOf(t *testing.T, a *routetest.Agent) meAnswer {
	t.Helper()
	var me meAnswer
	decode(t, a.Do("GET", base+"/me", ""), &me)
	return me
}

// forget makes the console forget the extensions it remembers: every save
// of the settings does.
func forget(t *testing.T, w *routetest.World) {
	t.Helper()
	if a := w.As("admin").Do("PUT", base, `{}`); a.Status != 200 {
		t.Fatalf("save: %d %s", a.Status, a.Body)
	}
}

func TestEmailMatchingIsOffUntilAnAdminSwitchesItOn(t *testing.T) {
	w, f := world(t)
	admin := w.As("admin")
	link(t, w, f)
	var v struct {
		MatchEmail bool `json:"match_email"`
	}
	decode(t, admin.Do("GET", base, ""), &v)
	if v.MatchEmail {
		t.Errorf("matching by e-mail is on by default")
	}
	// The admin's address is Clara's at NeoPBX, but that gives no extension
	if me := meOf(t, admin); me.Extension != "" || me.Error != "no_extension" {
		t.Errorf("me with matching off %+v", me)
	}
	if a := admin.Do("POST", base+"/call", `{"number":"+493023125700"}`); a.Status != http.StatusConflict || !strings.Contains(a.Body, `"no_extension"`) {
		t.Errorf("a call with matching off: %d %s", a.Status, a.Body)
	}
	if f.asked("/api/users") || len(f.madeCalls()) != 0 {
		t.Errorf("NeoPBX was asked for accounts or calls: %v", f.paths)
	}
	if a := w.As("operator").Do("PUT", base, `{"match_email":true}`); a.Status != http.StatusForbidden {
		t.Errorf("operator switches matching on: %d", a.Status)
	}
	a := admin.Do("PUT", base, `{"match_email":true}`)
	if a.Status != 200 || !strings.Contains(a.Body, `"match_email":true`) {
		t.Fatalf("switch on: %d %s", a.Status, a.Body)
	}
	if me := meOf(t, admin); me.Extension != "200" {
		t.Errorf("me with matching on %+v", me)
	}
	found := false
	for _, row := range w.AuditRows() {
		if strings.HasPrefix(row, "neopbx_link_changed|") && strings.Contains(row, "e-mail matching on") {
			found = true
		}
	}
	if !found {
		t.Errorf("no audit entry for the switch: %v", w.AuditRows())
	}
}

func TestEmailMatchingNeedsTheOnlyEnabledAccountWithTheAddress(t *testing.T) {
	w, f := world(t)
	admin := w.As("admin")
	link(t, w, f, `,"match_email":true`)
	ctx := context.Background()
	if _, err := w.DB.Exec(ctx, `INSERT INTO users (id, username, password_hash, role, email) VALUES (104, 'clara.twin', 'x', 'viewer', ' Clara@Fernhill.example')`); err != nil {
		t.Fatal(err)
	}
	if me := meOf(t, admin); me.Extension != "" || me.Error != "no_extension" {
		t.Errorf("two accounts with the address %+v", me)
	}
	if _, err := w.DB.Exec(ctx, `UPDATE users SET disabled = 1 WHERE id = 104`); err != nil {
		t.Fatal(err)
	}
	forget(t, w)
	if me := meOf(t, admin); me.Extension != "200" {
		t.Errorf("the other account is disabled %+v", me)
	}
}

// A failure of the console's own database is no unreachable NeoPBX.
func TestADatabaseFailureIsAServerError(t *testing.T) {
	w, f := world(t)
	admin := w.As("admin")
	link(t, w, f, `,"match_email":true`)
	if _, err := w.DB.Exec(context.Background(), `ALTER TABLE audit_log RENAME COLUMN target_user_id TO gone`); err != nil {
		t.Fatal(err)
	}
	for _, a := range []routetest.Answer{admin.Do("GET", base+"/me", ""), admin.Do("POST", base+"/call", `{"number":"+493023125700"}`), admin.Do("GET", base+"/incoming", "")} {
		if a.Status != http.StatusInternalServerError || strings.Contains(a.Body, "unreachable") {
			t.Errorf("%d %s", a.Status, a.Body)
		}
	}
}

func TestEmailMatchingSkipsAnAddressSetWithoutConfirmation(t *testing.T) {
	w, f := world(t)
	link(t, w, f, `,"match_email":true`)
	// The console sends no mail, so the admin's change takes effect unconfirmed
	if a := w.As("admin").Do("PATCH", "/api/users/5", `{"email":"op@fernhill.example"}`); a.Status != 200 {
		t.Fatalf("change the address: %d %s", a.Status, a.Body)
	}
	op := w.As("operator")
	if me := meOf(t, op); me.Extension != "" || me.Error != "no_extension" {
		t.Errorf("an unconfirmed address %+v", me)
	}
	// Changing only the case proves nothing either
	if a := w.As("admin").Do("PATCH", "/api/users/5", `{"email":"OP@fernhill.example"}`); a.Status != 200 {
		t.Fatalf("change the case: %d %s", a.Status, a.Body)
	}
	forget(t, w)
	if me := meOf(t, w.As("operator")); me.Extension != "" {
		t.Errorf("an unconfirmed address in another case %+v", me)
	}
	// The owner confirms the address
	if err := w.Server.Deps().Audit.WriteAbout(context.Background(), 5, 5, "email_changed",
		"Confirmed the new email address of user e2e_operator: OP@fernhill.example (was op@fernhill.example)", "127.0.0.1"); err != nil {
		t.Fatal(err)
	}
	forget(t, w)
	if me := meOf(t, w.As("operator")); me.Extension != "202" {
		t.Errorf("a confirmed address %+v", me)
	}
}

// apiToken makes an API token of the admin; body is the token's kind.
func apiToken(t *testing.T, w *routetest.World, body string) string {
	t.Helper()
	a := w.As("admin").Do("POST", "/api/panel/api-tokens", `{"name":"neopbx",`+body+`,"expires_in_days":1}`)
	if a.Status != http.StatusCreated {
		t.Fatalf("token: %d %s", a.Status, a.Body)
	}
	var out struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(a.Body), &out); err != nil || out.Data.Token == "" {
		t.Fatalf("token: %v %s", err, a.Body)
	}
	return out.Data.Token
}

func TestACallNeedsATokenWithFullAccess(t *testing.T) {
	w, f := world(t)
	link(t, w, f, `,"match_email":true`)
	lookup := apiToken(t, w, `"permissions":["device.view","user.view"],"read_only":false`)
	out := w.SignedOut()
	// The lookup provider's token finds people
	if a := out.Do("GET", base+"/contacts?number=%2B493023125700", "", "Authorization", "Bearer "+lookup); a.Status != 200 {
		t.Errorf("lookup with its token: %d %s", a.Status, a.Body)
	}
	a := out.Do("POST", base+"/call", `{"number":"+493023125700"}`, "Authorization", "Bearer "+lookup)
	if a.Status != http.StatusForbidden || !strings.Contains(a.Body, `"token_not_full"`) {
		t.Errorf("a call with a token of chosen permissions: %d %s", a.Status, a.Body)
	}
	if made := f.madeCalls(); len(made) != 0 {
		t.Errorf("NeoPBX was asked to call: %v", made)
	}
	full := apiToken(t, w, `"full":true,"read_only":false`)
	var started struct {
		CallID string `json:"call_id"`
	}
	decode(t, out.Do("POST", base+"/call", `{"number":"+493023125700"}`, "Authorization", "Bearer "+full), &started)
	if started.CallID != "c-1" || len(f.madeCalls()) != 1 {
		t.Errorf("a call with a full token %+v %v", started, f.madeCalls())
	}
}

func TestContactsListOnlyTheComputersTheAccountMaySee(t *testing.T) {
	w, _ := worldWith(t, routetest.Overrides{"operator": {"user.view": true, "device.view": true}})
	ctx := context.Background()
	// One of Nora's computers is in a group only the viewer may open
	for _, q := range []string{
		`INSERT INTO device_groups (guid, name, note, team_id, source_type, tag_filter) VALUES ('g-front', 'Front desk', '', '', 'manual', '')`,
		`INSERT INTO device_group_members (device_group_id, peer_id) SELECT id, '481516235' FROM device_groups WHERE guid = 'g-front'`,
		`INSERT INTO device_group_user_access (device_group_id, user_id) SELECT id, 6 FROM device_groups WHERE guid = 'g-front'`,
	} {
		if _, err := w.DB.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	var page struct {
		Items []contact `json:"items"`
	}
	decode(t, w.As("operator").Do("GET", base+"/contacts?number=%2B493023125700", ""), &page)
	if len(page.Items) != 1 || len(page.Items[0].Devices) != 1 || page.Items[0].Devices[0].ID != "481516234" {
		t.Errorf("the operator's view of nora %+v", page)
	}
	decode(t, w.As("admin").Do("GET", base+"/contacts?number=%2B493023125700", ""), &page)
	if len(page.Items) != 1 || len(page.Items[0].Devices) != 2 {
		t.Errorf("the admin's view of nora %+v", page)
	}
}

func TestContactsLeaveOutDisabledAccounts(t *testing.T) {
	w, _ := world(t)
	if _, err := w.DB.Exec(context.Background(), `INSERT INTO users (id, username, password_hash, role, first_name, last_name, phone, disabled) VALUES (104, 'nora.old', 'x', 'viewer', 'Nora', 'Alt', '+49 30 23125700', 1)`); err != nil {
		t.Fatal(err)
	}
	var page struct {
		Items []contact `json:"items"`
		Total int       `json:"total"`
	}
	decode(t, w.As("admin").Do("GET", base+"/contacts?number=%2B493023125700", ""), &page)
	if page.Total != 1 || page.Items[0].ID != "101" {
		t.Errorf("a disabled account is listed: %+v", page)
	}
	decode(t, w.As("admin").Do("GET", base+"/contacts?q=nora", ""), &page)
	if page.Total != 1 || page.Items[0].ID != "101" {
		t.Errorf("a disabled account is found by text: %+v", page)
	}
}

func TestTheIncomingNoticeNamesPeopleOnlyToWhoMaySeeThem(t *testing.T) {
	w, f := world(t)
	viewer := strconv.FormatInt(routetest.RoleIDs["viewer"], 10)
	link(t, w, f, `,"extensions":{"`+viewer+`":"200"}`)
	f.set(func(f *fakePBX) { f.ringing = true })
	forget(t, w)
	var page struct {
		Items []struct {
			CallID string            `json:"call_id"`
			People []json.RawMessage `json:"people"`
		} `json:"items"`
	}
	// A viewer sees devices but not accounts
	a := w.As("viewer").Do("GET", base+"/incoming", "")
	decode(t, a, &page)
	if len(page.Items) != 1 || page.Items[0].CallID != "c-9" || page.Items[0].People == nil || len(page.Items[0].People) != 0 {
		t.Errorf("the viewer's notice: %s", a.Body)
	}
}

func TestTheTokenFollowsNoRedirect(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true,"data":{"items":[],"total":0}}`))
	}))
	t.Cleanup(other.Close)
	w, f := world(t)
	link(t, w, f)
	f.set(func(f *fakePBX) { f.redirect = other.URL })
	var res struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	decode(t, w.As("admin").Do("POST", base+"/test", "{}"), &res)
	if res.OK || res.Error != "refused" {
		t.Errorf("a redirect: %+v", res)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 0 {
		t.Errorf("the redirect was followed, with %q", seen)
	}
}
