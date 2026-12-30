package network

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/kit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/middleware"
	"github.com/neodeskapp/neodesk/neodesk-server/console/netmonitor"
	"github.com/neodeskapp/neodesk/neodesk-server/console/session"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// The accounts of the tests, as in the recordings (testdata/README.md),
// but olga: the recordings' operator, who read and checked the targets
// with device.view and device.connect. Reading them asks metrics.view
// since technicians lost Network monitoring (console menus M8), so olga
// is a global admin here, who holds both and no server.config; otto is
// an operator as the role is now.
var accounts = map[string]session.User{
	"root": {ID: 1, Username: "root", Role: "super_admin"},
	"adm":  {ID: 2, Username: "adm", Role: "admin"},
	"sara": {ID: 3, Username: "sara", Role: "server_admin"},
	"gabi": {ID: 4, Username: "gabi", Role: "global_admin"},
	"olga": {ID: 5, Username: "olga", Role: "global_admin"},
	"otto": {ID: 9, Username: "otto", Role: "operator"},
	"vera": {ID: 6, Username: "vera", Role: "viewer"},
	"gus":  {ID: 7, Username: "gus", Role: "guest_issuer"},
	"paul": {ID: 8, Username: "paul", Role: "pro"},
}

// names answers lookups from the table of the recording: a list of
// addresses for a name, or an object for a name whose lookup fails.
type names map[string]json.RawMessage

func (n names) LookupIPAddr(_ context.Context, host string) ([]net.IPAddr, error) {
	var addresses []string
	raw, ok := n[host]
	if ok && json.Unmarshal(raw, &addresses) != nil {
		again := strings.Contains(string(raw), "EAI_AGAIN")
		return nil, &net.DNSError{Err: "lookup failed", Name: host, IsTemporary: again, IsNotFound: !again}
	}
	if !ok {
		return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
	}
	out := make([]net.IPAddr, len(addresses))
	for i, a := range addresses {
		out[i] = net.IPAddr{IP: net.ParseIP(a)}
	}
	return out, nil
}

// nothingListens is a dialer on a machine where no port is open.
type nothingListens struct{}

func (nothingListens) DialContext(_ context.Context, network, _ string) (net.Conn, error) {
	return nil, &net.OpError{Op: "dial", Net: network, Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
}

// noPing is the ping command of a machine that has none.
func noPing(context.Context, string, ...string) ([]byte, int, error) {
	return nil, -1, errors.New("spawn ping ENOENT")
}

// runNow starts a job at once and stops it with the test.
type runNow struct {
	t *testing.T
}

func (j runNow) Add(_ string, run func(ctx context.Context)) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx)
	}()
	j.t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			j.t.Error("the monitor's job did not end with its context")
		}
	})
}

// world is the group on a router with sessions on a test database, on a
// machine without open ports and without a ping command.
type world struct {
	t       *testing.T
	db      *store.DB
	handler http.Handler
	monitor *netmonitor.Monitor
	mu      sync.Mutex
	cookies map[string]string
	// pinged are the arguments the ping command was called with.
	pinged []string
	// before is how many checks were stored when the monitor was last
	// started (settle).
	before int
}

func newWorld(t *testing.T, db *store.DB, table names) *world {
	t.Helper()
	return newWorldDialing(t, db, table, nothingListens{})
}

// newWorldDialing is newWorld with the checks' connections on dialer.
func newWorldDialing(t *testing.T, db *store.DB, table names, dialer netmonitor.Dialer) *world {
	t.Helper()
	w := &world{t: t, db: db, cookies: map[string]string{}}
	sessions, err := session.New(context.Background(), session.Options{DB: db, Secret: "network-test-secret-0123456789abcdef0123456789"})
	if err != nil {
		t.Fatal(err)
	}
	no := false
	w.monitor = netmonitor.New(netmonitor.Options{Store: db, Resolver: table, Dialer: dialer, Windows: &no,
		Ping: func(ctx context.Context, name string, args ...string) ([]byte, int, error) {
			w.mu.Lock()
			w.pinged = append(w.pinged, strings.Join(args, " "))
			w.mu.Unlock()
			return noPing(ctx, name, args...)
		},
	})
	d := &kit.Deps{Router: kit.NewRouter(), Store: db, Sessions: sessions, Log: kit.NewLogger("error", true), Jobs: runNow{t: t}}
	register(d.At("/api/network"), w.monitor)
	d.Router.Get("/signin/{name}", func(rw http.ResponseWriter, r *http.Request) {
		s := kit.Session(r)
		if err := s.Regenerate(); err != nil {
			t.Error(err)
		}
		if _, err := s.Establish(accounts[r.PathValue("name")], session.Meta{}); err != nil {
			t.Error(err)
		}
	})
	routes := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if !d.Router.Serve(rw, kit.Begin(r, httpx.TrustProxy{}, nil)) {
			http.NotFound(rw, r)
		}
	})
	w.handler = middleware.Bodies(middleware.BodyOptions{})(sessions.Middleware(middleware.RequireJSON()(routes)))
	return w
}

// do sends a request as the account ("" for signed out). hasBody is false
// for a request without a body; contentType "" means JSON.
func (w *world) do(as, method, target string, body *string, contentType string) *httptest.ResponseRecorder {
	w.t.Helper()
	if method == "POST" && target == "/api/network/monitor/start" {
		w.before = w.checks()
	}
	if as != "" && w.cookies[as] == "" {
		rec := httptest.NewRecorder()
		w.handler.ServeHTTP(rec, httptest.NewRequest("GET", "/signin/"+as, nil))
		pair, _, _ := strings.Cut(rec.Header().Get("Set-Cookie"), ";")
		if !strings.Contains(pair, "=") {
			w.t.Fatalf("sign in as %s set the cookie %q", as, pair)
		}
		w.cookies[as] = pair
	}
	var r *http.Request
	if body != nil {
		r = httptest.NewRequest(method, target, strings.NewReader(*body))
		if contentType == "" {
			contentType = "application/json"
		}
		r.Header.Set("Content-Type", contentType)
	} else {
		r = httptest.NewRequest(method, target, nil)
	}
	if as != "" {
		r.Header.Set("Cookie", w.cookies[as])
	}
	rec := httptest.NewRecorder()
	w.handler.ServeHTTP(rec, r)
	return rec
}

