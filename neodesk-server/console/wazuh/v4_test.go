package wazuh

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// The client reads what a real Wazuh 4.14 answered: version, cluster,
// its user's permissions, the agents and the indexer. The permissions were
// recorded from NeoDesk's own user after the setup, so they hold every
// permission of the role.
func TestV4ReadsTheRecordedAnswers(t *testing.T) {
	f := newFake(t)
	s := testService(t, nil)
	c := clientOf(t, s, connect(t, s, f))
	ctx := t.Context()

	info, err := c.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.Version != V(4, 14, 11) || info.Hostname != "wazuh.manager" || info.Cluster.Enabled || info.Cluster.Running || info.Cluster.Name != "" {
		t.Errorf("info: %+v", info)
	}
	grants, err := c.OwnPermissions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if grants.Black {
		t.Error("the recorded server is in the white mode")
	}
	for _, p := range c.Roles(info.Version, "").API.Permissions {
		if ok, _ := grants.Check(p); !ok {
			t.Errorf("the role's user lacks %s", p)
		}
	}
	if ok, _ := grants.Check(Permission{Action: "security:create_user", Resource: "*:*:*"}); ok {
		t.Error("the narrow user may create users")
	}
	page, err := c.Agents(ctx, AgentQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 1 || len(page.Agents) != 1 || page.Partial || len(page.Failed) != 0 {
		t.Fatalf("agents: %+v", page)
	}
	a := page.Agents[0]
	if a.ID != "000" || a.Name != "wazuh.manager" || a.Status != "active" || a.Version != "Wazuh v4.14.11" || a.OS.Platform != "amzn" ||
		a.Node != "node01" || a.RegisterIP != "127.0.0.1" || a.LastKeepAlive == "" || a.DateAdd == "" || a.Groups == nil {
		t.Errorf("agent: %+v", a)
	}
	user, err := c.IndexerLogin(ctx)
	if err != nil || user != "neodesk" {
		t.Errorf("indexer user: %q %v", user, err)
	}
	h, err := c.IndexerHealth(ctx)
	if err != nil || h.Status != "green" || h.Cluster != "wazuh-cluster" || h.Nodes != 1 {
		t.Errorf("health: %+v %v", h, err)
	}
	acc, err := c.ReadIndex(ctx, v4IndexPatterns[0])
	if err != nil || !acc.Readable || !acc.Indices || acc.Documents == 0 {
		t.Errorf("alerts: %+v %v", acc, err)
	}
	// One sign-in served every API request
	if n := f.count("POST /security/user/authenticate"); n != 1 {
		t.Errorf("%d sign-ins", n)
	}
}

// A read Wazuh gave up is sent once more: its worker process may only have
// started with it. A write is not, since it may have been done, and neither
// is the question for an agent's labels, which holds Wazuh up.
func TestV4ReadsAgainWhenWazuhGaveUp(t *testing.T) {
	f := newFake(t)
	s := testService(t, nil)
	c := clientOf(t, s, connect(t, s, f))
	giveUp := map[string]int{}
	f.handle = func(w http.ResponseWriter, r *http.Request, body []byte) bool {
		key := r.Method + " " + r.URL.Path
		// Without it Wazuh replaces an agent of the name
		if key == "POST /agents/insert" && !strings.Contains(string(body), `"force":{"enabled":false}`) {
			t.Error("a registration without force off")
		}
		if giveUp[key] == 0 {
			return false
		}
		giveUp[key]--
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(slowAnswer))
		return true
	}
	ctx := t.Context()
	const agents, register, labels = "GET /agents", "POST /agents/insert", "GET /agents/002/config/agent/labels"
	giveUp[agents] = 1
	if page, err := c.Agents(ctx, AgentQuery{}); err != nil || len(page.Agents) != 1 || f.count(agents) != 2 {
		t.Errorf("a read given up once: %+v %v, asked %d times", page, err, f.count(agents))
	}
	giveUp[agents] = 5
	_, err := c.Agents(ctx, AgentQuery{})
	if !timedOut(err) || f.count(agents) != 4 || strings.Contains(err.Error(), "internal error") {
		t.Errorf("a read given up twice: %v, asked %d times", err, f.count(agents)-2)
	}
	giveUp[register], giveUp[labels] = 5, 5
	if _, err := c.RegisterAgent(ctx, "pc-01", testKeyOf("001")); !timedOut(err) || f.count(register) != 1 {
		t.Errorf("a write: %v, sent %d times", err, f.count(register))
	}
	if _, err := c.AgentLabels(ctx, "002"); !timedOut(err) || f.count(labels) != 1 {
		t.Errorf("an agent's labels: %v, asked %d times", err, f.count(labels))
	}
}

