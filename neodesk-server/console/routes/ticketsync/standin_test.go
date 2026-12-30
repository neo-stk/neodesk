package ticketsync_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/config"
	"github.com/neodeskapp/neodesk/neodesk-server/console/routes/internal/routetest"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/ticketsync"
)

// standIn is a Zammad as far as the ticket sync talks to one. It answers as
// Zammad 7.3 does, also where that isn't what one expects: the ticket list
// ignores sort_by and gives the oldest tickets, a search takes a condition on
// the time of the last change.
type standIn struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex
	// clock moves a second with every change
	clock    time.Time
	tickets  map[int]*zTicket
	articles []*zArticle
	files    int
	users    map[int]string
	calls    []string
	// fault answers a request instead of Zammad when it returns true
	fault func(w http.ResponseWriter, r *http.Request) bool
	// after runs when a request is done and before its answer leaves; true
	// drops the connection without one
	after func(r *http.Request) bool
}

type zTicket struct {
	id                                      int
	title, state, priority, group, customer string
	owner                                   int
	tags                                    []string
	created, updated                        time.Time
}

type zArticle struct {
	id, ticket int
	from, body string
	internal   bool
	files      []zFile
	created    time.Time
}

type zFile struct {
	id   int
	name string
	data []byte
}

func newStandIn(t *testing.T) *standIn {
	z := &standIn{t: t, clock: time.Now().UTC().Add(time.Minute).Truncate(time.Second), tickets: map[int]*zTicket{},
		users: map[int]string{1: "-", 3: "sync@example.com", 4: "anna@example.com", 5: "ben@example.com"}}
	z.srv = httptest.NewServer(http.HandlerFunc(z.serve))
	t.Cleanup(z.srv.Close)
	return z
}

func (z *standIn) tick() time.Time { z.clock = z.clock.Add(time.Second); return z.clock }

const zTime = "2006-01-02T15:04:05.000Z"

func (z *standIn) json(tk *zTicket, expand bool) map[string]any {
	ids := []int{}
	for _, a := range z.articles {
		if a.ticket == tk.id {
			ids = append(ids, a.id)
		}
	}
	out := map[string]any{"id": tk.id, "number": strconv.Itoa(90000 + tk.id), "title": tk.title, "group_id": 1, "state_id": z.idOf(zStates, tk.state),
		"priority_id": z.idOf(zPriorities, tk.priority), "owner_id": tk.owner, "customer_id": 9, "article_ids": ids,
		"created_at": tk.created.Format(zTime), "updated_at": tk.updated.Format(zTime)}
	if expand {
		out["state"], out["priority"], out["group"], out["owner"], out["customer"] = tk.state, tk.priority, tk.group, z.users[tk.owner], tk.customer
	}
	return out
}

var (
	zStates     = []string{"new", "open", "pending reminder", "closed", "merged"}
	zPriorities = []string{"1 low", "2 normal", "3 high"}
)

func (z *standIn) idOf(names []string, name string) int {
	for i, n := range names {
		if n == name {
			return i + 1
		}
	}
	return 0
}

func (z *standIn) articleJSON(a *zArticle) map[string]any {
	files := []any{}
	for _, f := range a.files {
		files = append(files, map[string]any{"id": f.id, "filename": f.name, "size": strconv.Itoa(len(f.data)), "preferences": map[string]any{"Content-Type": "text/plain"}})
	}
	return map[string]any{"id": a.id, "ticket_id": a.ticket, "from": a.from, "body": a.body, "content_type": "text/plain", "internal": a.internal,
		"sender": "Agent", "type": "note", "attachments": files, "created_by": a.from, "created_at": a.created.Format(zTime), "preferences": map[string]any{}}
}

// add writes an article and moves the ticket's time, as Zammad does.
func (z *standIn) add(ticket int, from, body string, internal bool, files ...zFile) *zArticle {
	a := &zArticle{id: 700 + len(z.articles), ticket: ticket, from: from, body: body, internal: internal}
	for _, f := range files {
		z.files++
		f.id = 5000 + z.files
		a.files = append(a.files, f)
	}
	z.articles = append(z.articles, a)
	a.created = z.tick()
	z.tickets[ticket].updated = a.created
	return a
}