// checks counts the stored checks.
func (w *world) checks() int {
	w.t.Helper()
	var n int
	if err := w.db.QueryRow(context.Background(), "SELECT COUNT(*) FROM network_checks").Scan(&n); err != nil {
		w.t.Fatal(err)
	}
	return n
}

// settle waits until the poll of a monitor just started has stored its
// last check. The poll begins some time after the start's answer, and can
// be over before this is called.
func (w *world) settle() {
	w.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if w.checks() > w.before && !w.monitor.PollInFlight() {
			return
		}
	}
	w.t.Fatal("the monitor's poll does not come to an end")
}

// pollEnded waits until no poll is under way. A poll that began before the
// monitor was stopped still finishes, and would check the targets the next
// steps make. After a stop no other poll begins.
func (w *world) pollEnded() {
	w.t.Helper()
	for deadline := time.Now().Add(20 * time.Second); w.monitor.PollInFlight(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			w.t.Fatal("the stopped monitor's poll does not come to an end")
		}
	}
}

// step is one line of testdata/routes.<database>.json: a request to the
// Node console's routes and what they answered (testdata/README.md).
type step struct {
	DNS      names   `json:"dns"`
	Name     string  `json:"name"`
	As       *string `json:"as"`
	Method   string  `json:"method"`
	Path     string  `json:"path"`
	Body     *string `json:"body"`
	BodyType string  `json:"bodyType"`
	Status   int     `json:"status"`
	Type     string  `json:"type"`
	Text     string  `json:"text"`
}

// The recorder pointed the checks at 0.0.0.0, which the guard refuses
// since BUGS.md SC3. The replay moves those steps to standIn, a public
// address of the documentation range, which the guard lets through for
// every account (a private one only for an account with server.config,
// #596), where nothing listens either.
const standIn = "192.0.2.9"

var thisNetwork = regexp.MustCompile(`(^|[^0-9.])0\.0\.0\.0([^0-9.]|$)`)

// moveToStandIn replaces 0.0.0.0 in a line of the steps by standIn.
func moveToStandIn(line string) string {
	for range 2 {
		// Twice, because two addresses in a row share the character between them
		line = thisNetwork.ReplaceAllString(line, "${1}"+standIn+"${2}")
	}
	return line
}