// Wazuh answers 200 with "error": 2 when it did part of a request and
// "error": 1 when it did none; a 403 is a denial.
func TestV4PartialAndFailedAnswers(t *testing.T) {
	f := newFake(t)
	s := testService(t, nil)
	c := clientOf(t, s, connect(t, s, f))
	ctx := t.Context()

	f.routes["GET /agents"] = "agents_partial"
	page, err := c.Agents(ctx, AgentQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if !page.Partial || len(page.Agents) != 1 || page.Agents[0].ID != "000" || len(page.Failed) != 1 ||
		page.Failed[0].Code != 1701 || page.Failed[0].Message != "The agent does not exist." || strings.Join(page.Failed[0].IDs, ",") != "999" {
		t.Errorf("partial: %+v", page)
	}

	f.routes["GET /agents"] = "agents_none"
	_, err = c.Agents(ctx, AgentQuery{})
	var re *RequestError
	if !errors.As(err, &re) || re.Code != 1701 || re.Message != "The agent does not exist." || Denied(err) {
		t.Errorf("nothing done: %v", err)
	}

	f.routes["GET /agents"] = "forbidden"
	_, err = c.Agents(ctx, AgentQuery{})
	if !Denied(err) || !strings.Contains(err.Error(), "Permission denied") {
		t.Errorf("forbidden: %v", err)
	}

	f.routes["GET /wazuh-alerts-*,wazuh-alerts-4.x-neodesk-access-check/_search"] = "indexer_forbidden"
	acc, err := c.ReadIndex(ctx, v4IndexPatterns[0])
	if err != nil || acc.Readable {
		t.Errorf("an index the user may not read: %+v %v", acc, err)
	}
}

// The token is kept for its lifetime, and a 401 (a token Wazuh ended
// early) signs in once more and repeats the request.
func TestV4KeepsTheTokenAndSignsInAgainOn401(t *testing.T) {
	f := newFake(t)
	s := testService(t, nil)
	conn := connect(t, s, f)
	c := clientOf(t, s, conn)
	ctx := t.Context()
	for range 3 {
		if _, err := c.OwnPermissions(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// A second client of the same connection shares the token
	if _, err := clientOf(t, s, conn).OwnPermissions(ctx); err != nil {
		t.Fatal(err)
	}
	if n := f.count("POST /security/user/authenticate"); n != 1 {
		t.Fatalf("%d sign-ins for four requests", n)
	}
	refused := false
	f.handle = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.URL.Path == "/security/users/me/policies" && !refused {
			refused = true
			f.reply(w, load(t, "invalid_token"))
			return true
		}
		return false
	}
	if _, err := c.OwnPermissions(ctx); err != nil {
		t.Fatalf("after a 401: %v", err)
	}
	if n := f.count("POST /security/user/authenticate"); n != 2 || !refused {
		t.Errorf("%d sign-ins after the 401", n)
	}

	// A wrong password is a 401 of the sign-in, which is not repeated
	f.routes["POST /security/user/authenticate"] = "invalid_credentials"
	conn2 := connect(t, s, f)
	err := clientOf(t, s, conn2).Login(ctx)
	if !Denied(err) || loginMessage(err, "neodesk") != "Wrong user or password for neodesk." {
		t.Errorf("wrong password: %v", err)
	}
}

// What a version can do: 4.10 has no hot reload and no inventory
// indices, and says why.
func TestCapabilitiesByVersion(t *testing.T) {
	c := &v4{}
	byID := func(v Version) map[string]Capability {
		out := map[string]Capability{}
		for _, cp := range c.Capabilities(v) {
			out[cp.ID] = cp
		}
		return out
	}
	for id, cp := range byID(V(4, 14, 11)) {
		if !cp.Available || cp.Reason != "" {
			t.Errorf("4.14.11 %s: %+v", id, cp)
		}
	}
	old := byID(V(4, 10, 5))
	for _, id := range []string{"hot_reload", "inventory", "inventory_extended"} {
		if old[id].Available || old[id].Reason == "" {
			t.Errorf("4.10.5 %s: %+v", id, old[id])
		}
	}
	for _, id := range []string{"events_api", "vulnerabilities", "active_response", "sca", "content"} {
		if !old[id].Available {
			t.Errorf("4.10.5 lacks %s", id)
		}
	}
	if ok, why := c.PatternAvailable(v4IndexPatterns[2], V(4, 10, 5)); ok || why != "Wazuh has inventory from version 4.13 on." {
		t.Errorf("inventory on 4.10: %v %q", ok, why)
	}
	if ok, _ := c.PatternAvailable(v4IndexPatterns[2], V(4, 13, 0)); !ok {
		t.Error("inventory on 4.13")
	}
	for in, want := range map[string]Version{"4.14.11": V(4, 14, 11), "v4.10.5": V(4, 10, 5), "Wazuh v4.8.0": V(4, 8, 0), "4.13": V(4, 13, 0), "5.0.0-rc3": V(5, 0, 0)} {
		if got, ok := ParseVersion(in); !ok || got != want {
			t.Errorf("ParseVersion(%q) = %v %v", in, got, ok)
		}
	}
	for _, bad := range []string{"", "four", "4", "4.x.1", "1.2.3.4"} {
		if _, ok := ParseVersion(bad); ok {
			t.Errorf("ParseVersion(%q) read", bad)
		}
	}
}

// Every permission of the role is an action Wazuh knows, on a kind of
// resource it takes (GET /security/actions of 4.14.11), and the policies
// hold each permission once.
func TestTheRoleIsWhatWazuhKnows(t *testing.T) {
	var answer struct {
		Data map[string]struct {
			Resources []string `json:"resources"`
		} `json:"data"`
	}
	if err := json.Unmarshal(load(t, "actions").Body, &answer); err != nil || len(answer.Data) < 50 {
		t.Fatalf("actions: %v %d", err, len(answer.Data))
	}
	roles := V4Roles()
	seen := map[string]bool{}
	for _, p := range roles.API.Permissions {
		a, ok := answer.Data[p.Action]
		kind := p.Resource[:strings.LastIndexByte(p.Resource, ':')]
		if !ok || !containsString(a.Resources, kind) {
			t.Errorf("Wazuh 4.14 does not know %s", p)
		}
		if seen[p.String()] {
			t.Errorf("%s twice", p)
		}
		seen[p.String()] = true
		if p.Purpose == "" {
			t.Errorf("%s has no purpose", p)
		}
		// The restart actions say why they are broader than their use
		if (p.Action == "manager:restart" || p.Action == "cluster:restart") != (p.Note != "") {
			t.Errorf("%s note %q", p, p.Note)
		}
	}
	// The inventory comes from the indexer: no API read of it
	if seen["syscollector:read on agent:id:*"] {
		t.Error("the role holds syscollector:read, which nothing uses")
	}
	n := 0
	for _, pol := range roles.API.Policies {
		// Its resources of one kind, and last one of the connection's name
		// that keeps two connections' policies apart (Wazuh refuses equal
		// bodies)
		last := len(pol.Resources) - 1
		if pol.Name == "" || last < 1 ||
			pol.Resources[last] != pol.Resources[0][:strings.LastIndexByte(pol.Resources[0], ':')]+":neodesk-<suffix>" {
			t.Errorf("policy %+v", pol)
			continue
		}
		// Every action on every resource it lists is one the role names:
		// a policy grants them all together
		for _, a := range pol.Actions {
			for _, res := range pol.Resources[:last] {
				if !seen[a+" on "+res] {
					t.Errorf("policy %s holds %s on %s, which the role does not list", pol.Name, a, res)
				}
				n++
			}
		}
	}
	if n != len(roles.API.Permissions) {
		t.Errorf("the policies hold %d permissions, the role %d", n, len(roles.API.Permissions))
	}
	// The indexer role reads the three patterns and nothing else
	if len(roles.Indexer.Indices) != 3 || strings.Join(roles.Indexer.Actions, ",") != "read" {
		t.Errorf("indexer role: %+v", roles.Indexer)
	}
	for _, p := range roles.Indexer.Indices {
		if !strings.HasPrefix(p.Probe, strings.TrimSuffix(p.Pattern, "*")) {
			t.Errorf("the probe %s is not in %s", p.Probe, p.Pattern)
		}
	}
}

// A permission holds when the action is allowed on the resource or on
// every resource and denied nowhere: a deny on one agent makes it a
// finding that names that agent.
func TestGrantsCheck(t *testing.T) {
	p := Permission{Action: "agent:read", Resource: "agent:id:*"}
	for _, tc := range []struct {
		name   string
		g      Grants
		ok     bool
		denied string
	}{
		{"nothing", Grants{}, false, ""},
		{"the resource", Grants{Actions: map[string]map[string]string{"agent:read": {"agent:id:*": "allow"}}}, true, ""},
		{"every resource", Grants{Actions: map[string]map[string]string{"agent:read": {"*:*:*": "allow"}}}, true, ""},
		{"one agent only", Grants{Actions: map[string]map[string]string{"agent:read": {"agent:id:001": "allow"}}}, false, ""},
		{"by group only", Grants{Actions: map[string]map[string]string{"agent:read": {"agent:group:*": "allow"}}}, false, ""},
		{"denied", Grants{Actions: map[string]map[string]string{"agent:read": {"agent:id:*": "deny", "*:*:*": "allow"}}}, false, "agent:id:*"},
		{"allowed but one agent denied", Grants{Actions: map[string]map[string]string{"agent:read": {"agent:id:*": "allow", "agent:id:003": "deny"}}}, false, "agent:id:003"},
		{"allowed but a group denied", Grants{Actions: map[string]map[string]string{"agent:read": {"*:*:*": "allow", "agent:group:lab": "deny", "agent:id:007": "deny"}}}, false, "agent:group:lab,agent:id:007"},
		{"another action denied", Grants{Actions: map[string]map[string]string{"agent:read": {"agent:id:*": "allow"}, "agent:delete": {"agent:id:*": "deny"}}}, true, ""},
		{"black mode, not named", Grants{Black: true}, true, ""},
		{"black mode, denied", Grants{Black: true, Actions: map[string]map[string]string{"agent:read": {"agent:id:*": "deny"}}}, false, "agent:id:*"},
		{"black mode, one agent denied", Grants{Black: true, Actions: map[string]map[string]string{"agent:read": {"agent:id:009": "deny"}}}, false, "agent:id:009"},
	} {
		ok, denied := tc.g.Check(p)
		if ok != tc.ok || strings.Join(denied, ",") != tc.denied {
			t.Errorf("%s: %v %v", tc.name, ok, denied)
		}
	}
}

// The token is kept until the exp of Wazuh's JWT, 15 minutes when the
// token says nothing.
func TestTokenExpiry(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	part := func(v string) string { return base64.RawURLEncoding.EncodeToString([]byte(v)) }
	jwt := part(`{"alg":"HS256"}`) + "." + part(`{"exp":1800000900,"sub":"neodesk"}`) + "." + part("sig")
	if got := tokenExpiry(jwt, now); !got.Equal(time.Unix(1_800_000_900, 0)) {
		t.Errorf("exp: %v", got)
	}
	for _, other := range []string{"recorded-wazuh-token", part("{}") + "." + part(`{"sub":"x"}`) + "." + part("s"), "a.b.c"} {
		if got := tokenExpiry(other, now); !got.Equal(now.Add(15 * time.Minute)) {
			t.Errorf("%q: %v", other, got)
		}
	}
}

// The labels of a connected agent, the refusal for one that is not
// connected, and the list with a never-connected agent, as Wazuh 4.14.11
// answered them; the sync stores the list's values as they are.
func TestV4AgentLabelsAndANeverConnectedAgent(t *testing.T) {
	f := newFake(t)
	s := testService(t, nil)
	c := clientOf(t, s, connect(t, s, f))
	ctx := t.Context()
	f.routes["GET /agents/002/config/agent/labels"] = "agent_labels"
	f.routes["GET /agents/001/config/agent/labels"] = "agent_labels_inactive"
	labels, err := c.AgentLabels(ctx, "002")
	if err != nil || labels[LabelDeviceID] != "123456789" || len(labels) != 2 {
		t.Errorf("labels: %v %v", labels, err)
	}
	if _, err := c.AgentLabels(ctx, "001"); !errors.Is(err, ErrAgentNotActive) {
		t.Errorf("not connected: %v", err)
	}
	// Wazuh lists an agent that vanished as active for some minutes more
	// (this answer is from 4.10.5): one such agent must not fail the sync
	f.routes["GET /agents/003/config/agent/labels"] = "agent_labels_unreachable"
	if _, err := c.AgentLabels(ctx, "003"); !errors.Is(err, ErrAgentNotActive) {
		t.Errorf("active but out of reach: %v", err)
	}
	if _, err := c.AgentLabels(ctx, "../security"); err == nil || f.count("GET /security") != 0 {
		t.Errorf("an id Wazuh doesn't give reached Wazuh: %v", err)
	}
	if c.ManagerAgent() != "000" {
		t.Error("manager agent")
	}
	f.routes["GET /agents"] = "agents_three"
	page, err := c.Agents(ctx, AgentQuery{})
	if err != nil || len(page.Agents) != 3 || page.Total != 3 {
		t.Fatalf("list: %+v %v", page, err)
	}
	never, ok := cleanAgent(page.Agents[1])
	if !ok || never.Status != "never_connected" || never.IP != "any" || never.Version != "" || never.LastKeepAliveMS != 0 ||
		never.OSName != "" || len(never.Groups) != 0 || never.Node != "unknown" || never.HiddenCount != 0 || never.RegisteredMS == 0 {
		t.Errorf("never connected: %+v", never)
	}
	manager, _ := cleanAgent(page.Agents[0])
	if manager.LastKeepAliveMS != 0 || manager.Version != "4.14.11" || manager.HiddenCount != 0 {
		t.Errorf("manager: %+v", manager)
	}
	live, _ := cleanAgent(page.Agents[2])
	if live.Status != "active" || live.IP != "10.213.0.20" || live.LastKeepAliveMS == 0 || strings.Join(live.Groups, ",") != "default" || live.HiddenCount != 0 {
		t.Errorf("connected: %+v", live)
	}
}

// A page with more agents than asked for is refused, not kept; the group
// filter goes to Wazuh as group=; the request counter of a context counts
// every HTTP request, the sign-in included.
func TestV4AgentPagesGroupsAndTheRequestCount(t *testing.T) {
	f := newFake(t)
	s := testService(t, nil)
	c := clientOf(t, s, connect(t, s, f))
	var n int64
	ctx := withRequestCounter(t.Context(), &n)
	f.routes["GET /agents"] = "agents_three"
	if _, err := c.Agents(ctx, AgentQuery{Limit: 2}); err == nil {
		t.Error("a page of 3 for a limit of 2 was taken")
	}
	if n != 2 {
		t.Errorf("requests counted: %d, want the sign-in and the page", n)
	}
	var query string
	f.handle = func(w http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.URL.Path == "/agents" {
			query = r.URL.RawQuery
		}
		return false
	}
	if _, err := c.Agents(ctx, AgentQuery{Group: "acme"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(query, "group=acme") || n != 3 {
		t.Errorf("query %q, %d requests", query, n)
	}
	if _, err := c.Agents(ctx, AgentQuery{Group: "a,b"}); err == nil {
		t.Error("a group name Wazuh doesn't allow was sent")
	}
}

// A role narrowed to an organization's group is checked as such: its
// own group allows, every agent allows too but is wider than needed,
// another group doesn't.
func TestGrantsOfANarrowedRole(t *testing.T) {
	p := Permission{Action: "agent:read", Resource: "agent:group:neodesk-acme"}
	grants := func(res string) Grants {
		return Grants{Actions: map[string]map[string]string{"agent:read": {res: "allow"}}}
	}
	for res, want := range map[string]bool{"agent:group:neodesk-acme": true, "agent:id:*": true, "agent:group:*": true,
		"agent:group:neodesk-globex": false, "agent:id:001": false} {
		if ok, _ := grants(res).Check(p); ok != want {
			t.Errorf("%s allows the group: %v, want %v", res, ok, want)
		}
	}
	if w := grants("agent:id:*").Wider(p); len(w) != 1 || w[0] != "agent:id:*" {
		t.Errorf("every agent is wider than the group: %v", w)
	}
	if w := grants("agent:group:neodesk-acme").Wider(p); len(w) != 0 {
		t.Errorf("the group itself is not wider: %v", w)
	}
	roles := v4RolesFor("x", V(4, 14, 11), "neodesk-acme")
	noted := map[string]bool{}
	// Taking its agent out of default needs the default group's
	// assignments (W104); the server's role has it on every group
	if !slices.ContainsFunc(roles.API.Permissions, func(p Permission) bool {
		return p.Action == "group:modify_assignments" && p.Resource == "group:id:default"
	}) {
		t.Error("the narrowed role can't take its agent out of the default group")
	}
	for _, perm := range roles.API.Permissions {
		if perm.Resource == "agent:id:*" || perm.Resource == "group:id:*" {
			t.Errorf("the narrowed role names %s", perm)
		}
		if perm.Note != "" {
			noted[perm.Action+" "+perm.Resource] = true
		}
	}
	// What Wazuh can't narrow, and the move out of the default group, are
	// said in the setup sheet
	for _, want := range []string{"agent:create *:*:*", "group:create *:*:*", "agent:modify_group agent:group:default"} {
		if !noted[want] {
			t.Errorf("the narrowed role says nothing next to %s", want)
		}
	}
	if len(noted) != 3 {
		t.Errorf("notes on %v", noted)
	}
}
