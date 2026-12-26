package wazuh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
)

// wazuhSecurity is the security API of a Wazuh and its indexer in memory,
// in the shapes of the recorded answers: policies, roles and users with
// their links, and the indexer's roles, users and role mappings.
type wazuhSecurity struct {
	mu       sync.Mutex
	nextID   int
	pageSize int
	policies map[string]*secPolicy
	roles    map[string]*secRole
	users    map[string]*secUser
	indexer  map[string]map[string]any
	writes   int
	// hook runs before each request, with the lock held off
	hook func(r *http.Request) (status int, body string, done bool)
}

type secPolicy struct {
	id   int
	body map[string]any
}

type secRole struct {
	id       int
	policies []int
}

type secUser struct {
	id       int
	roles    []int
	password string
}

func newWazuhSecurity() *wazuhSecurity {
	return &wazuhSecurity{nextID: 100, pageSize: 500, policies: map[string]*secPolicy{}, roles: map[string]*secRole{},
		users: map[string]*secUser{}, indexer: map[string]map[string]any{}}
}

func answerItems(items []map[string]any, total, failed int, code int) []byte {
	if items == nil {
		items = []map[string]any{}
	}
	failedItems := []any{}
	errNo := 0
	if failed > 0 {
		failedItems = append(failedItems, map[string]any{"error": map[string]any{"code": code, "message": "upstream words"}, "id": []any{1}})
		errNo = 2
		if len(items) == 0 {
			errNo = 1
		}
	}
	out, _ := json.Marshal(map[string]any{"data": map[string]any{"affected_items": items, "total_affected_items": total,
		"total_failed_items": failed, "failed_items": failedItems}, "error": errNo})
	return out
}

var secPath = regexp.MustCompile(`^/security/(policies|roles|users)/(\d+)(/policies|/roles)?$`)

func idList(v string) []int {
	var out []int
	for _, p := range strings.Split(v, ",") {
		if n, err := strconv.Atoi(p); err == nil {
			out = append(out, n)
		}
	}
	return out
}

func without(list []int, drop []int) []int {
	var out []int
	for _, v := range list {
		keep := true
		for _, d := range drop {
			if v == d {
				keep = false
			}
		}
		if keep {
			out = append(out, v)
		}
	}
	return out
}

func (w *wazuhSecurity) policyByID(id int) (string, *secPolicy) {
	for n, p := range w.policies {
		if p.id == id {
			return n, p
		}
	}
	return "", nil
}

func (w *wazuhSecurity) roleByID(id int) (string, *secRole) {
	for n, r := range w.roles {
		if r.id == id {
			return n, r
		}
	}
	return "", nil
}

func (w *wazuhSecurity) userByID(id int) (string, *secUser) {
	for n, u := range w.users {
		if u.id == id {
			return n, u
		}
	}
	return "", nil
}