func readSteps(t *testing.T, file string) (names, []step) {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var steps []step
	lines := bufio.NewScanner(f)
	lines.Buffer(make([]byte, 1<<20), 1<<26)
	for lines.Scan() {
		var s step
		if err := json.Unmarshal([]byte(moveToStandIn(lines.Text())), &s); err != nil {
			t.Fatal(err)
		}
		steps = append(steps, s)
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	if len(steps) < 700 || steps[0].DNS == nil {
		t.Fatalf("%s: %d lines, want the table of names and more than 700 steps", file, len(steps))
	}
	return steps[0].DNS, steps[1:]
}

var times = regexp.MustCompile(`\d{4}-\d\d-\d\d[ T]\d\d:\d\d:\d\d(\.\d{3}Z)?`)

// maskTimes replaces every time by a word that keeps its form.
func maskTimes(text string) string {
	return times.ReplaceAllStringFunc(text, func(m string) string {
		if strings.HasSuffix(m, "Z") {
			return "<iso time>"
		}
		return "<time>"
	})
}

// orderSameNames puts neighbours with the same name in a list of targets
// into the order of their ids, and leaves every other byte as it is.
// Node ordered the list by name only, so PostgreSQL gave it targets of one
// name in the order it found them; the routes order them by id (NM12).
func orderSameNames(text string) string {
	var list []json.RawMessage
	if !strings.HasPrefix(text, "[{") || json.Unmarshal([]byte(text), &list) != nil {
		return text
	}
	type key struct {
		ID   int64   `json:"id"`
		Name *string `json:"name"`
	}
	keys := make([]key, len(list))
	for i, raw := range list {
		if json.Unmarshal(raw, &keys[i]) != nil || keys[i].Name == nil {
			return text
		}
	}
	join := func(from, to int) string {
		parts := make([]string, 0, to-from)
		for _, raw := range list[from:to] {
			parts = append(parts, string(raw))
		}
		return strings.Join(parts, ",")
	}
	for from := 0; from < len(list); {
		to := from + 1
		for to < len(list) && *keys[to].Name == *keys[from].Name {
			to++
		}
		if to-from > 1 {
			before := join(from, to)
			run, runKeys := list[from:to], keys[from:to]
			for i := 1; i < len(run); i++ {
				for j := i; j > 0 && runKeys[j].ID < runKeys[j-1].ID; j-- {
					run[j], run[j-1] = run[j-1], run[j]
					runKeys[j], runKeys[j-1] = runKeys[j-1], runKeys[j]
				}
			}
			text = strings.Replace(text, before, join(from, to), 1)
		}
		from = to
	}
	return text
}

func TestOrderSameNames(t *testing.T) {
	a, b, c := `{"id":23,"name":"{}","x":1}`, `{"id":15,"name":"{}","x":2}`, `{"id":4,"name":"z"}`
	if got, want := orderSameNames("["+a+","+b+","+c+"]"), "["+b+","+a+","+c+"]"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
	// Another order of names stays a difference
	if in := "[" + c + "," + a + "]"; orderSameNames(in) != in {
		t.Errorf("%s was changed", in)
	}
	if in := `{"error":"x"}`; orderSameNames(in) != in {
		t.Errorf("%s was changed", in)
	}
}

// stepDifferences are the steps the Go routes answer otherwise than the
// Node console on purpose, with the row of BUGS.md that says why. A step
// with sameAs answers what Node answered that step.
const deniedMetrics = `{"success":false,"error":"Permission denied: metrics.view"}`

var stepDifferences = map[string]struct {
	status       int
	text, sameAs string
}{
	// #596: the quick tools reach private networks only for an account
	// with server.config. The recording's olga has none, so the
	// guard refuses her the private names and addresses; the same steps
	// as an administrator answer what Node did (TestQuickToolsPrivateTargets)
	// Technician role (console menus M8): the targets, their history, the
	// stats and the monitor are read with metrics.view, and only an
	// account that reads the targets checks one; guest issuers and pro
	// accounts have no metrics.view
	"gus lists":              {status: 403, text: deniedMetrics},
	"gus reads one":          {status: 403, text: deniedMetrics},
	"gus reads history":      {status: 403, text: deniedMetrics},
	"gus reads stats":        {status: 403, text: deniedMetrics},
	"gus reads the monitor":  {status: 403, text: deniedMetrics},
	"gus checks":             {status: 403, text: deniedMetrics},
	"paul lists":             {status: 403, text: deniedMetrics},
	"paul reads one":         {status: 403, text: deniedMetrics},
	"paul reads history":     {status: 403, text: deniedMetrics},
	"paul reads stats":       {status: 403, text: deniedMetrics},
	"paul reads the monitor": {status: 403, text: deniedMetrics},
	"paul checks":            {status: 403, text: deniedMetrics},
	"ping: a private name":   {status: 200, text: `{"host":"internal.corp","success":false,"rtt_ms":null,"error":"Hostname internal.corp resolves to blocked address 10.1.2.3"}`},
	"resolve: 10.255.255.1":  {status: 500, text: `{"error":"Blocked IP address: 10.255.255.1"}`},
	"resolve: FD00::1":       {status: 500, text: `{"error":"Blocked IP address: fd00::1"}`},
	"resolve: internal.corp": {status: 500, text: `{"error":"Hostname internal.corp resolves to blocked address 10.1.2.3"}`},
	// NM13: the history's limit is a whole number from 1 written in digits,
	// given once and held at 500, and the list's check_type one text;
	// anything else is 400 on both databases. A limit too large for the
	// databases lists every check, as one that names none
	"history ?limit=0":                                   {status: 400, text: invalidLimit},
	"history ?limit=-1":                                  {status: 400, text: invalidLimit},
	"history ?limit=all":                                 {status: 400, text: invalidLimit},
	"history ?limit=2.9":                                 {status: 400, text: invalidLimit},
	"history ?limit=%202":                                {status: 400, text: invalidLimit},
	"history ?limit=2&limit=5":                           {status: 400, text: invalidLimit},
	"history ?limit[]=4":                                 {status: 400, text: invalidLimit},
	"history ?limit[a]=4":                                {status: 400, text: invalidLimit},
	"history ?limit=1e1":                                 {status: 400, text: invalidLimit},
	"history ?limit=99999999999999999999":                {sameAs: "history ?to=2999-01-01"},
	"list ?check_type=tcp&check_type=http":               {status: 400, text: invalidCheckTypeFilter},
	"list ?check_type[]=tcp":                             {status: 400, text: invalidCheckTypeFilter},
	"list ?check_type[]=tcp&check_type[]=ping":           {status: 400, text: invalidCheckTypeFilter},
	"list ?check_type[0]=https":                          {status: 400, text: invalidCheckTypeFilter},
	"list ?check_type[is]=tcp":                           {status: 400, text: invalidCheckTypeFilter},
	"list ?check_type[a][b]=tcp":                         {status: 400, text: invalidCheckTypeFilter},
	"list ?enabled=true&check_type[]=tcp&check_type[]=x": {status: 400, text: invalidCheckTypeFilter},
	// NM14: the history's from and to are times given once, compared as
	// times on both databases, so on SQLite a time with a T and a zone
	// takes in what the same time with a space does; anything else is 400
	"history ?from=2026-01-01T00:15:00.000Z": {sameAs: "history ?from=2026-01-01 00:15:00"},
	"history ?to=2026-01-01T00:15:00.000Z":   {sameAs: "history ?to=2026-01-01 00:15:00"},
	"history ?from=never":                    {status: 400, text: invalidFrom},
	"history ?from=1":                        {status: 400, text: invalidFrom},
	"history ?from=a&from=b":                 {status: 400, text: invalidFrom},
	"history ?from=a&from=b&limit=1":         {status: 400, text: invalidFrom},
	"history ?from[]=2000-01-01":             {status: 400, text: invalidFrom},
	"history ?from[]=a&to[]=b":               {status: 400, text: invalidFrom},
	"history ?from[x]=1":                     {status: 400, text: invalidFrom},
	"history ?to[x]=1&from[y]=2":             {status: 400, text: invalidFrom},
	// SC3: 0.0.1.0 is in 0.0.0.0/8, which the guard refuses
	"resolve: 256": {status: 500, text: `{"error":"Hostname 256 resolves to blocked address 0.0.1.0"}`},
	// NM7: a timeout below 1 is refused before anything leaves the server
	"ping: timeout below zero":               {status: 400, text: `{"error":"timeout_ms must be at least 1"}`},
	"ping: timeout far below zero":           {status: 400, text: `{"error":"timeout_ms must be at least 1"}`},
	"tcp: timeout below zero":                {status: 400, text: `{"error":"timeout_ms must be at least 1"}`},
	"tcp: timeout below zero and a bad port": {status: 400, text: `{"error":"timeout_ms must be at least 1"}`},
	"http: timeout below zero":               {status: 400, text: `{"error":"timeout_ms must be at least 1"}`},
	"http: timeout checked after the url":    {status: 400, text: `{"error":"timeout_ms must be at least 1"}`},
	// NM5: the check connects to an IPv6 address the guard passed, where
	// nothing listens on this test's machine; Node looked it up as a name
	"http: a v6 address": {status: 200, text: `{"url":"http://[2001:db8::1]:9/","success":false,"rtt_ms":null,"status_code":null,"error":"connect ECONNREFUSED 2001:db8::1:9"}`},
}

const (
	invalidLimit           = `{"error":"Invalid limit"}`
	invalidCheckTypeFilter = `{"error":"Invalid check_type"}`
	invalidFrom            = `{"error":"Invalid from"}`
)

// refusedTargets are the steps whose body the checks of a target refuse
// (BUGS.md NM1), with the refusal. Where Node stored what such a body
// held, its answer is the row; the replay stores that row as well, so the
// steps after it see the targets Node had.
var refusedTargets = map[string]string{
	// An edit can't leave a target without a name or an address (L418);
	// Node stored it, and the steps after it read what it stored.
	"update: name empty":                              nameEmpty,
	"prepare check: http without host":                "host or url is required",
	"prepare check: http with an empty host":          "host or url is required",
	"create odd: enabled as text":                     enabledNotFlag,
	"create odd: enabled null":                        enabledNotFlag,
	"create odd: host as a list of one":               hostNotText,
	"create odd: host as a list of two":               hostNotText,
	"create odd: host as a number":                    hostNotText,
	"create odd: host as an empty list":               hostNotText,
	"create odd: host as an object":                   hostNotText,
	"create odd: host true":                           hostNotText,
	"create odd: name and host as objects":            nameNotText,
	"create odd: name as 1e21":                        nameNotText,
	"create odd: name as a fraction":                  nameNotText,
	"create odd: name as a large number":              nameNotText,
	"create odd: name as a list in a list":            nameNotText,
	"create odd: name as a list of one":               nameNotText,
	"create odd: name as a list of two":               nameNotText,
	"create odd: name as a list with a number":        nameNotText,
	"create odd: name as a list with an object":       nameNotText,
	"create odd: name as a list with null":            nameNotText,
	"create odd: name as a list with quotes":          nameNotText,
	"create odd: name as a list with true":            nameNotText,
	"create odd: name as a number":                    nameNotText,
	"create odd: name as a small number":              nameNotText,
	"create odd: name as an empty list":               nameNotText,
	"create odd: name as an empty object":             nameNotText,
	"create odd: name as an object":                   nameNotText,
	"create odd: name as minus zero":                  nameNotText,
	"create odd: name true":                           nameNotText,
	"create odd: port 1e21":                           portNotInRange,
	"create odd: port as a list":                      portNotInRange,
	"create odd: port as an object":                   portNotInRange,
	"create odd: port below zero":                     portNotInRange,
	"create odd: port in hex":                         portNotInRange,
	"create odd: port large":                          portNotInRange,
	"create odd: port not a number":                   portNotInRange,
	"create odd: port of many digits":                 portNotInRange,
	"create odd: port true":                           portNotInRange,
	"create odd: port with a fraction":                portNotInRange,
	"create odd: port with letters":                   portNotInRange,
	"create odd: port with spaces":                    portNotInRange,
	"create odd: text that needs escapes":             "host or url is required",
	"create odd: timeouts as text":                    timeoutNotRange,
	"create odd: timeouts below zero":                 timeoutNotRange,
	"create odd: timeouts large":                      timeoutNotRange,
	"create odd: timeouts with fractions":             timeoutNotRange,
	"create odd: url as a list":                       urlNotText,
	"create odd: url as a number":                     urlNotText,
	"create odd: url as an object":                    urlNotText,
	"create odd: url true":                            urlNotText,
	"prepare check: http with a timeout below zero":   timeoutNotRange,
	"prepare check: no type":                          invalidCheckType,
	"prepare check: tcp with a large port":            portNotInRange,
	"prepare check: tcp with a timeout below zero":    timeoutNotRange,
	"update: empty type":                              invalidCheckType,
	"update: enabled as a list":                       enabledNotFlag,
	"update: enabled as an object":                    enabledNotFlag,
	"update: enabled as text":                         enabledNotFlag,
	"update: enabled empty text":                      enabledNotFlag,
	"update: enabled null":                            enabledNotFlag,
	"update: host as a number":                        hostNotText,
	"update: name as a list of one":                   nameNotText,
	"update: name as a list of two":                   nameNotText,
	"update: name as a number":                        nameNotText,
	"update: name as an empty list":                   nameNotText,
	"update: name as an object and host as an object": nameNotText,
	"update: name as an object":                       nameNotText,
	"update: name null":                               nameNotText,
	"update: name true":                               nameNotText,
	"update: port 1e21":                               portNotInRange,
	"update: port as text":                            portNotInRange,
	"update: port large":                              portNotInRange,
	"update: port not a number":                       portNotInRange,
	"update: port with a fraction":                    portNotInRange,
	"update: timeouts below zero":                     timeoutNotRange,
	"update: timeouts large":                          timeoutNotRange,
	"update: timeouts not numbers":                    timeoutNotRange,
	"update: timeouts true":                           timeoutNotRange,
	"update: type false":                              invalidCheckType,
	"update: type null":                               invalidCheckType,
	"update: type zero":                               invalidCheckType,
	"update: url as a number":                         urlNotText,
}

// TestNodeSteps replays the steps the Node console answered, in order, on
// the database they were recorded on. Times differ from run to run and
// are compared by their form; ids are the same, since both start from an
// empty database.
func TestNodeSteps(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		file := "testdata/routes.sqlite.json"
		if db.IsPostgres() {
			file = "testdata/routes.postgres.json"
		}
		table, steps := readSteps(t, file)
		w := newWorld(t, db, table)
		for _, s := range steps {
			switch s.Method {
			case "WAIT":
				w.settle()
				continue
			case "SPREAD":
				// The checks so far get times a minute apart, in the order
				// they were made, as the script gave them: a check's time
				// has seconds only on SQLite, and checks of the same second
				// have no order of their own.
				spread := "UPDATE network_checks SET checked_at = datetime('2026-01-01 00:00:00', '+' || id || ' minutes')"
				if db.IsPostgres() {
					spread = "UPDATE network_checks SET checked_at = TIMESTAMPTZ '2026-01-01 00:00:00+00' + id * INTERVAL '1 minute'"
				}
				if _, err := db.Exec(context.Background(), spread); err != nil {
					t.Fatal(err)
				}
				continue
			}
			if d, ok := stepDifferences[s.Name]; ok {
				s.Status, s.Text = d.status, d.text
				if d.sameAs != "" {
					s.Status, s.Text = stepNamed(t, steps, d.sameAs)
				}
			}
			idStep, readAsSQLite := postgresIDSteps[s.Name]
			if readAsSQLite && db.IsPostgres() {
				s.Status, s.Text = idStep.status, idStep.text
				if idStep.sameAs != "" {
					s.Status, s.Text = stepNamed(t, steps, idStep.sameAs)
				}
			}
			as := ""
			if s.As != nil {
				as = *s.As
			}
			s.Body = toolBody(s.Path, s.Body)
			if readAsSQLite && db.IsPostgres() && idStep.writes {
				restore := keepTargets(t, db)
				rec := w.do(as, s.Method, s.Path, s.Body, s.BodyType)
				restore()
				if rec.Code != s.Status || maskTimes(rec.Body.String()) != maskTimes(storetest.UnitNames(storetest.APITimes(s.Text))) {
					t.Errorf("%s (C7): %d %s, want %d %s", s.Name, rec.Code, rec.Body.String(), s.Status, s.Text)
				}
				continue
			}
			rec := w.do(as, s.Method, s.Path, s.Body, s.BodyType)
			if !w.monitor.Running() {
				w.pollEnded()
			}
			if problem, ok := refusedTargets[s.Name]; ok {
				if want := `{"error":"` + problem + `"}`; rec.Code != http.StatusBadRequest || rec.Body.String() != want {
					t.Errorf("%s: %d %s, want 400 %s", s.Name, rec.Code, rec.Body.String(), want)
				}
				if s.Status == http.StatusOK || s.Status == http.StatusCreated {
					storeAsNode(t, db, s)
				}
				continue
			}
			if refusedIntervals[s.Name] {
				if want := `{"error":"interval_ms must be from 1000 to 2147483647"}`; rec.Code != http.StatusBadRequest || rec.Body.String() != want {
					t.Errorf("%s: %d %s, want 400 %s", s.Name, rec.Code, rec.Body.String(), want)
				}
				var nodes struct {
					IntervalMs float64 `json:"interval_ms"`
				}
				if err := json.Unmarshal([]byte(s.Text), &nodes); err != nil {
					t.Fatal(err)
				}
				w.monitor.Start(netmonitor.Number(nodes.IntervalMs))
				continue
			}
			if unchangedTargets[s.Name] {
				if read := w.do(as, "GET", s.Path, nil, ""); rec.Code != http.StatusOK || rec.Body.String() != read.Body.String() {
					t.Errorf("%s: %d %s, want 200 and the target, %s", s.Name, rec.Code, rec.Body.String(), read.Body.String())
				}
				continue
			}
			if enabledByZero[s.Name] {
				want := strings.NewReplacer(`"enabled":1`, `"enabled":0`, `"enabled":true`, `"enabled":false`).Replace(s.Text)
				if rec.Code != http.StatusCreated || maskTimes(rec.Body.String()) != maskTimes(storetest.UnitNames(storetest.APITimes(want))) {
					t.Errorf("%s: %d %s, want 201 %s", s.Name, rec.Code, rec.Body.String(), want)
				}
				storeAsNode(t, db, step{Name: s.Name, Method: "PATCH", Text: s.Text})
				continue
			}
			if s.Status == http.StatusBadRequest && rec.Code == http.StatusBadRequest && rec.Body.String() == `{"error":"`+notSaved+`"}` && s.Method != "GET" {
				// NM1: the database refused the write, and its message is
				// not passed on
				continue
			}
			if strings.HasPrefix(s.Type, "text/html") {
				// Not a route of the group: the old console answered with
				// its page for that
				if rec.Code != http.StatusNotFound {
					t.Errorf("%s: status %d, want no route", s.Name, rec.Code)
				}
				continue
			}
			if rec.Code != s.Status {
				t.Errorf("%s: status %d, Node has %d: %s", s.Name, rec.Code, s.Status, firstDifference(rec.Body.String(), s.Text))
				continue
			}
			if got := rec.Header().Get("Content-Type"); got != s.Type {
				t.Errorf("%s: Content-Type %q, Node has %q", s.Name, got, s.Type)
			}
			if s.Method == "HEAD" {
				continue
			}
			if got, want := maskTimes(rec.Body.String()), orderSameNames(maskTimes(storetest.UnitNames(storetest.APITimes(s.Text)))); got != want {
				t.Errorf("%s: %s", s.Name, firstDifference(got, want))
			}
		}
	})
}