// open opens a ticket in Zammad with its first article.
func (z *standIn) open(title, body string, internal bool) int {
	z.mu.Lock()
	defer z.mu.Unlock()
	return z.openLocked(title, body, internal)
}

func (z *standIn) openLocked(title, body string, internal bool) int {
	id := 1
	for n := range z.tickets {
		id = max(id, n+1)
	}
	now := z.tick()
	z.tickets[id] = &zTicket{id: id, title: title, state: "new", priority: "2 normal", group: "Users", customer: "kunde@example.com", owner: 1, created: now, updated: now}
	z.add(id, "Erika Muster <kunde@example.com>", body, internal)
	return id
}

func (z *standIn) reply(ticket int, body string, internal bool, files ...zFile) *zArticle {
	z.mu.Lock()
	defer z.mu.Unlock()
	return z.add(ticket, "Anna Test", body, internal, files...)
}

func (z *standIn) change(ticket int, f func(tk *zTicket)) {
	z.mu.Lock()
	defer z.mu.Unlock()
	f(z.tickets[ticket])
	z.tickets[ticket].updated = z.tick()
}

// of are the articles of a ticket.
func (z *standIn) of(ticket int) []*zArticle {
	z.mu.Lock()
	defer z.mu.Unlock()
	var out []*zArticle
	for _, a := range z.articles {
		if a.ticket == ticket {
			out = append(out, a)
		}
	}
	return out
}

func (z *standIn) count(prefix string) int {
	z.mu.Lock()
	defer z.mu.Unlock()
	n := 0
	for _, c := range z.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

// setFault and setAfter change the hooks: a request may still be running,
// also one whose caller gave up on it.
func (z *standIn) setFault(f func(w http.ResponseWriter, r *http.Request) bool) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.fault = f
}

func (z *standIn) setAfter(f func(r *http.Request) bool) {
	z.mu.Lock()
	defer z.mu.Unlock()
	z.after = f
}