func (w *wazuhSecurity) handle(f *fake) func(http.ResponseWriter, *http.Request, []byte) bool {
	return func(rw http.ResponseWriter, r *http.Request, raw []byte) bool {
		if w.hook != nil {
			if status, body, done := w.hook(r); done {
				rw.WriteHeader(status)
				_, _ = rw.Write([]byte(body))
				return true
			}
		}
		// The users the setup made sign in with their own password only
		if r.URL.Path == "/security/user/authenticate" {
			if user, pw, ok := r.BasicAuth(); ok && strings.HasPrefix(user, "neodesk-") {
				w.mu.Lock()
				u := w.users[user]
				w.mu.Unlock()
				if u == nil || u.password != pw {
					rw.WriteHeader(http.StatusUnauthorized)
					_, _ = rw.Write([]byte(`{"title":"Unauthorized"}`))
					return true
				}
			}
			return false
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		reply := func(b []byte) { f.reply(rw, recorded{Status: 200, Body: b}) }
		one := func(item map[string]any) { reply(answerItems([]map[string]any{item}, 1, 0, 0)) }
		q := r.URL.Query()
		page := func(items []map[string]any) {
			sort.Slice(items, func(i, j int) bool { return items[i]["id"].(int) < items[j]["id"].(int) })
			offset, _ := strconv.Atoi(q.Get("offset"))
			limit, _ := strconv.Atoi(q.Get("limit"))
			if limit <= 0 || limit > w.pageSize {
				limit = w.pageSize
			}
			total := len(items)
			if offset > len(items) {
				offset = len(items)
			}
			end := min(offset+limit, len(items))
			reply(answerItems(items[offset:end], total, 0, 0))
		}
		if r.Method != http.MethodGet {
			w.writes++
		}
		key := r.Method + " " + r.URL.Path
		switch {
		case key == "GET /security/policies":
			var items []map[string]any
			for n, p := range w.policies {
				if ids := idList(q.Get("policy_ids")); len(ids) > 0 && !containsInt(ids, p.id) {
					continue
				}
				items = append(items, map[string]any{"id": p.id, "name": n, "policy": p.body})
			}
			page(items)
		case key == "GET /security/roles":
			var items []map[string]any
			ids := idList(q.Get("role_ids"))
			for n, ro := range w.roles {
				if len(ids) > 0 && !containsInt(ids, ro.id) {
					continue
				}
				items = append(items, map[string]any{"id": ro.id, "name": n, "policies": ro.policies})
			}
			if len(ids) > 0 && len(items) == 0 {
				reply(answerItems(nil, 0, 1, 4002))
				return true
			}
			page(items)
		case key == "GET /security/users":
			var items []map[string]any
			ids := idList(q.Get("user_ids"))
			for n, u := range w.users {
				if len(ids) > 0 && !containsInt(ids, u.id) {
					continue
				}
				items = append(items, map[string]any{"id": u.id, "username": n, "roles": u.roles})
			}
			if len(ids) > 0 && len(items) == 0 {
				reply(answerItems(nil, 0, 1, 5001))
				return true
			}
			page(items)
		case key == "POST /security/policies" || key == "POST /security/roles" || key == "POST /security/users":
			// Wazuh refuses a second object of a name
			name, _ := body["name"].(string)
			if u, ok := body["username"].(string); ok {
				name = u
			}
			_, p := w.policies[name]
			_, ro := w.roles[name]
			_, u := w.users[name]
			if (key == "POST /security/policies" && p) || (key == "POST /security/roles" && ro) || (key == "POST /security/users" && u) {
				reply(answerItems(nil, 0, 1, 4009))
				return true
			}
			// Wazuh also refuses a second policy with the same body
			if key == "POST /security/policies" {
				raw, _ := json.Marshal(body["policy"])
				for _, other := range w.policies {
					if o, _ := json.Marshal(other.body); string(o) == string(raw) {
						reply(answerItems(nil, 0, 1, 4009))
						return true
					}
				}
			}
			w.nextID++
			switch key {
			case "POST /security/policies":
				w.policies[name] = &secPolicy{id: w.nextID, body: body["policy"].(map[string]any)}
				one(map[string]any{"id": w.nextID, "name": name})
			case "POST /security/roles":
				w.roles[name] = &secRole{id: w.nextID}
				one(map[string]any{"id": w.nextID, "name": name})
			default:
				w.users[name] = &secUser{id: w.nextID, password: body["password"].(string)}
				one(map[string]any{"id": w.nextID, "username": name})
			}
		case key == "DELETE /security/policies":
			for _, id := range idList(q.Get("policy_ids")) {
				if n, _ := w.policyByID(id); n != "" {
					delete(w.policies, n)
				}
			}
			one(map[string]any{"id": 0})
		case key == "DELETE /security/roles":
			for _, id := range idList(q.Get("role_ids")) {
				if n, _ := w.roleByID(id); n != "" {
					delete(w.roles, n)
				}
			}
			one(map[string]any{"id": 0})
		case key == "DELETE /security/users":
			for _, id := range idList(q.Get("user_ids")) {
				if n, _ := w.userByID(id); n != "" {
					delete(w.users, n)
				}
			}
			one(map[string]any{"id": 0})
		case secPath.MatchString(r.URL.Path):
			m := secPath.FindStringSubmatch(r.URL.Path)
			id, _ := strconv.Atoi(m[2])
			switch r.Method + " " + m[1] + m[3] {
			case "PUT policies":
				if _, p := w.policyByID(id); p != nil {
					p.body = body["policy"].(map[string]any)
				}
			case "POST roles/policies":
				_, ro := w.roleByID(id)
				ro.policies = append(ro.policies, idList(q.Get("policy_ids"))...)
			case "DELETE roles/policies":
				_, ro := w.roleByID(id)
				ro.policies = without(ro.policies, idList(q.Get("policy_ids")))
			case "PUT users":
				_, u := w.userByID(id)
				u.password = body["password"].(string)
			case "POST users/roles":
				_, u := w.userByID(id)
				u.roles = append(u.roles, idList(q.Get("role_ids"))...)
			case "DELETE users/roles":
				_, u := w.userByID(id)
				u.roles = without(u.roles, idList(q.Get("role_ids")))
			}
			one(map[string]any{"id": id})
		case strings.HasPrefix(r.URL.Path, "/_plugins/_security/api/") && r.URL.Path != "/_plugins/_security/api/account":
			path := strings.TrimPrefix(r.URL.Path, "/_plugins/_security/api/")
			switch r.Method {
			case http.MethodGet:
				if w.indexer[path] == nil {
					rw.WriteHeader(http.StatusNotFound)
					_, _ = rw.Write([]byte(`{"status":"NOT_FOUND","message":"not found"}`))
					return true
				}
				reply([]byte(`{}`))
			case http.MethodPut:
				status := "OK"
				if w.indexer[path] == nil {
					status = "CREATED"
				}
				w.indexer[path] = body
				reply([]byte(`{"status":"` + status + `","message":"done"}`))
			case http.MethodDelete:
				if w.indexer[path] == nil {
					rw.WriteHeader(http.StatusNotFound)
					_, _ = rw.Write([]byte(`{"status":"NOT_FOUND"}`))
					return true
				}
				delete(w.indexer, path)
				reply([]byte(`{"status":"OK"}`))
			}
		default:
			if r.Method != http.MethodGet {
				w.writes--
			}
			return false
		}
		return true
	}
}

func (w *wazuhSecurity) count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.writes
}