// postgresIDSteps are the steps of the recording on PostgreSQL whose id
// the routes read as SQLite reads it, on both databases (BUGS C7). A text
// that is no whole number, or a number no id column holds, names no
// target, where PostgreSQL failed with 500 (400 for a change) and its own
// message: a read, change, check or delete answers 404, the history no
// checks. A number written with a fraction or an exponent names the target
// of its value, and one written in hexadecimal none, as on SQLite: such a
// step answers what sameAs, a step with the same target, answered. writes
// marks the steps that now change a target Node's recording kept; the
// replay puts the targets and checks back afterwards, so the steps after
// it see what Node had.
var postgresIDSteps = map[string]struct {
	status       int
	text, sameAs string
	writes       bool
}{
	`get "first"`:                {status: 404, text: targetNotFoundText},
	`get "1.0"`:                  {sameAs: `get "+1"`},
	`get "1e0"`:                  {sameAs: `get "+1"`},
	`get "0x1"`:                  {status: 404, text: targetNotFoundText},
	`get "1abc"`:                 {status: 404, text: targetNotFoundText},
	`get "1;drop"`:               {status: 404, text: targetNotFoundText},
	`get "99999999999999999999"`: {status: 404, text: targetNotFoundText},
	`get "1.5"`:                  {status: 404, text: targetNotFoundText},
	`update id "first"`:          {status: 404, text: targetNotFoundText},
	`update id "1.0"`:            {sameAs: `update id "%201"`, writes: true},
	`update id "1abc"`:           {status: 404, text: targetNotFoundText},
	`check id "first"`:           {status: 404, text: targetNotFoundText},
	`check id "1.0"`:             {sameAs: `check id "%201"`, writes: true},
	`history id "first"`:         {status: 200, text: `[]`},
	`history id "5.0"`:           {sameAs: `history id "%205"`},
	`delete id "first"`:          {status: 404, text: targetNotFoundText},
	`delete id "4.0"`:            {status: 200, text: `{"status":"deleted"}`, writes: true},
	`delete id "3abc"`:           {status: 404, text: targetNotFoundText},
}