func (z *standIn) serve(w http.ResponseWriter, r *http.Request) {
	z.mu.Lock()
	z.calls = append(z.calls, r.Method+" "+r.URL.Path)
	fault, after := z.fault, z.after
	z.mu.Unlock()
	if fault != nil && fault(w, r) {
		return
	}
	z.mu.Lock()
	status, body := z.answer(r)
	z.mu.Unlock()
	if after != nil && after(r) {
		panic(http.ErrAbortHandler)
	}
	if raw, ok := body.([]byte); ok {
		_, _ = w.Write(raw)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (z *standIn) answer(r *http.Request) (int, any) {
	var in map[string]any
	_ = json.NewDecoder(r.Body).Decode(&in)
	path := strings.TrimPrefix(r.URL.Path, "/api/v1/")
	expand := r.URL.Query().Get("expand") == "true"
	named := func(names []string) []any {
		out := []any{}
		for i, n := range names {
			out = append(out, map[string]any{"id": i + 1, "name": n, "active": true})
		}
		return out
	}
	notFound := map[string]any{"error": "Couldn't find Ticket"}
	switch {
	case path == "ticket_states":
		return 200, named(zStates)
	case path == "ticket_priorities":
		return 200, named(zPriorities)
	case path == "groups":
		return 200, named([]string{"Users"})
	case path == "users/me":
		return 200, map[string]any{"id": 3, "login": "sync@example.com", "email": "sync@example.com", "active": true}
	case path == "users/search":
		out := []any{}
		for id, login := range z.users {
			if id > 1 && strings.EqualFold(login, r.URL.Query().Get("query")) {
				out = append(out, map[string]any{"id": id, "login": login, "email": login, "active": true})
			}
		}
		return 200, out
	case strings.HasPrefix(path, "users/"):
		id, _ := strconv.Atoi(strings.TrimPrefix(path, "users/"))
		return 200, map[string]any{"id": id, "login": z.users[id], "email": z.users[id], "active": true}
	case path == "tags/add":
		tk := z.tickets[int(in["o_id"].(float64))]
		tk.tags = append(tk.tags, fmt.Sprint(in["item"]))
		return 201, true
	case path == "tags":
		id, _ := strconv.Atoi(r.URL.Query().Get("o_id"))
		if z.tickets[id] == nil {
			return 404, notFound
		}
		return 200, map[string]any{"tags": append([]string{}, z.tickets[id].tags...)}
	case path == "tickets" && r.Method == http.MethodPost:
		art, _ := in["article"].(map[string]any)
		id := z.openLocked(fmt.Sprint(in["title"]), fmt.Sprint(art["body"]), art["internal"] == true)
		z.set(z.tickets[id], in)
		if tags, ok := in["tags"].(string); ok {
			z.tickets[id].tags = strings.Split(tags, ",")
		}
		first := z.articles[len(z.articles)-1]
		first.from = "Sync Test"
		first.files = z.filesOf(art)
		return 201, z.json(z.tickets[id], false)
	case path == "tickets":
		// The oldest by id, whatever sort_by asks for
		list := z.sorted(func(a, b *zTicket) bool { return a.id < b.id })
		return 200, z.page(r, nil, list, expand)
	case path == "tickets/search":
		cond, _ := in["condition"].(map[string]any)
		since := time.Time{}
		if c, ok := cond["ticket.updated_at"].(map[string]any); ok && c["operator"] == "after (absolute)" {
			since, _ = time.Parse(time.RFC3339Nano, fmt.Sprint(c["value"]))
		}
		desc := in["order_by"] == "desc"
		list := z.sorted(func(a, b *zTicket) bool { return a.updated.Before(b.updated) != desc })
		kept := list[:0]
		for _, tk := range list {
			if title, ok := cond["ticket.title"].(map[string]any); ok && title["value"] != tk.title {
				continue
			}
			if !tk.updated.Before(since) {
				kept = append(kept, tk)
			}
		}
		return 200, z.page(r, in, kept, expand)
	case strings.HasPrefix(path, "tickets/"):
		id, _ := strconv.Atoi(strings.TrimPrefix(path, "tickets/"))
		tk := z.tickets[id]
		if tk == nil {
			return 404, notFound
		}
		if r.Method == http.MethodPut {
			z.set(tk, in)
			tk.updated = z.tick()
		}
		return 200, z.json(tk, expand)
	case strings.HasPrefix(path, "ticket_articles/by_ticket/"):
		id, _ := strconv.Atoi(strings.TrimPrefix(path, "ticket_articles/by_ticket/"))
		if z.tickets[id] == nil {
			return 404, notFound
		}
		out := []any{}
		for _, a := range z.articles {
			if a.ticket == id {
				out = append(out, z.articleJSON(a))
			}
		}
		return 200, out
	case path == "ticket_articles":
		id := int(in["ticket_id"].(float64))
		if z.tickets[id] == nil {
			return 404, notFound
		}
		return 201, z.articleJSON(z.add(id, "Sync Test", fmt.Sprint(in["body"]), in["internal"] == true, z.filesOf(in)...))
	case strings.HasPrefix(path, "ticket_attachment/"):
		for _, a := range z.articles {
			for _, f := range a.files {
				if strings.HasSuffix(path, "/"+strconv.Itoa(f.id)) {
					return 200, f.data
				}
			}
		}
	}
	return 404, notFound
}

func (z *standIn) set(tk *zTicket, in map[string]any) {
	for key, to := range map[string]*string{"title": &tk.title, "state": &tk.state, "priority": &tk.priority} {
		if v, ok := in[key].(string); ok {
			*to = v
		}
	}
	if v, ok := in["owner_id"].(float64); ok {
		tk.owner = int(v)
	}
}

func (z *standIn) filesOf(in map[string]any) []zFile {
	list, _ := in["attachments"].([]any)
	var out []zFile
	for _, x := range list {
		f, _ := x.(map[string]any)
		data, _ := base64.StdEncoding.DecodeString(fmt.Sprint(f["data"]))
		z.files++
		out = append(out, zFile{id: 5000 + z.files, name: fmt.Sprint(f["filename"]), data: data})
	}
	return out
}

func (z *standIn) sorted(less func(a, b *zTicket) bool) []*zTicket {
	var list []*zTicket
	for _, tk := range z.tickets {
		list = append(list, tk)
	}
	sort.Slice(list, func(i, j int) bool { return less(list[i], list[j]) })
	return list
}

func (z *standIn) page(r *http.Request, in map[string]any, list []*zTicket, expand bool) []any {
	num := func(key string, or int) int {
		if v, ok := in[key].(float64); ok {
			return int(v)
		}
		if n, err := strconv.Atoi(r.URL.Query().Get(key)); err == nil {
			return n
		}
		return or
	}
	per := min(num("per_page", 100), 200)
	from := (num("page", 1) - 1) * per
	out := []any{}
	for i := from; i < len(list) && i < from+per; i++ {
		out = append(out, z.json(list[i], expand))
	}
	return out
}

// syncWorld is a console with a connection to a stand-in.
type syncWorld struct {
	t      *testing.T
	db     *store.DB
	w      *routetest.World
	keys   string
	a      *routetest.Agent
	z      *standIn
	conn   ticketsync.View
	secret string
}

func newSyncWorld(t *testing.T, db *store.DB, more string) *syncWorld {
	t.Helper()
	s := &syncWorld{t: t, db: db, z: newStandIn(t), keys: t.TempDir()}
	s.w = s.instance()
	guard := s.w.Server.Deps().Integrations.Guard()
	before := guard.AllowLoopback
	guard.AllowLoopback = true
	t.Cleanup(func() { guard.AllowLoopback = before })
	s.exec(`CREATE TABLE IF NOT EXISTS organizations (id TEXT PRIMARY KEY, name TEXT)`)
	s.a = s.w.As("admin")
	data(t, s.a.Do("POST", base+"/connections", `{"kind":"zammad","name":"Zammad","url":"`+s.z.srv.URL+`","secrets":{"api_token":"tok"}`+more+`}`), &s.conn)
	s.secret = s.conn.WebhookSecret
	return s
}

// second is another instance on the same database, with the same keys.
func (s *syncWorld) second() *routetest.World {
	s.t.Helper()
	s.exec(`DELETE FROM users`) // each world makes its accounts
	return s.instance()
}

func (s *syncWorld) instance() *routetest.World {
	return routetest.New(s.t, routetest.Options{DB: s.db, Config: func(cfg *config.Config) { cfg.KeysPath = s.keys }})
}

// deliver hands out what waits, also what a failed attempt put off.
func (s *syncWorld) deliver() {
	s.t.Helper()
	s.exec(`UPDATE integration_deliveries SET next_ms = 0 WHERE status = 'pending'`)
	for range 3 {
		s.w.Server.Deps().Integrations.Step(s.t.Context(), nil, nil)
	}
}

func (s *syncWorld) exec(q string, args ...any) {
	s.t.Helper()
	if _, err := s.db.Exec(s.t.Context(), q, args...); err != nil {
		s.t.Fatal(err)
	}
}

func (s *syncWorld) num(q string, args ...any) (n int) {
	s.t.Helper()
	if err := s.db.QueryRow(s.t.Context(), q, args...).Scan(&n); err != nil {
		s.t.Fatal(err)
	}
	return n
}

func (s *syncWorld) poll() ticketsync.PollResult {
	s.t.Helper()
	res, err := s.w.Server.Deps().TicketSync.PollNow(s.t.Context(), s.conn.ID)
	if err != nil {
		s.t.Fatalf("poll: %v", err)
	}
	return res
}

// truth is a boolean as either database gives it: true or 1.
type truth bool

func (b *truth) UnmarshalJSON(raw []byte) error {
	*b = string(raw) == "true" || string(raw) == "1"
	return nil
}

type localTicket struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Status      string `json:"status"`
	AssignedTo  string `json:"assigned_to"`
	Comments    []struct {
		ID       int64  `json:"id"`
		Body     string `json:"body"`
		Internal truth  `json:"is_internal"`
	} `json:"comments"`
	Attachments []struct {
		Filename string `json:"filename"`
	} `json:"attachments"`
}

func (s *syncWorld) ticket(id int64) localTicket {
	s.t.Helper()
	var out struct {
		Ticket localTicket `json:"ticket"`
	}
	res := s.a.Do("GET", fmt.Sprintf("/api/tickets/%d", id), "")
	if err := json.Unmarshal([]byte(res.Body), &out); err != nil || res.Status != 200 {
		s.t.Fatalf("ticket %d: %d %s", id, res.Status, res.Body)
	}
	if out.Ticket.ID == 0 {
		if err := json.Unmarshal([]byte(res.Body), &out.Ticket); err != nil {
			s.t.Fatal(err)
		}
	}
	return out.Ticket
}

func (s *syncWorld) newTicket(title string) int64 {
	s.t.Helper()
	var out struct {
		Ticket localTicket `json:"ticket"`
	}
	res := s.a.Do("POST", "/api/tickets", `{"title":"`+title+`","description":"It is broken"}`)
	if err := json.Unmarshal([]byte(res.Body), &out); err != nil || out.Ticket.ID == 0 {
		s.t.Fatalf("new ticket: %d %s", res.Status, res.Body)
	}
	return out.Ticket.ID
}

func (s *syncWorld) comment(id int64, body string, internal bool) {
	s.t.Helper()
	if res := s.a.Do("POST", fmt.Sprintf("/api/tickets/%d/comments", id), fmt.Sprintf(`{"body":%q,"is_internal":%v}`, body, internal)); res.Status >= 300 {
		s.t.Fatalf("comment: %d %s", res.Status, res.Body)
	}
}

func (s *syncWorld) file(id int64, name string) {
	s.t.Helper()
	if res := s.a.Do("POST", fmt.Sprintf("/api/tickets/%d/attachments", id), `{"filename":"`+name+`","data":"YWJj","mimetype":"text/plain"}`); res.Status >= 300 {
		s.t.Fatalf("file: %d %s", res.Status, res.Body)
	}
}

func (s *syncWorld) patch(id int64, body string) {
	s.t.Helper()
	if res := s.a.Do("PATCH", fmt.Sprintf("/api/tickets/%d", id), body); res.Status >= 300 {
		s.t.Fatalf("change: %d %s", res.Status, res.Body)
	}
}

// remote is the Zammad ticket a ticket is linked to, 0 for none.
func (s *syncWorld) remote(id int64) int {
	s.t.Helper()
	var remote string
	_ = s.db.QueryRow(s.t.Context(), `SELECT remote_id FROM ticketsync_links WHERE ticket_id = ?`, id).Scan(&remote)
	n, _ := strconv.Atoi(remote)
	return n
}

// local is the ticket linked to a Zammad ticket, 0 for none.
func (s *syncWorld) local(remote int) (id int64) {
	s.t.Helper()
	_ = s.db.QueryRow(s.t.Context(), `SELECT ticket_id FROM ticketsync_links WHERE remote_id = ?`, strconv.Itoa(remote)).Scan(&id)
	return id
}

// webhook is Zammad's call for a ticket and its newest article (nil for none).
func (s *syncWorld) webhook(ticket int, article *zArticle) routetest.Answer {
	s.t.Helper()
	return s.webhookTo(s.w, ticket, article)
}

// webhookTo is webhook to an instance of a cluster.
func (s *syncWorld) webhookTo(w *routetest.World, ticket int, article *zArticle) routetest.Answer {
	s.t.Helper()
	s.z.mu.Lock()
	body := map[string]any{"ticket": s.z.json(s.z.tickets[ticket], true)}
	tk := s.z.tickets[ticket]
	owner := map[string]any{"id": tk.owner, "login": s.z.users[tk.owner]}
	if tk.owner > 1 {
		owner["email"] = s.z.users[tk.owner]
	}
	body["ticket"].(map[string]any)["owner"] = owner
	if article != nil {
		body["article"] = s.z.articleJSON(article)
	}
	s.z.mu.Unlock()
	raw, _ := json.Marshal(body)
	res := w.SignedOut().Do("POST", base+"/webhook/"+s.conn.ID, string(raw), "X-Hub-Signature-256", sign256(s.secret, raw))
	if res.Status != http.StatusOK {
		s.t.Errorf("webhook: %d %s", res.Status, res.Body)
	}
	return res
}