var admin = AdminLogin{APIUser: "wazuh-wui", APIPassword: "admin-Passw0rd.", IndexerUser: "admin", IndexerPassword: "admin-Passw0rd."}

// setupWorld is a fake Wazuh with its security API, a service with a
// budget large enough for several setups, and its connections.
func setupWorld(t *testing.T) (*fake, *wazuhSecurity, *Service) {
	f := newFake(t)
	sec := newWazuhSecurity()
	f.handle = sec.handle(f)
	return f, sec, testService(t, nil)
}

func connectFor(t *testing.T, s *Service, f *fake) *Connection {
	t.Helper()
	c := connect(t, s, f)
	c, _, err := s.Update(t.Context(), c.ID, Input{Budget: ptr(MaxBudget)})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func mustSetUp(t *testing.T, s *Service, id string) *SetupResult {
	t.Helper()
	res, err := s.SetUp(t.Context(), id, admin)
	if err != nil || !res.OK {
		t.Fatalf("setup: %+v %v", res, err)
	}
	return res
}

// The setup makes the connection's own objects, named neodesk-<suffix>:
// one policy per resource with exactly the role's actions, the role with
// exactly those policies, the user with exactly that role, and the
// indexer's role, user and mapping. The connection then signs in as those
// users, with passwords sealed as soon as Wazuh took them, and records
// every object. A second run repairs: it creates nothing, takes extra
// policies and roles off its own role and user, and gives new passwords.
func TestTheSetupMakesTheConnectionsOwnObjects(t *testing.T) {
	_, sec, s := setupWorld(t)
	f := newFake(t)
	f.handle = sec.handle(f)
	c := connectFor(t, s, f)
	res := mustSetUp(t, s, c.ID)
	after, _ := s.Connection(t.Context(), c.ID)
	if after.Sync.Agents || after.Sync.Alerts {
		t.Error("setup leaves automatic reads off")
	}
	if _, err := s.SyncAgentsNow(t.Context(), c.ID); !errors.Is(err, ErrSyncOff) {
		t.Errorf("manual sync of an unenabled connection: %v", err)
	}
	suffix := after.SetupSuffix
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(suffix) {
		t.Fatalf("suffix %q", suffix)
	}
	name := "neodesk-" + suffix
	if after.APIUser != name || after.IndexerUser != name {
		t.Errorf("users %q %q", after.APIUser, after.IndexerUser)
	}
	// The role of the recorded manager's version: the setup reads it
	// when no test did
	roles := v4Roles(suffix, V(4, 14, 11))
	var policyIDs []int
	for _, pol := range roles.API.Policies {
		p := sec.policies[pol.Name]
		if p == nil {
			t.Fatalf("no policy %s in %v", pol.Name, sec.policies)
		}
		raw, _ := json.Marshal(p.body)
		want, _ := json.Marshal(map[string]any{"actions": pol.Actions, "effect": "allow", "resources": pol.Resources})
		if string(raw) != string(want) {
			t.Errorf("policy %s: %s, want %s", pol.Name, raw, want)
		}
		policyIDs = append(policyIDs, p.id)
	}
	role := sec.roles[name]
	if role == nil || fmt.Sprint(role.policies) != fmt.Sprint(policyIDs) {
		t.Fatalf("role: %+v, want policies %v", role, policyIDs)
	}
	user := sec.users[name]
	if user == nil || fmt.Sprint(user.roles) != fmt.Sprint([]int{role.id}) {
		t.Fatalf("user: %+v", user)
	}
	raw, _ := json.Marshal(sec.indexer["roles/"+name]["index_permissions"])
	if string(raw) != `[{"allowed_actions":["read"],"index_patterns":["wazuh-alerts-*","wazuh-states-vulnerabilities-*","wazuh-states-inventory-*"]}]` {
		t.Errorf("indexer role: %s", raw)
	}
	if m, _ := json.Marshal(sec.indexer["rolesmapping/"+name]); string(m) != `{"users":["`+name+`"]}` {
		t.Errorf("mapping: %s", m)
	}
	cl := clientOf(t, s, after)
	idxPassword, _ := sec.indexer["internalusers/"+name]["password"].(string)
	if cl.creds.apiPassword != user.password || cl.creds.indexerPassword != idxPassword || len(user.password) < 36 ||
		strings.Contains(after.APIPasswordSealed, user.password) {
		t.Errorf("the connection's passwords don't open to what Wazuh holds")
	}
	if got := strings.Join(after.Owned.Names(), ","); !strings.Contains(got, "api user "+name) || !strings.Contains(got, "indexer role mapping "+name) ||
		len(after.Owned.API.Policies) != len(roles.API.Policies) || after.Owned.API.User.ID != user.id || after.Owned.API.Role.ID != role.id {
		t.Errorf("recorded: %v", got)
	}
	for _, st := range res.Steps {
		if st.Error != "" || strings.Contains(st.What, "wazuh-wui") || strings.Contains(st.What, "admin") {
			t.Errorf("step %+v", st)
		}
	}

	// Someone adds a policy to our role and a role to our user
	sec.mu.Lock()
	sec.nextID++
	sec.policies["ops-extra"] = &secPolicy{id: sec.nextID, body: map[string]any{}}
	role.policies = append(role.policies, sec.nextID)
	sec.nextID++
	sec.roles["ops-role"] = &secRole{id: sec.nextID}
	user.roles = append(user.roles, sec.nextID)
	firstPassword := user.password
	sec.mu.Unlock()
	res = mustSetUp(t, s, c.ID)
	for _, st := range res.Steps {
		if st.Done == "created" {
			t.Errorf("the repair created %s", st.What)
		}
	}
	if fmt.Sprint(role.policies) != fmt.Sprint(policyIDs) || fmt.Sprint(user.roles) != fmt.Sprint([]int{role.id}) || user.password == firstPassword {
		t.Errorf("after the repair: role %v user %v", role.policies, user.roles)
	}
	if sec.policies["ops-extra"] == nil || sec.roles["ops-role"] == nil {
		t.Error("the repair removed someone else's objects")
	}
}

// slowAnswer is what Wazuh answers to a request it gave up after its own
// 10 seconds.
const slowAnswer = `{"title":"Wazuh Internal Error","detail":"Timeout executing API request","error":3021}`

// A Wazuh that is busy or has just started gives requests up. The setup
// starts over then and takes over what it made, also an object whose
// request Wazuh gave up and finished afterwards.
func TestTheSetupStartsOverWhenWazuhIsBusy(t *testing.T) {
	f, sec, s := setupWorld(t)
	s.setupPause = time.Millisecond
	c := connectFor(t, s, f)
	gaveUp := map[string]int{}
	sec.hook = func(r *http.Request) (int, string, bool) {
		key := r.Method + " " + r.URL.Path
		sec.mu.Lock()
		defer sec.mu.Unlock()
		switch {
		case key == "GET /security/actions" && gaveUp[key] < 2:
		case key == "POST /security/roles" && gaveUp[key] == 0:
			// Given up, and done all the same
			now, err := s.Connection(t.Context(), c.ID)
			if err != nil {
				t.Error(err)
				return 0, "", false
			}
			sec.nextID++
			sec.roles[ObjectName(now.SetupSuffix, "")] = &secRole{id: sec.nextID}
		default:
			return 0, "", false
		}
		gaveUp[key]++
		return http.StatusInternalServerError, slowAnswer, true
	}
	mustSetUp(t, s, c.ID)
	after, _ := s.Connection(t.Context(), c.ID)
	name := ObjectName(after.SetupSuffix, "")
	if gaveUp["GET /security/actions"] != 2 || gaveUp["POST /security/roles"] != 1 {
		t.Errorf("given up: %v", gaveUp)
	}
	if len(sec.roles) != 1 || len(sec.users) != 1 || len(sec.policies) != len(v4Roles(after.SetupSuffix, V(4, 14, 11)).API.Policies) {
		t.Errorf("%d roles, %d users, %d policies", len(sec.roles), len(sec.users), len(sec.policies))
	}
	if r := sec.roles[name]; r == nil || after.Owned.API.Role.ID != r.id || len(r.policies) != len(sec.policies) || len(sec.users[name].roles) != 1 {
		t.Errorf("the role %+v isn't the connection's: %v", r, after.Owned.Names())
	}

	// One that stays busy: the setup ends, and says how to go on
	sec.hook = func(r *http.Request) (int, string, bool) {
		if r.URL.Path == "/security/policies" {
			return http.StatusInternalServerError, slowAnswer, true
		}
		return 0, "", false
	}
	before := f.count("GET /security/policies")
	res, err := s.SetUp(t.Context(), c.ID, admin)
	if err != nil || res.OK || !strings.Contains(res.Error, "Wazuh error 3021") || !strings.Contains(res.Error, "tried 6 times. Run the setup again") {
		t.Errorf("a Wazuh that stays busy: %+v %v", res, err)
	}
	if n := f.count("GET /security/policies") - before; n != setupTries {
		t.Errorf("asked %d times", n)
	}
}

// Which errors start a setup over: a Wazuh that leaves a request without an
// answer counts, an address that doesn't even answer the sign-in doesn't.
func TestWhenASetupStartsOver(t *testing.T) {
	silent := &RequestError{Target: TargetAPI, Kind: KindUnreachable, Message: noAnswer}
	for _, c := range []struct {
		what string
		err  error
		step string
		want bool
	}{
		{"given up by Wazuh", apiError(500, []byte(slowAnswer)), "policies", true},
		{"given up at the sign-in", apiError(500, []byte(slowAnswer)), adminSignIn, true},
		{"still starting", apiError(500, []byte(`{"error":1017}`)), "version", true},
		{"no answer", silent, "policies", true},
		{"no answer to the sign-in", silent, adminSignIn, false},
		{"no answer of the indexer", &RequestError{Target: TargetIndexer, Kind: KindUnreachable, Message: noAnswer}, "role", false},
		{"refused", apiError(403, []byte(`{"error":4000}`)), "policies", false},
		{"done", nil, "policies", false},
	} {
		if got := wazuhBusy(c.err, []SetupStep{{What: c.step}}); got != c.want {
			t.Errorf("%s: %v", c.what, got)
		}
	}
}

// Two connections to one Wazuh (one per organization, or two NeoDesk
// servers) each get their own objects, and the setup of one leaves the
// other's alone.
func TestTwoConnectionsToOneWazuh(t *testing.T) {
	f, sec, s := setupWorld(t)
	a := connectFor(t, s, f)
	b := connectFor(t, s, f)
	mustSetUp(t, s, a.ID)
	a, _ = s.Connection(t.Context(), a.ID)
	aUser := *sec.users[a.APIUser]
	aMapping, _ := json.Marshal(sec.indexer["rolesmapping/"+a.IndexerUser])
	mustSetUp(t, s, b.ID)
	b, _ = s.Connection(t.Context(), b.ID)
	if a.SetupSuffix == b.SetupSuffix || a.APIUser == b.APIUser || len(sec.users) != 2 || len(sec.roles) != 2 {
		t.Fatalf("a %s, b %s, users %d, roles %d", a.APIUser, b.APIUser, len(sec.users), len(sec.roles))
	}
	if got := *sec.users[a.APIUser]; got.password != aUser.password || fmt.Sprint(got.roles) != fmt.Sprint(aUser.roles) {
		t.Error("b's setup changed a's user")
	}
	if m, _ := json.Marshal(sec.indexer["rolesmapping/"+a.IndexerUser]); string(m) != string(aMapping) {
		t.Errorf("b's setup changed a's role mapping: %s", m)
	}
}

// An object of the connection's names that the connection didn't make
// stops the setup before its first write, on both sides, and is named,
// when the connection owns something already. A connection that owns
// nothing yet picks another suffix instead and takes nothing over.
func TestTheSetupStopsAtAForeignObject(t *testing.T) {
	f, sec, s := setupWorld(t)
	a := connectFor(t, s, f)
	mustSetUp(t, s, a.ID)
	a, _ = s.Connection(t.Context(), a.ID)
	aUser := *sec.users[a.APIUser]

	// b names its objects like a and owns nothing: another suffix
	b := connectFor(t, s, f)
	b.SetupSuffix = a.SetupSuffix
	if err := claimSetup(t.Context(), s.o.DB, b.ID, "t", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := saveSetup(t.Context(), s.o.DB, b, "t", 1); err != nil {
		t.Fatal(err)
	}
	releaseSetup(t.Context(), s.o.DB, b.ID, "t")
	res := mustSetUp(t, s, b.ID)
	b, _ = s.Connection(t.Context(), b.ID)
	if b.SetupSuffix == a.SetupSuffix || res.Collision {
		t.Errorf("b kept a's suffix: %s", b.SetupSuffix)
	}
	if got := *sec.users[a.APIUser]; got.password != aUser.password || fmt.Sprint(got.roles) != fmt.Sprint(aUser.roles) {
		t.Error("b's setup changed a's user")
	}

	// c owns a role it recorded under a's suffix, with another id: a's
	// objects are foreign to it, and it stops
	c := connectFor(t, s, f)
	c.SetupSuffix = a.SetupSuffix
	c.Owned = Owned{API: &OwnedAPI{Role: &OwnedObject{Name: a.APIUser, ID: 99999}}}
	if err := claimSetup(t.Context(), s.o.DB, c.ID, "t", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := saveSetup(t.Context(), s.o.DB, c, "t", 1); err != nil {
		t.Fatal(err)
	}
	releaseSetup(t.Context(), s.o.DB, c.ID, "t")
	before := sec.count()
	res, err := s.SetUp(t.Context(), c.ID, admin)
	if err != nil || res.OK || !res.Collision || sec.count() != before {
		t.Fatalf("a foreign object: ok %v collision %v %v, writes %d -> %d", res.OK, res.Collision, err, before, sec.count())
	}
	named := map[string]bool{}
	for _, st := range res.Steps {
		if st.Error != "" {
			named[st.Target+" "+st.What] = true
		}
	}
	for _, want := range []string{"api user " + a.APIUser, "api role " + a.APIUser, "api policy " + a.APIUser + "-agents",
		"indexer role " + a.IndexerUser, "indexer user " + a.IndexerUser, "indexer role mapping " + a.IndexerUser} {
		if !named[want] {
			t.Errorf("%s is not named in %v", want, res.Steps)
		}
	}
	after, _ := s.Connection(t.Context(), c.ID)
	if after.APIUser != "neodesk" || after.SetupSuffix != a.SetupSuffix {
		t.Errorf("c took something over or changed its suffix: %+v", after)
	}
}

// A setup that stopped right after Wazuh took a new user and its password
// (a crash, a lost claim) left both recorded as pending: the next setup
// signs in with the pending password, adopts the user of the pending name
// instead of calling it foreign, and finishes.
func TestASetupThatStoppedLosesNothing(t *testing.T) {
	f, sec, s := setupWorld(t)
	c := connectFor(t, s, f)
	sec.hook = func(r *http.Request) (int, string, bool) {
		if r.Method == http.MethodPost && r.URL.Path == "/security/users" {
			// Another instance took the claim over: the save after
			// Wazuh's answer fails, as if the process had died
			_, _ = s.o.DB.Exec(context.Background(), `UPDATE wazuh_connections SET setup_claim_token = 'other' WHERE id = ?`, c.ID)
		}
		return 0, "", false
	}
	res, err := s.SetUp(t.Context(), c.ID, admin)
	if err != nil || res.OK || !strings.Contains(res.Error, "could not save") {
		t.Fatalf("a lost save: ok %v %v", res.OK, err)
	}
	stopped, _ := s.Connection(t.Context(), c.ID)
	if stopped.APIPasswordPending == "" || stopped.Owned.API == nil || stopped.Owned.API.User == nil || !stopped.Owned.API.User.Pending {
		t.Fatalf("not recorded as pending: %+v", stopped.Owned.API)
	}
	name := stopped.Owned.API.User.Name
	if sec.users[name] == nil {
		t.Fatal("Wazuh has no user")
	}
	// The pending password is the one Wazuh holds
	pending := *stopped
	pending.APIPasswordSealed, pending.APIUser = stopped.APIPasswordPending, name
	if cl := clientOf(t, s, &pending); cl.creds.apiPassword != sec.users[name].password {
		t.Error("the pending password is not the one Wazuh took")
	}

	// The claim runs out. A setup whose admin login is refused still
	// settles the pending password first: the user signs in with it, so it
	// becomes the connection's password
	sec.hook = func(r *http.Request) (int, string, bool) {
		if user, _, ok := r.BasicAuth(); ok && user == admin.APIUser {
			return 401, `{"title":"Unauthorized"}`, true
		}
		return 0, "", false
	}
	if _, err := s.o.DB.Exec(t.Context(), `UPDATE wazuh_connections SET setup_claim_token = '', setup_claim_until_ms = 0 WHERE id = ?`, c.ID); err != nil {
		t.Fatal(err)
	}
	if res, err := s.SetUp(t.Context(), c.ID, AdminLogin{APIUser: admin.APIUser, APIPassword: admin.APIPassword}); err != nil || res.OK {
		t.Fatalf("a refused admin: ok %v %v", res.OK, err)
	}
	settled, _ := s.Connection(t.Context(), c.ID)
	if settled.APIPasswordPending != "" || settled.APIUser != name || clientOf(t, s, settled).creds.apiPassword != sec.users[name].password {
		t.Errorf("the pending password was not settled: user %q", settled.APIUser)
	}
	if err := clientOf(t, s, settled).Login(t.Context()); err != nil {
		t.Errorf("the connection doesn't sign in with the settled password: %v", err)
	}
	sec.hook = nil
	res = mustSetUp(t, s, c.ID)
	if res.Collision || len(sec.users) != 1 {
		t.Fatalf("recovery: collision %v, %d users", res.Collision, len(sec.users))
	}
	after, _ := s.Connection(t.Context(), c.ID)
	if after.APIPasswordPending != "" || after.Owned.API.User.Pending || after.APIUser != name ||
		clientOf(t, s, after).creds.apiPassword != sec.users[name].password {
		t.Errorf("after the recovery: %+v", after.Owned.API)
	}
}

// The setup checks that the server can seal passwords before it writes
// anything, saves each confirmed step at once, and reports a step it
// could not save with what was done so far.
func TestTheSetupSealsFirstAndSavesEachStep(t *testing.T) {
	f, sec, s := setupWorld(t)
	c := connectFor(t, s, f)
	// A fresh connection holds no password yet: only the setup's own
	// sealing can find that the key is missing
	fresh, err := s.Create(t.Context(), Input{Name: ptr("Fresh"), APIURL: ptr(f.srv.URL), IndexerURL: ptr(f.srv.URL), CACerts: ptr(f.caPEM())}, "test")
	if err != nil {
		t.Fatal(err)
	}
	box := s.o.Box
	s.o.Box = nil
	for _, login := range []AdminLogin{admin, {APIUser: admin.APIUser, APIPassword: admin.APIPassword},
		{IndexerUser: admin.IndexerUser, IndexerPassword: admin.IndexerPassword}} {
		if _, err := s.SetUp(t.Context(), fresh.ID, login); !errors.Is(err, integrations.ErrNoKey) {
			t.Fatalf("without a key: %v", err)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("requests went out without a key: %v", f.calls)
	}
	s.o.Box = box

	// The claim is lost while the user is made: the user's password
	// can't be saved after Wazuh's answer, and the setup says so
	sec.hook = func(r *http.Request) (int, string, bool) {
		if r.Method == http.MethodPost && r.URL.Path == "/security/users" {
			_, _ = s.o.DB.Exec(context.Background(), `UPDATE wazuh_connections SET setup_claim_token = 'other' WHERE id = ?`, c.ID)
		}
		return 0, "", false
	}
	res, err := s.SetUp(t.Context(), c.ID, admin)
	if err != nil || res.OK || !strings.Contains(res.Error, "could not save") {
		t.Fatalf("a lost save: %+v %v", res, err)
	}
	last := res.Steps[len(res.Steps)-1]
	if !strings.HasPrefix(last.What, "user neodesk-") || last.Error == "" {
		t.Errorf("the last step: %+v", last)
	}
	// What was saved before stays: the policies and the role
	after, _ := s.Connection(t.Context(), c.ID)
	if after.Owned.API == nil || len(after.Owned.API.Policies) == 0 || after.Owned.API.Role == nil {
		t.Errorf("saved before the user: %+v", after.Owned)
	}
}

// One setup per connection at a time, also across instances: the claim
// is in the row. While it holds, changes and deletes are refused.
func TestOneSetupAtATime(t *testing.T) {
	withVar(t, &saveWait, 50*time.Millisecond)
	f, _, s := setupWorld(t)
	c := connectFor(t, s, f)
	if err := claimSetup(t.Context(), s.o.DB, c.ID, "other", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetUp(t.Context(), c.ID, admin); !errors.Is(err, ErrBusy) {
		t.Errorf("a second setup: %v", err)
	}
	if _, _, err := s.Update(t.Context(), c.ID, Input{Name: ptr("x")}); !errors.Is(err, ErrBusy) {
		t.Errorf("a change during a setup: %v", err)
	}
	if _, _, err := s.Delete(t.Context(), c.ID, AdminLogin{}); !errors.Is(err, ErrBusy) {
		t.Errorf("a delete during a setup: %v", err)
	}
	if v := s.ViewOf(t.Context(), c); v.SetupRunning {
		t.Error("the view read before the claim says running")
	}
	// A delete given half a login is refused before anything happens
	if _, _, err := s.Delete(t.Context(), c.ID, AdminLogin{APIPassword: "pw"}); err == nil {
		t.Error("a delete with a password and no user")
	} else if bad, ok := IsInvalid(err); !ok || bad.Field != "api_user" {
		t.Errorf("half a login: %v", err)
	}
	releaseSetup(t.Context(), s.o.DB, c.ID, "other")
	mustSetUp(t, s, c.ID)
}

// A request that ends half way doesn't stop the setup: it finishes and
// saves.
func TestACancelledRequestDoesNotStopTheSetup(t *testing.T) {
	f, sec, s := setupWorld(t)
	c := connectFor(t, s, f)
	ctx, cancel := context.WithCancel(t.Context())
	sec.hook = func(r *http.Request) (int, string, bool) {
		if r.Method == http.MethodPost && r.URL.Path == "/security/policies" {
			cancel()
		}
		return 0, "", false
	}
	res, err := s.SetUp(ctx, c.ID, admin)
	if err != nil || !res.OK {
		t.Fatalf("after the cancel: %+v %v", res, err)
	}
	after, _ := s.Connection(t.Context(), c.ID)
	if after.Owned.API == nil || after.Owned.API.User == nil || after.Owned.Indexer == nil || after.Owned.Indexer.Mapping == nil {
		t.Errorf("saved: %+v", after.Owned)
	}
}

// The admin signs in once: a 401 later ends the setup instead of signing
// in again and again with the admin's password. A part answer of Wazuh
// stops it too, and the lists are read page by page.
func TestTheSetupTakesNoPartAnswersAndSignsInOnce(t *testing.T) {
	f, sec, s := setupWorld(t)
	c := connectFor(t, s, f)
	sec.hook = func(r *http.Request) (int, string, bool) {
		if r.URL.Path == "/security/roles" && r.Method == http.MethodGet {
			return 401, `{"title":"Unauthorized"}`, true
		}
		return 0, "", false
	}
	res, err := s.SetUp(t.Context(), c.ID, admin)
	if err != nil || res.OK || f.count("POST /security/user/authenticate") != 1 {
		t.Errorf("a 401: %+v %v, sign-ins %d", res, err, f.count("POST /security/user/authenticate"))
	}

	sec.hook = func(r *http.Request) (int, string, bool) {
		if strings.HasSuffix(r.URL.Path, "/policies") && strings.HasPrefix(r.URL.Path, "/security/roles/") && r.Method == http.MethodPost {
			return 200, string(answerItems([]map[string]any{{"id": 1}}, 1, 1, 4011)), true
		}
		return 0, "", false
	}
	res, err = s.SetUp(t.Context(), c.ID, admin)
	if err != nil || res.OK || !strings.Contains(res.Error, "only part") {
		t.Errorf("a part link: %+v %v", res, err)
	}
	for _, st := range res.Steps {
		if strings.HasPrefix(st.What, "user ") {
			t.Errorf("the setup went on after the part link: %+v", st)
		}
	}

	// Many objects of others, two per page: the setup still finds its own
	sec.hook = nil
	sec.mu.Lock()
	for i := range 9 {
		sec.nextID++
		sec.policies[fmt.Sprintf("other-%d", i)] = &secPolicy{id: sec.nextID, body: map[string]any{}}
	}
	sec.pageSize = 2
	sec.mu.Unlock()
	mustSetUp(t, s, c.ID)
	mustSetUp(t, s, c.ID)
	if n := len(sec.policies); n != 9+len(V4Roles().API.Policies) {
		t.Errorf("%d policies after two setups over paged lists", n)
	}
}

// Deleting a connection with an admin login removes exactly what its
// setup made; without one, the answer names what stays in Wazuh.
func TestDeletingAConnectionRemovesItsObjects(t *testing.T) {
	f, sec, s := setupWorld(t)
	a := connectFor(t, s, f)
	b := connectFor(t, s, f)
	mustSetUp(t, s, a.ID)
	mustSetUp(t, s, b.ID)
	a, _ = s.Connection(t.Context(), a.ID)
	b, _ = s.Connection(t.Context(), b.ID)
	_, res, err := s.Delete(t.Context(), a.ID, admin)
	if err != nil || res.Deleted != a.ID || res.Error != "" || len(res.LeftInWazuh) != 0 {
		t.Fatalf("delete with a login: %+v %v", res, err)
	}
	if sec.users[a.APIUser] != nil || sec.roles[a.APIUser] != nil || sec.indexer["roles/"+a.IndexerUser] != nil ||
		sec.indexer["internalusers/"+a.IndexerUser] != nil || sec.indexer["rolesmapping/"+a.IndexerUser] != nil {
		t.Error("a's objects are still in Wazuh")
	}
	if sec.users[b.APIUser] == nil || sec.indexer["rolesmapping/"+b.IndexerUser] == nil || len(sec.policies) != len(V4Roles().API.Policies) {
		t.Error("deleting a removed b's objects")
	}
	_, res, err = s.Delete(t.Context(), b.ID, AdminLogin{})
	if err != nil || res.Deleted != b.ID || len(res.LeftInWazuh) != len(V4Roles().API.Policies)+5 {
		t.Fatalf("delete without a login: %+v %v", res, err)
	}
	if sec.users[b.APIUser] == nil {
		t.Error("a delete without a login removed objects")
	}
}

// A role with an action this Wazuh does not know is refused before
// anything is written; Wazuh itself would store it without a word.
func TestTheSetupRefusesWhatWouldBreakWazuh(t *testing.T) {
	f, sec, s := setupWorld(t)
	var actions struct {
		Data  map[string]json.RawMessage `json:"data"`
		Error int                        `json:"error"`
	}
	_ = json.Unmarshal(load(t, "actions").Body, &actions)
	delete(actions.Data, "cluster:read")
	short, _ := json.Marshal(actions)
	sec.hook = func(r *http.Request) (int, string, bool) {
		if r.URL.Path == "/security/actions" {
			return 200, string(short), true
		}
		return 0, "", false
	}
	c := connectFor(t, s, f)
	res, err := s.SetUp(t.Context(), c.ID, admin)
	if err != nil || res.OK || !strings.Contains(res.Error, "this Wazuh does not know cluster:read on node:id:*") || sec.count() != 0 {
		t.Errorf("unknown action: %+v %v, writes %d", res, err, sec.count())
	}
	for _, tc := range []struct {
		admin AdminLogin
		field string
	}{
		{AdminLogin{}, "api_user"},
		{AdminLogin{APIUser: "wazuh-wui"}, "api_password"},
		{AdminLogin{IndexerUser: "admin"}, "indexer_password"},
	} {
		_, err := s.SetUp(t.Context(), c.ID, tc.admin)
		if bad, ok := IsInvalid(err); !ok || bad.Field != tc.field {
			t.Errorf("%+v: %v", tc.admin, err)
		}
	}
}

func containsInt(list []int, v int) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}