const targetNotFoundText = `{"error":"Target not found"}`

// stepNamed returns the status and answer of the step with the name.
func stepNamed(t *testing.T, steps []step, name string) (int, string) {
	t.Helper()
	for _, s := range steps {
		if s.Name == name {
			return s.Status, s.Text
		}
	}
	t.Fatalf("no step %s", name)
	return 0, ""
}

// keepTargets copies the targets and their checks aside and returns a
// function that puts them back as they were, on PostgreSQL with the
// counters of their ids, so the rows made after it get Node's ids.
func keepTargets(t *testing.T, db *store.DB) func() {
	t.Helper()
	ctx := context.Background()
	run := func(statements ...string) {
		t.Helper()
		for _, statement := range statements {
			if _, err := db.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}
	run("CREATE TABLE kept_targets AS SELECT * FROM network_targets", "CREATE TABLE kept_checks AS SELECT * FROM network_checks")
	var counters []string
	if db.IsPostgres() {
		for _, table := range []string{"network_targets", "network_checks"} {
			var sequence string
			var last int64
			var called bool
			if err := db.QueryRow(ctx, "SELECT pg_get_serial_sequence('"+table+"', 'id')").Scan(&sequence); err != nil {
				t.Fatal(err)
			}
			if err := db.QueryRow(ctx, "SELECT last_value, is_called FROM "+sequence).Scan(&last, &called); err != nil {
				t.Fatal(err)
			}
			counters = append(counters, "SELECT setval('"+sequence+"', "+strconv.FormatInt(last, 10)+", "+strconv.FormatBool(called)+")")
		}
	}
	return func() {
		run("DELETE FROM network_checks", "DELETE FROM network_targets",
			"INSERT INTO network_targets SELECT * FROM kept_targets", "INSERT INTO network_checks SELECT * FROM kept_checks",
			"DROP TABLE kept_targets", "DROP TABLE kept_checks")
		run(counters...)
	}
}

// enabledByZero are the creates with "enabled": 0. Node disabled a target
// only for false and enabled these; the checks of a target take 0 as
// false, as Node's updates did (BUGS.md NM1). The replay then stores
// Node's row, so the steps after it see the target Node had.
var enabledByZero = map[string]bool{
	"create with keys in another order": true,
	"create odd: enabled zero":          true,
}

// refusedIntervals are the starts of the monitor with an interval below a
// second or longer than a timer waits, which the route refuses (BUGS.md
// NM6). Node started the monitor; the replay starts it with Node's
// interval, so the steps after it see the monitor Node had.
var refusedIntervals = map[string]bool{
	`monitor start with interval "1e5"`:      true,
	"monitor start with interval -5":         true,
	"monitor start with interval 2147483648": true,
	"monitor start with interval 1e+21":      true,
	"monitor start with interval 1e-7":       true,
}

// unchangedTargets are the updates that name no column of a target that
// exists. Node answered 404; the route answers the target as it is
// (BUGS.md NM2), the same as a read of it.
var unchangedTargets = map[string]bool{
	"update: nothing":              true,
	"update: unknown members only": true,
	"update with a list body":      true,
}

// storeAsNode stores the target row Node answered a create (POST) or an
// update with, as Node stored it.
func storeAsNode(t *testing.T, db *store.DB, s step) {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(s.Text))
	decoder.UseNumber()
	var row map[string]any
	if err := decoder.Decode(&row); err != nil {
		t.Fatalf("%s: Node's answer %s: %v", s.Name, s.Text, err)
	}
	columns := []string{"name", "host", "port", "url", "check_type", "timeout_ms", "interval_ms", "enabled", "last_status", "last_check_at", "last_rtt_ms"}
	if s.Method == "POST" {
		columns = append([]string{"id"}, columns...)
	}
	values := make([]any, 0, len(columns)+1)
	for _, column := range columns {
		value := row[column]
		if n, ok := value.(json.Number); ok {
			if whole, err := n.Int64(); err == nil {
				value = whole
			} else {
				value, _ = n.Float64()
			}
		}
		values = append(values, value)
	}
	query := "INSERT INTO network_targets (" + strings.Join(columns, ", ") + ") VALUES (?" + strings.Repeat(", ?", len(columns)-1) + ")"
	if s.Method != "POST" {
		query = "UPDATE network_targets SET " + strings.Join(columns, " = ?, ") + " = ? WHERE id = ?"
		values = append(values, row["id"].(json.Number).String())
	}
	ctx := context.Background()
	if _, err := db.Exec(ctx, query, values...); err != nil {
		t.Fatalf("%s: store Node's row: %v", s.Name, err)
	}
	if s.Method == "POST" && db.IsPostgres() {
		if _, err := db.Exec(ctx, "SELECT setval(pg_get_serial_sequence('network_targets', 'id'), (SELECT MAX(id) FROM network_targets))"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRoutesInTheOrderOfTheOldFile(t *testing.T) {
	d := &kit.Deps{Router: kit.NewRouter(), Log: kit.NewLogger("error", true)}
	Register(d.At("/api/network"))
	var got []string
	for _, route := range d.Router.Routes() {
		got = append(got, route.Method+" "+route.Path)
	}
	want := []string{
		"GET /api/network/targets",
		"POST /api/network/targets",
		"GET /api/network/targets/{id}",
		"PATCH /api/network/targets/{id}",
		"DELETE /api/network/targets/{id}",
		"POST /api/network/targets/{id}/check",
		"GET /api/network/targets/{id}/history",
		"GET /api/network/stats",
		"POST /api/network/ping",
		"POST /api/network/tcp",
		"POST /api/network/http",
		"POST /api/network/resolve",
		"POST /api/network/monitor/start",
		"POST /api/network/monitor/stop",
		"GET /api/network/monitor/status",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("routes:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The monitor's loop is one background job. It is added with the routes
// and checks nothing until somebody starts the monitor.
func TestMonitorJobWaitsForStart(t *testing.T) {
	db := storetest.Migrated(t)
	w := newWorld(t, db, names{})
	ctx := context.Background()
	if _, err := db.Exec(ctx, "INSERT INTO network_targets (name, host, check_type, interval_ms) VALUES ('t', '0.0.0.0', 'ping', 1)"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if n := w.checks(); n != 0 {
		t.Fatalf("%d checks before the monitor was started", n)
	}
	body := `{"interval_ms":3600000}`
	if rec := w.do("adm", "POST", "/api/network/monitor/start", &body, ""); rec.Body.String() != `{"status":"started","interval_ms":3600000}` {
		t.Fatalf("start: %d %s", rec.Code, rec.Body.String())
	}
	w.settle()
	if n := w.checks(); n != 1 {
		t.Errorf("%d checks after the start, want the one of the first poll", n)
	}
	empty := "{}"
	if rec := w.do("adm", "POST", "/api/network/monitor/stop", &empty, ""); rec.Body.String() != `{"status":"stopped"}` {
		t.Fatalf("stop: %d %s", rec.Code, rec.Body.String())
	}
	if rec := w.do("vera", "GET", "/api/network/monitor/status", nil, ""); rec.Body.String() != `{"running":false,"interval_ms":3600000}` {
		t.Errorf("status: %d %s", rec.Code, rec.Body.String())
	}
}

// A job registry that is not there (a test of another package that builds
// the routes without one) does not stop the routes from registering.
func TestRegisterWithoutJobs(t *testing.T) {
	d := &kit.Deps{Router: kit.NewRouter(), Log: kit.NewLogger("error", true)}
	Register(d.At("/api/network"))
	if len(d.Router.Routes()) != 15 {
		t.Errorf("%d routes, want 15", len(d.Router.Routes()))
	}
}

// firstDifference shows where two texts part, with some text around it.
func firstDifference(got, want string) string {
	i := 0
	for i < len(got) && i < len(want) && got[i] == want[i] {
		i++
	}
	window := func(s string) string {
		from, to := max(i-160, 0), min(i+120, len(s))
		return s[from:to]
	}
	return "at byte " + strconv.Itoa(i) + "\n got ..." + window(got) + "\nNode ..." + window(want)
}

// The ping tool waits five seconds unless the body names a timeout, and
// hands the command the address the guard checked for the host (BUGS.md
// SC4).
func TestPingToolArguments(t *testing.T) {
	w := newWorld(t, storetest.Migrated(t), names{"internal.corp": json.RawMessage(`["10.1.2.3"]`)})
	for body, want := range map[string]string{
		`{"host":"10.1.2.3"}`:                          "-c 1 -W 5 10.1.2.3",
		`{"host":"10.1.2.3","timeout_ms":"2500ms"}`:    "-c 1 -W 3 10.1.2.3",
		`{"host":"10.1.2.3","timeout_ms":0}`:           "-c 1 -W 5 10.1.2.3",
		`{"host":"Internal.Corp","timeout_ms":[1000]}`: "-c 1 -W 1 10.1.2.3",
		`{"host":"10.1.2.3","timeout_ms":"soon"}`:      "-c 1 -W 5 10.1.2.3",
	} {
		w.pinged = nil
		rec := w.do("adm", "POST", "/api/network/ping", &body, "")
		if rec.Code != http.StatusOK || len(w.pinged) != 1 || w.pinged[0] != want {
			t.Errorf("%s: status %d, ping got %q, want %q", body, rec.Code, w.pinged, want)
		}
	}
	// A host the guard refuses never reaches the command
	for _, body := range []string{`{"host":"127.0.0.1"}`, `{"host":"localhost"}`, `{"host":"-c5"}`, `{"host":"a;id"}`, `{"host":5}`, `{"host":["10.1.2.3"]}`} {
		w.pinged = nil
		if rec := w.do("adm", "POST", "/api/network/ping", &body, ""); rec.Code != http.StatusOK || len(w.pinged) != 0 {
			t.Errorf("%s: status %d, ping got %q, want no call", body, rec.Code, w.pinged)
		}
	}
}

// deadlineDialer notes how long a connection may take.
type deadlineDialer struct {
	mu    sync.Mutex
	limit []time.Duration
}

func (d *deadlineDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	deadline, ok := ctx.Deadline()
	d.mu.Lock()
	if ok {
		d.limit = append(d.limit, time.Until(deadline))
	} else {
		d.limit = append(d.limit, 0)
	}
	d.mu.Unlock()
	return nothingListens{}.DialContext(ctx, network, address)
}

// The TCP tool gives a connection five seconds unless the body names a
// timeout.
func TestTCPToolTimeout(t *testing.T) {
	db := storetest.Migrated(t)
	dialer := &deadlineDialer{}
	no := false
	h := &handlers{db: db, monitor: netmonitor.New(netmonitor.Options{Store: db, Resolver: names{}, Dialer: dialer, Ping: noPing, Windows: &no})}
	call := func(body string) time.Duration {
		r := httptest.NewRequest("POST", "/api/network/tcp", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		dialer.limit = nil
		middleware.Bodies(middleware.BodyOptions{})(http.HandlerFunc(h.tcp)).ServeHTTP(httptest.NewRecorder(), r)
		if len(dialer.limit) != 1 {
			t.Fatalf("%s: %d connections", body, len(dialer.limit))
		}
		return dialer.limit[0]
	}
	for body, want := range map[string]time.Duration{
		`{"host":"192.0.2.10","port":80}`:                     5 * time.Second,
		`{"host":"192.0.2.10","port":80,"timeout_ms":"1500"}`: 1500 * time.Millisecond,
		`{"host":"192.0.2.10","port":80,"timeout_ms":0}`:      5 * time.Second,
		`{"host":"192.0.2.10","port":80,"timeout_ms":"x"}`:    5 * time.Second,
	} {
		if got := call(body); got > want || got < want-time.Second {
			t.Errorf("%s: the connection may take %s, want %s", body, got, want)
		}
	}
}

// The three tools take a timeout of at most a minute and refuse a longer
// one before anything leaves the server, and a target's timeout_ms is held
// to the same bound (BUGS RV44).
func TestToolsAndTargetsBoundTheTimeout(t *testing.T) {
	w := newWorld(t, storetest.Migrated(t), names{})
	tooLong := `{"error":"timeout_ms must be at most 60000"}`
	for _, c := range []struct{ path, body string }{
		{"/api/network/ping", `{"host":"10.1.2.3","timeout_ms":60001}`},
		{"/api/network/ping", `{"host":"10.1.2.3","timeout_ms":2147480000}`},
		{"/api/network/tcp", `{"host":"10.1.2.3","port":80,"timeout_ms":"60001"}`},
		{"/api/network/http", `{"url":"http://10.1.2.3/","timeout_ms":1e9}`},
	} {
		w.pinged = nil
		if rec := w.do("olga", "POST", c.path, &c.body, ""); rec.Code != http.StatusBadRequest || rec.Body.String() != tooLong || len(w.pinged) != 0 {
			t.Errorf("%s %s: %d %s, ping got %q; want 400 %s", c.path, c.body, rec.Code, rec.Body.String(), w.pinged, tooLong)
		}
	}
	w.pinged = nil
	body := `{"host":"192.0.2.10","timeout_ms":60000}`
	if rec := w.do("olga", "POST", "/api/network/ping", &body, ""); rec.Code != http.StatusOK || len(w.pinged) != 1 || w.pinged[0] != "-c 1 -W 60 192.0.2.10" {
		t.Errorf("a timeout of 60000: %d %s, ping got %q", rec.Code, rec.Body.String(), w.pinged)
	}

	refused := `{"error":"timeout_ms must be a whole number from 1 to 60000"}`
	create := `{"name":"t","host":"10.1.2.3","check_type":"ping","timeout_ms":60001}`
	if rec := w.do("root", "POST", "/api/network/targets", &create, ""); rec.Code != http.StatusBadRequest || rec.Body.String() != refused {
		t.Errorf("a target with timeout_ms 60001: %d %s", rec.Code, rec.Body.String())
	}
	create = `{"name":"t","host":"10.1.2.3","check_type":"ping","timeout_ms":60000}`
	rec := w.do("root", "POST", "/api/network/targets", &create, "")
	var target struct {
		ID json.Number `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &target); rec.Code != http.StatusCreated || err != nil {
		t.Fatalf("a target with timeout_ms 60000: %d %s", rec.Code, rec.Body.String())
	}
	update := `{"timeout_ms":"2147483647"}`
	if rec := w.do("root", "PATCH", "/api/network/targets/"+target.ID.String(), &update, ""); rec.Code != http.StatusBadRequest || rec.Body.String() != refused {
		t.Errorf("an update to timeout_ms 2147483647: %d %s", rec.Code, rec.Body.String())
	}
}

// TestQuickToolsPrivateTargets: ping, TCP, HTTP and resolve need only
// device.connect, and reach private networks only for an account that may
// also change the server's settings (#596). An operator (otto) or a
// global admin (olga) is refused a private address or a name that has one before anything
// leaves the server; an administrator gets what Node answered; loopback
// stays refused for everyone.
func TestQuickToolsPrivateTargets(t *testing.T) {
	dialer := &countingDialer{}
	w := newWorldDialing(t, storetest.Migrated(t), names{"internal.corp": json.RawMessage(`["10.1.2.3"]`), "public.test": json.RawMessage(`["192.0.2.10"]`)}, dialer)
	type call struct{ path, body, refused string }
	private := []call{
		{"/api/network/ping", `{"host":"10.1.2.3"}`, `{"host":"10.1.2.3","success":false,"rtt_ms":null,"error":"Blocked IP address: 10.1.2.3"}`},
		{"/api/network/ping", `{"host":"internal.corp"}`, `{"host":"internal.corp","success":false,"rtt_ms":null,"error":"Hostname internal.corp resolves to blocked address 10.1.2.3"}`},
		{"/api/network/tcp", `{"host":"192.168.1.20","port":22}`, `{"host":"192.168.1.20","port":22,"success":false,"rtt_ms":null,"error":"Blocked IP address: 192.168.1.20"}`},
		{"/api/network/tcp", `{"host":"fd00::5","port":22}`, `{"host":"fd00::5","port":22,"success":false,"rtt_ms":null,"error":"Blocked IP address: fd00::5"}`},
		{"/api/network/http", `{"url":"http://internal.corp:8080/"}`, `{"url":"http://internal.corp:8080/","success":false,"rtt_ms":null,"status_code":null,"error":"Hostname internal.corp resolves to blocked address 10.1.2.3"}`},
		{"/api/network/resolve", `{"host":"internal.corp"}`, `{"error":"Hostname internal.corp resolves to blocked address 10.1.2.3"}`},
	}
	for _, as := range []string{"otto", "olga", "gabi"} {
		for _, c := range private {
			w.pinged, dialer.dialed = nil, nil
			rec := w.do(as, "POST", c.path, &c.body, "")
			if rec.Body.String() != c.refused || len(w.pinged) != 0 || len(dialer.dialed) != 0 {
				t.Errorf("%s %s %s: %d %s, ping got %q, connections %q; want %s", as, c.path, c.body, rec.Code, rec.Body.String(), w.pinged, dialer.dialed, c.refused)
			}
		}
		// A public host is fine
		w.pinged = nil
		body := `{"host":"public.test"}`
		if rec := w.do(as, "POST", "/api/network/ping", &body, ""); rec.Code != http.StatusOK || len(w.pinged) != 1 {
			t.Errorf("%s, a public name: %d %s, ping got %q", as, rec.Code, rec.Body.String(), w.pinged)
		}
	}
	for _, as := range []string{"adm", "root"} {
		w.pinged, dialer.dialed = nil, nil
		for _, c := range private {
			if rec := w.do(as, "POST", c.path, &c.body, ""); rec.Body.String() == c.refused {
				t.Errorf("%s %s %s: refused %s", as, c.path, c.body, rec.Body.String())
			}
		}
		if len(w.pinged) != 2 || len(dialer.dialed) != 3 {
			t.Errorf("%s: ping got %q, connections %q; want two pings and three connections", as, w.pinged, dialer.dialed)
		}
		body := `{"host":"internal.corp"}`
		if rec := w.do(as, "POST", "/api/network/resolve", &body, ""); rec.Body.String() != `{"host":"internal.corp","ip":"10.1.2.3"}` {
			t.Errorf("%s resolve internal.corp: %d %s", as, rec.Code, rec.Body.String())
		}
		body = `{"host":"127.0.0.1","port":22}`
		if rec := w.do(as, "POST", "/api/network/tcp", &body, ""); !strings.Contains(rec.Body.String(), `"error":"Blocked IP address: 127.0.0.1"`) {
			t.Errorf("%s, loopback: %d %s", as, rec.Code, rec.Body.String())
		}
	}
}

// countingDialer notes the addresses it was asked for; nothing listens.
type countingDialer struct {
	mu     sync.Mutex
	dialed []string
}

func (d *countingDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	d.mu.Lock()
	d.dialed = append(d.dialed, address)
	d.mu.Unlock()
	return nothingListens{}.DialContext(ctx, network, address)
}

// toolBody is the body of a step of Node for the API of now: the tools'
// timeout is timeout_ms (the formats standard), where Node read timeout.
func toolBody(path string, body *string) *string {
	if body == nil || !strings.HasPrefix(path, "/api/network/") {
		return body
	}
	switch strings.TrimPrefix(path, "/api/network/") {
	case "ping", "tcp", "http":
		renamed := strings.ReplaceAll(*body, `"timeout":`, `"timeout_ms":`)
		return &renamed
	}
	return body
}

// TestToolsRefuseTheOldTimeoutName: a tool that sends its timeout as
// timeout is refused with a message that names timeout_ms, before anything
// leaves the server, instead of running with the default.
func TestToolsRefuseTheOldTimeoutName(t *testing.T) {
	w := newWorld(t, storetest.Migrated(t), names{})
	for _, c := range []struct{ path, body string }{
		{"/api/network/ping", `{"host":"10.1.2.3","timeout":500}`},
		{"/api/network/tcp", `{"host":"10.1.2.3","port":80,"timeout":500}`},
		{"/api/network/http", `{"url":"http://10.1.2.3/","timeout":500}`},
	} {
		w.pinged = nil
		if rec := w.do("olga", "POST", c.path, &c.body, ""); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "timeout_ms") || len(w.pinged) != 0 {
			t.Errorf("%s %s: %d %s, ping got %q; want 400 naming timeout_ms", c.path, c.body, rec.Code, rec.Body.String(), w.pinged)
		}
	}
}
