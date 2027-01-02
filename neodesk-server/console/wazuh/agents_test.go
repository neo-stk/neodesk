package wazuh

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// fakeAgents is a Wazuh 4.x that answers the agent list in pages of
// pageSize and the labels of active agents; everything else of Client is
// not called by the sync.
type fakeAgents struct {
	Client
	mu       sync.Mutex
	agents   []Agent
	labels   map[string]map[string]string
	pageSize int
	// failPage makes that page (from 0) fail; -1 none.
	failPage int
	// dropAfterFirst removes the first agent after the first page, as
	// when an agent is deleted while the sync pages.
	dropAfterFirst bool
	// hideManager leaves agent 000 out, as for a role narrowed to some
	// agents.
	hideManager bool
	pages       int
	labelReads  []string
	// groups are the groups the pages were asked for
	groups []string
	// info is what Info answers instead of a single manager wazuh.manager
	info *Info
	// reg is what the registration calls did (agent_rollout_test.go)
	reg fakeRegistry
	// hung are the agents that don't answer for their labels
	hung map[string]bool
	// up is the upgrade module (upgrades_test.go)
	up fakeUpgrades
}

func newFakeAgents(agents ...Agent) *fakeAgents {
	f := &fakeAgents{pageSize: 2, failPage: -1, labels: map[string]map[string]string{}}
	f.agents = append([]Agent{{ID: "000", Name: "wazuh.manager", Status: "active", Version: "Wazuh v4.14.11", IP: "127.0.0.1"}}, agents...)
	return f
}

func (f *fakeAgents) Info(context.Context) (Info, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.info != nil {
		return *f.info, nil
	}
	return Info{Hostname: "wazuh.manager", Version: V(4, 14, 11), Cluster: Cluster{Known: true}}, nil
}

func (f *fakeAgents) ManagerAgent() string { return "000" }

func (f *fakeAgents) Agents(ctx context.Context, q AgentQuery) (*AgentPage, error) {
	countRequest(ctx)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.groups = append(f.groups, q.Group)
	if len(q.IDs) > 0 && f.reg.failIDReads > 0 {
		f.reg.failIDReads--
		return nil, &RequestError{Target: TargetAPI, Kind: KindFailed, Status: 429, Message: "Wazuh's request limit."}
	}
	if len(q.IDs) > 0 && f.reg.failIDs {
		return nil, &RequestError{Target: TargetAPI, Kind: KindFailed, Status: 500, Message: "Wazuh failed with an internal error."}
	}
	page := f.pages
	f.pages++
	if page == f.failPage {
		return nil, &RequestError{Target: TargetAPI, Kind: KindFailed, Status: 500, Message: "Wazuh failed with an internal error."}
	}
	list := f.agents
	if f.hideManager {
		list = list[1:]
	}
	if f.dropAfterFirst && page == 1 {
		f.agents = append(f.agents[:1:1], f.agents[2:]...)
		list = f.agents
	}
	if q.Group != "" {
		var in []Agent
		for _, a := range list {
			if slices.Contains(a.Groups, q.Group) {
				in = append(in, a)
			}
		}
		list = in
	}
	if q.Name != "" || len(q.IDs) > 0 {
		var in []Agent
		for _, a := range list {
			if (q.Name == "" || a.Name == q.Name) && (len(q.IDs) == 0 || slices.Contains(q.IDs, a.ID)) {
				in = append(in, a)
			}
		}
		list = in
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	end := min(q.Offset+f.pageSize, len(list))
	out := &AgentPage{Total: len(list)}
	if q.Offset < len(list) {
		out.Agents = append([]Agent{}, list[q.Offset:end]...)
	}
	return out, nil
}

func (f *fakeAgents) AgentLabels(ctx context.Context, id string) (map[string]string, error) {
	countRequest(ctx)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.labelReads = append(f.labelReads, id)
	for _, a := range f.agents {
		if a.ID == id && a.Status != "active" {
			return nil, ErrAgentNotActive
		}
	}
	if f.hung[id] {
		return nil, apiError(500, []byte(`{"title":"Wazuh Internal Error","error":3021}`))
	}
	return f.labels[id], nil
}

func (f *fakeAgents) set(agents ...Agent) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.agents = append(f.agents[:1:1], agents...)
}

func (f *fakeAgents) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pages, f.failPage, f.dropAfterFirst, f.labelReads = 0, -1, false, nil
}

// fleet is a test server with organizations acme and globex and their
// devices, a service and a fake Wazuh per connection.
type fleet struct {
	t     *testing.T
	db    *store.DB
	s     *Service
	now   time.Time
	fakes map[string]*fakeAgents
	// made counts the connections made, for their addresses
	made int
	// audit holds the entries the service wrote on its own, as
	// action|details
	audit []string
}

func newFleet(t *testing.T, db *store.DB) *fleet {
	t.Helper()
	fl := &fleet{t: t, db: db, s: testService(t, db), now: time.UnixMilli(1_800_000_000_000), fakes: map[string]*fakeAgents{}}
	fl.s.o.Now = func() time.Time { return fl.now }
	fl.s.readBackWait = func(time.Duration) {}
	// The account the tests' rollouts run as, server-wide
	if _, err := db.Exec(t.Context(), `INSERT INTO users (username, password_hash, role) VALUES ('admin', 'x', 'admin')`); err != nil &&
		!strings.Contains(strings.ToLower(err.Error()), "unique") && !strings.Contains(strings.ToLower(err.Error()), "duplicate") {
		t.Fatal(err)
	}
	fl.s.o.Audit = func(ctx context.Context, action, details string) {
		fl.audit = append(fl.audit, action+"|"+details)
	}
	fl.s.clientFor = func(c *Connection) (Client, error) {
		f := fl.fakes[c.ID]
		if f == nil {
			return nil, errors.New("no fake for " + c.ID)
		}
		return f, nil
	}
	fl.exec(`INSERT INTO organizations (id, name, slug) VALUES ('acme', 'Acme', 'acme'), ('globex', 'Globex', 'globex')`)
	return fl
}

func (fl *fleet) exec(q string, args ...any) {
	fl.t.Helper()
	if _, err := fl.db.Exec(fl.t.Context(), q, args...); err != nil {
		fl.t.Fatalf("%s: %v", q, err)
	}
}

// device adds a device of an organization ("" for none).
func (fl *fleet) device(id, host, ip, org string) {
	fl.t.Helper()
	fl.exec(`INSERT INTO peers (id, hostname, ip) VALUES (?, ?, ?)`, id, host, ip)
	if org != "" {
		fl.exec(`INSERT INTO org_devices (org_id, device_id) VALUES (?, ?)`, org, id)
	}
}

func (fl *fleet) connection(scope, org string, agents ...Agent) (*Connection, *fakeAgents) {
	fl.t.Helper()
	// Each connection its own manager, unless a test says otherwise; an
	// organization's reads the group the fake agents are in
	fl.made++
	address := "https://wazuh.example.org:55000"
	if fl.made > 1 {
		address = fmt.Sprintf("https://wazuh-%d.example.org:55000", fl.made)
	}
	in := Input{Name: new("Wazuh " + scope + org), APIURL: new(address), Scope: new(scope), Sync: syncAgents(true)}
	if org != "" {
		in.OrgID, in.AgentGroup = new(org), new("default")
	}
	c, err := fl.s.Create(fl.t.Context(), in, "test")
	if err != nil {
		fl.t.Fatal(err)
	}
	f := newFakeAgents(agents...)
	fl.fakes[c.ID] = f
	return c, f
}

func (fl *fleet) sync(c *Connection) *SyncResult {
	fl.t.Helper()
	res, err := fl.s.SyncAgentsNow(fl.t.Context(), c.ID)
	if err != nil {
		fl.t.Fatal(err)
	}
	return res
}

func (fl *fleet) agent(c *Connection, id string) *AgentRow {
	fl.t.Helper()
	a, err := loadAgent(fl.t.Context(), fl.db, c.ID, id)
	if err != nil {
		fl.t.Fatalf("agent %s: %v", id, err)
	}
	return a
}

func (fl *fleet) suggestions(c *Connection) map[string]string {
	fl.t.Helper()
	rows, err := fl.db.Query(fl.t.Context(), `SELECT agent_id, device_id, state FROM wazuh_link_suggestions WHERE connection_id = ?`, c.ID)
	if err != nil {
		fl.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var a, d, st string
		if err := rows.Scan(&a, &d, &st); err != nil {
			fl.t.Fatal(err)
		}
		out[a+">"+d] = st
	}
	return out
}

func active(id, name, ip string) Agent {
	return Agent{ID: id, Name: name, IP: ip, RegisterIP: "any", Status: "active", Version: "Wazuh v4.14.11",
		LastKeepAlive: "2027-01-15T08:00:00+00:00", DateAdd: "2026-12-01T08:00:00+00:00", Groups: []string{"default"}, Node: "node01"}
}

// testKeyOf is the key NeoDesk issued for an agent in these tests.
func testKeyOf(agentID string) string { return strings.Repeat("a", 61) + agentID }

// register records that NeoDesk registered an agent for a device row,
// with the agent's registration time as the sync read it (or the one
// active() gives) and the fingerprint of testKeyOf.
func (fl *fleet) register(c *Connection, agentID, deviceID string) {
	fl.t.Helper()
	ctx := fl.t.Context()
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC).UnixMilli()
	if a, err := loadAgent(ctx, fl.db, c.ID, agentID); err == nil && a.RegisteredMS != 0 {
		at = a.RegisteredMS
	}
	var key string
	if err := fl.db.QueryRow(ctx, `SELECT `+deviceKey+` FROM peers p WHERE p.id = ?`, deviceID).Scan(&key); err != nil {
		fl.t.Fatal(err)
	}
	fl.exec(`DELETE FROM wazuh_registrations WHERE connection_id = ? AND agent_id = ?`, c.ID, agentID)
	fl.exec(`INSERT INTO wazuh_registrations (connection_id, agent_id, registered_ms, device_id, device_key, key_fp, created_ms) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		c.ID, agentID, at, deviceID, key, KeyFingerprint(testKeyOf(agentID)), fl.now.UnixMilli())
}

func (fl *fleet) next() { fl.now = fl.now.Add(AgentSyncEvery) }

// report stores a device's wazuh_agent report as its verified heartbeat
// does, received now, with the fingerprint of the key NeoDesk issued for
// the agent (testKeyOf); an empty agentID reports no agent.
func (fl *fleet) report(deviceID, agentID string) {
	fl.t.Helper()
	fl.reportAt(deviceID, agentID, KeyFingerprint(testKeyOf(agentID)), fl.now)
}

// reportKey reports the agent with the fingerprint of another key.
func (fl *fleet) reportKey(deviceID, agentID, key string) {
	fl.t.Helper()
	fl.reportAt(deviceID, agentID, KeyFingerprint(key), fl.now)
}

func (fl *fleet) reportAt(deviceID, agentID, fp string, at time.Time) {
	fl.t.Helper()
	payload := fmt.Sprintf(`{"v":1,"supported":true,"readable":true,"installed":%t,"managed":true,"agent_id":%q,"key_fp":%q}`, agentID != "", agentID, fp)
	fl.exec(`DELETE FROM device_telemetry_snapshots WHERE device_id = ? AND kind = 'wazuh_agent'`, deviceID)
	received := fl.db.Pick(at.UTC().Format("2006-01-02 15:04:05"), at.UTC().Format(time.RFC3339))
	fl.exec(`INSERT INTO device_telemetry_snapshots (device_id, kind, sample_id, status, payload, collected_at, received_at)
		VALUES (?, 'wazuh_agent', 's', 'ok', `+fl.db.Pick("?", "CAST(? AS JSONB)")+`, ?, ?)`, deviceID, payload, received, received)
}

// The sync stores every agent with its fields as Wazuh sent them, paged.
// An agent Wazuh stops listing is gone only after two complete syncs in a
// row missed it; its link ends then; it is removed after the grace
// period.
func TestAgentSyncStoresAgentsAndMarksThemGoneAfterTwoMisses(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		fl.device("100000001", "pc-01", "203.0.113.5:40000", "")
		a1 := active("001", "pc-01", "203.0.113.5")
		a1.OS = AgentOS{Name: "Microsoft Windows 11 Pro", Platform: "windows", Version: "10.0.26100", Arch: "x86_64"}
		c, f := fl.connection(ScopeServer, "", a1, active("002", "pc-02", "198.51.100.2"),
			Agent{ID: "003", Name: "pc-03", IP: "any", RegisterIP: "any", Status: "never_connected", DateAdd: "2026-12-01T08:00:00+00:00"})
		fl.sync(c)
		fl.register(c, "001", "100000001")
		fl.next()
		res := fl.sync(c)
		if !res.Complete || res.Agents != 4 || res.Total != 4 || res.Error != "" || res.Linked != 1 {
			t.Fatalf("sync: %+v", res)
		}
		got := fl.agent(c, "001")
		if got.Name != "pc-01" || got.IP != "203.0.113.5" || got.RegisterIP != "any" || got.Version != "4.14.11" || got.VersionNum != 4014011 ||
			got.Status != "active" || got.OSName != "Microsoft Windows 11 Pro" || got.OSPlatform != "windows" || got.OSArch != "x86_64" ||
			strings.Join(got.Groups, ",") != "default" || got.Node != "node01" || got.LastKeepAliveMS != time.Date(2027, 1, 15, 8, 0, 0, 0, time.UTC).UnixMilli() ||
			got.DeviceID != "100000001" || got.LinkKind != LinkRegistered || got.HiddenCount != 0 {
			t.Errorf("agent 001: %+v", got)
		}
		// 001 and 002 are deleted in Wazuh: one complete sync missing them
		// marks nothing
		f.set(Agent{ID: "003", Name: "pc-03", IP: "any", RegisterIP: "any", Status: "never_connected", DateAdd: "2026-12-01T08:00:00+00:00"})
		fl.next()
		if res := fl.sync(c); res.Gone != 0 || fl.agent(c, "001").GoneMS != 0 || fl.agent(c, "001").DeviceID != "100000001" {
			t.Fatalf("one miss: %+v", res)
		}
		// an incomplete run in between doesn't count
		f.reset()
		f.failPage = 0
		fl.next()
		if res := fl.sync(c); res.Complete {
			t.Fatalf("the failing run was complete: %+v", res)
		}
		f.reset()
		if fl.agent(c, "001").Missed != 1 {
			t.Errorf("an incomplete run counted as a miss: %+v", fl.agent(c, "001"))
		}
		fl.next()
		res = fl.sync(c)
		if res.Gone != 2 || res.Unlinked != 1 {
			t.Errorf("second miss: %+v", res)
		}
		if g := fl.agent(c, "001"); g.GoneMS != fl.now.UnixMilli() || g.DeviceID != "" {
			t.Errorf("001 gone: %+v", g)
		}
		fl.now = fl.now.Add(AgentGrace - time.Minute)
		fl.sync(c)
		if _, err := loadAgent(t.Context(), db, c.ID, "002"); err != nil {
			t.Errorf("002 within grace: %v", err)
		}
		fl.now = fl.now.Add(2 * time.Minute)
		if res := fl.sync(c); res.Removed != 2 {
			t.Errorf("after grace: %+v", res)
		}
		if _, err := loadAgent(t.Context(), db, c.ID, "002"); !errors.Is(err, ErrAgentNotFound) {
			t.Errorf("002 after its grace period: %v", err)
		}
	})
}

// A sync that read only part of the list counts no agent as missed, and
// its record keeps the last success: a failed page, a total that changed
// between pages, a list without the manager's own agent, a list over the
// cap of one connection.
func TestAgentSyncThatReadPartOfTheListMarksNothing(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		all := []Agent{active("001", "a1", ""), active("002", "a2", ""), active("003", "a3", ""), active("004", "a4", "")}
		c, f := fl.connection(ScopeServer, "", all...)
		if res := fl.sync(c); !res.Complete {
			t.Fatalf("first: %+v", res)
		}
		first, _ := fl.s.SyncStateOf(t.Context(), c.ID, SyncAgents)
		for name, prepare := range map[string]func(){
			"failed page":      func() { f.failPage = 1 },
			"total changed":    func() { f.dropAfterFirst = true },
			"no manager agent": func() { f.hideManager = true },
			"over the cap":     func() { maxAgentsPerConnection = 3 },
		} {
			f.reset()
			f.hideManager = false
			maxAgentsPerConnection = MaxAgentsPerConnection
			f.set(all...)
			prepare()
			fl.next()
			res := fl.sync(c)
			maxAgentsPerConnection = MaxAgentsPerConnection
			if res.Complete || res.Gone != 0 || (name == "over the cap") != res.Capped {
				t.Errorf("%s: %+v", name, res)
			}
			for _, id := range []string{"000", "001", "002", "003", "004"} {
				if a := fl.agent(c, id); a.GoneMS != 0 || a.Missed != 0 {
					t.Errorf("%s: agent %s counted as missed: %+v", name, id, a)
				}
			}
			st, _ := fl.s.SyncStateOf(t.Context(), c.ID, SyncAgents)
			if st.LastOKMS != first.LastOKMS || st.Complete {
				t.Errorf("%s: the record of the last success moved: %+v", name, st)
			}
		}
	})
}

// Values from Wazuh that fail their pattern are stored empty and
// counted, never stored raw: markup, control bytes, 10 kB.
func TestAgentSyncStoresNoHostileValues(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		long := strings.Repeat("A", 10<<10)
		c, f := fl.connection(ScopeServer, "", Agent{
			ID: "001", Name: "<script>alert(1)</script>", IP: "10.0.0.1\x00evil", RegisterIP: long, Status: "active\r\nX-Evil: 1",
			Version: "Wazuh v4.14.11<b>", LastKeepAlive: long, DateAdd: "yesterday", Node: "node\x1b[31m",
			OS:     AgentOS{Name: "<img src=x onerror=alert(1)>", Platform: long, Version: "1\n2", Arch: "x86_64;rm -rf"},
			Groups: []string{"default", "<b>g</b>", long},
		}, Agent{ID: "../etc", Name: "bad-id", Status: "active"}, Agent{ID: "002", Name: long, Status: "active"})
		f.labels["002"] = map[string]string{LabelDeviceID: "<script>"}
		res := fl.sync(c)
		a := fl.agent(c, "001")
		if a.Name != "" || a.IP != "" || a.RegisterIP != "" || a.Status != "" || a.Version != "" || a.LastKeepAliveMS != 0 ||
			a.RegisteredMS != 0 || a.Node != "" || a.OSName != "" || a.OSPlatform != "" || a.OSVersion != "" || a.OSArch != "" ||
			strings.Join(a.Groups, ",") != "default" || a.HiddenCount != 14 {
			t.Errorf("stored: %+v", a)
		}
		if b := fl.agent(c, "002"); b.Name != "" || b.HiddenCount != 1 || b.LabelDeviceID != "" {
			t.Errorf("10 kB name: %+v", b)
		}
		if _, err := loadAgent(t.Context(), db, c.ID, "../etc"); !errors.Is(err, ErrAgentNotFound) {
			t.Errorf("an agent with an id Wazuh doesn't give is stored: %v", err)
		}
		if res.Hidden != 17 || res.LabelsRead != 1 {
			t.Errorf("sync: %+v", res)
		}
	})
}

// The label is no proof (W60): it is the strongest suggestion, for a
// device the connection sees only, never applied by the sync and never
// displacing a person's link. Confirming it links.
func TestLabelIsASuggestionNeverALink(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		fl.device("100000001", "acme-pc", "", "acme")
		fl.device("100000002", "globex-pc", "", "globex")
		fl.device("100000003", "deleted-pc", "", "acme")
		fl.device("100000004", "other-acme-pc", "", "acme")
		fl.exec(db.Pick(`UPDATE peers SET soft_deleted = 1 WHERE id = '100000003'`, `UPDATE peers SET soft_deleted = TRUE WHERE id = '100000003'`))
		labels := map[string]map[string]string{
			"001": {LabelDeviceID: "100000001"}, // acme's own
			"002": {LabelDeviceID: "100000002"}, // globex's
			"003": {LabelDeviceID: "100000003"}, // deleted
			"004": {LabelDeviceID: "999999999"}, // unknown
			"005": {LabelDeviceID: "100000004"}, // linked by a person to 006
		}
		agents := []Agent{active("001", "a1", ""), active("002", "a2", ""), active("003", "a3", ""), active("004", "a4", ""),
			active("005", "a5", ""), active("006", "other-acme-pc", "")}
		acme, fa := fl.connection(ScopeOrganization, "acme", agents...)
		fa.labels = labels
		fl.sync(acme)
		if _, err := fl.s.Link(t.Context(), acme.ID, "006", "100000004", "admin"); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			fl.next()
			if res := fl.sync(acme); res.Linked != 0 {
				t.Fatalf("the sync linked by a label: %+v", res)
			}
		}
		got := fl.suggestions(acme)
		if got["001>100000001"] != "open" || len(got) != 1 {
			t.Errorf("acme's suggestions: %v", got)
		}
		if a := fl.agent(acme, "006"); a.DeviceID != "100000004" || a.LinkKind != LinkManual {
			t.Errorf("a label displaced a person's link: %+v", a)
		}
		list, _ := fl.s.Suggestions(t.Context(), acme.ID, "", 0, 0)
		if sg := list.Suggestions[0]; sg.Score != LabelScore || strings.Join(sg.Reasons, ",") != ReasonLabel || sg.OrgID != "acme" {
			t.Errorf("label suggestion: %+v", sg)
		}
		out, err := fl.s.Confirm(t.Context(), acme.ID, []Pair{{AgentID: "001", DeviceID: "100000001"}}, "admin")
		if err != nil || out[0].Outcome != "confirmed" {
			t.Fatalf("confirm: %+v %v", out, err)
		}
		if a := fl.agent(acme, "001"); a.DeviceID != "100000001" || a.LinkKind != LinkConfirmed || a.OrgID != "acme" {
			t.Errorf("confirmed label: %+v", a)
		}

		// On a connection of the server the label of an agent can name any
		// device, but it stays a suggestion there too
		server, fs := fl.connection(ScopeServer, "", agents...)
		fs.labels = labels
		fl.sync(server)
		if got := fl.suggestions(server); got["002>100000002"] != "open" || fl.agent(server, "002").DeviceID != "" {
			t.Errorf("server's connection: %v, %+v", got, fl.agent(server, "002"))
		}
	})
}

// NeoDesk's registration and the device's own report link exactly, the
// report beats
// the registration; two agents with the same proof link neither unless
// one is connected and the other isn't. A proof that replaces a person's
// link says so: an audit entry and a note of the sync.
func TestProofsLinkAndSayWhichLinkTheyReplaced(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		fl.device("100000001", "pc-01", "", "acme")
		fl.device("100000002", "pc-02", "", "")
		c, f := fl.connection(ScopeServer, "", active("001", "x1", ""), active("002", "x2", ""), active("003", "x3", ""), active("004", "x4", ""))
		fl.sync(c)
		fl.register(c, "001", "100000001")
		fl.register(c, "002", "100000001")
		fl.next()
		fl.sync(c)
		if fl.agent(c, "001").DeviceID != "" || fl.agent(c, "002").DeviceID != "" {
			t.Error("two connected agents with one registration: one was linked")
		}
		// A person links 003 to device 2; then NeoDesk registers 004 for it
		ctx := t.Context()
		if _, err := fl.s.Link(ctx, c.ID, "003", "100000002", "admin"); err != nil {
			t.Fatal(err)
		}
		fl.register(c, "004", "100000002")
		fl.report("100000001", "001")
		fl.next()
		res := fl.sync(c)
		if a := fl.agent(c, "004"); a.DeviceID != "100000002" || a.LinkKind != LinkRegistered {
			t.Errorf("registered: %+v", a)
		}
		if a := fl.agent(c, "003"); a.DeviceID != "" {
			t.Errorf("the person's link stayed next to the proof: %+v", a)
		}
		if a := fl.agent(c, "001"); a.DeviceID != "100000001" || a.LinkKind != LinkReported || a.OrgID != "acme" {
			t.Errorf("reported beats registered: %+v", a)
		}
		want := "agent 004 linked to device 100000002 by NeoDesk's registration; it replaced the manual link of agent 003"
		if len(res.Notes) != 1 || res.Notes[0] != want {
			t.Errorf("notes: %q", res.Notes)
		}
		if len(fl.audit) != 1 || !strings.HasPrefix(fl.audit[0], "wazuh_agent_linked|") || !strings.HasSuffix(fl.audit[0], want) {
			t.Errorf("audit: %q", fl.audit)
		}
		if st, _ := fl.s.SyncStateOf(ctx, c.ID, SyncAgents); len(st.Notes) != 1 || st.Notes[0] != want {
			t.Errorf("stored notes: %+v", st.Notes)
		}
		// Without the report, 002 disconnects: the connected 001 wins
		fl.report("100000001", "")
		f.set(active("001", "x1", ""), Agent{ID: "002", Name: "x2", Status: "disconnected"}, active("003", "x3", ""), active("004", "x4", ""))
		fl.next()
		fl.sync(c)
		if a := fl.agent(c, "001"); a.DeviceID != "100000001" || a.LinkKind != LinkRegistered {
			t.Errorf("connected agent of two with one registration: %+v", a)
		}
	})
}

// A run with very many notes keeps the first of them and says how many
// more there were.
func TestASyncWithVeryManyNotesKeepsTheFirst(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		c, _ := fl.connection(ScopeServer, "")
		c, err := loadConnection(t.Context(), db, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := fl.s.claimSyncFor(t.Context(), c.ID, SyncAgents, "t", time.Minute); err != nil {
			t.Fatal(err)
		}
		notes := make([]string, maxStoredNotes+10)
		for i := range notes {
			notes[i] = fmt.Sprintf("%d: %s", i, strings.Repeat("n", 200))
		}
		fl.s.storeSync(t.Context(), c, &syncRun{connID: c.ID, gen: c.InventoryGen, token: "t", kind: SyncAgents, db: db}, SyncAgents, fl.now, &SyncResult{Notes: notes})
		st, err := fl.s.SyncStateOf(t.Context(), c.ID, SyncAgents)
		if err != nil || len(st.Notes) != maxStoredNotes+1 || st.Notes[0] != notes[0] || st.Notes[maxStoredNotes] != "and 10 more" {
			t.Errorf("%d stored notes: %q %v", len(st.Notes), st.Notes, err)
		}
	})
}

// An agent is its id together with its registration: a new registration
// under the same id starts afresh, without the old link, proofs,
// refusals, label or suggestions. Pointing the connection at another
// manager, or another group, drops what was read.
func TestAgentIdentityAndRepoint(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		fl.device("100000001", "pc-01", "", "")
		fl.device("100000002", "pc-02", "", "")
		c, f := fl.connection(ScopeServer, "", active("001", "pc-01", ""), active("002", "pc-02", ""))
		f.labels["001"] = map[string]string{LabelDeviceID: "100000001"}
		fl.sync(c)
		ctx := t.Context()
		if _, err := fl.s.Link(ctx, c.ID, "001", "100000001", "admin"); err != nil {
			t.Fatal(err)
		}
		if _, err := fl.s.Reject(ctx, c.ID, []Pair{{AgentID: "002", DeviceID: "100000002"}}, "admin"); err != nil {
			t.Fatal(err)
		}
		// Wazuh gives both ids to new registrations
		re1, re2 := active("001", "pc-01", ""), active("002", "pc-02", "")
		re1.DateAdd, re2.DateAdd = "2026-12-20T08:00:00+00:00", "2026-12-20T08:00:00+00:00"
		f.set(re1, re2)
		f.labels = map[string]map[string]string{}
		fl.next()
		res := fl.sync(c)
		if res.Reregistered != 2 {
			t.Errorf("sync: %+v", res)
		}
		if a := fl.agent(c, "001"); a.DeviceID != "" || a.LabelDeviceID != "" || a.LinkKind != "" ||
			a.RegisteredMS != time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC).UnixMilli() {
			t.Errorf("the new 001 inherited: %+v", a)
		}
		if got := fl.suggestions(c); got["002>100000002"] != "open" || got["001>100000001"] != "open" {
			t.Errorf("the new agents' suggestions: %v", got)
		}
		// Another group: what was read goes
		if _, _, err := fl.s.Update(ctx, c.ID, Input{AgentGroup: new("acme")}); err != nil {
			t.Fatal(err)
		}
		if n, _ := countRows(t, db, `SELECT COUNT(*) FROM wazuh_agents WHERE connection_id = ?`, c.ID); n != 0 {
			t.Errorf("rows after the group changed: %d", n)
		}
		if n, _ := countRows(t, db, `SELECT COUNT(*) FROM wazuh_link_suggestions WHERE connection_id = ?`, c.ID); n != 0 {
			t.Errorf("suggestions after the group changed: %d", n)
		}
		// Another manager: the same
		fl.next()
		fl.sync(c)
		if _, _, err := fl.s.Update(ctx, c.ID, Input{APIURL: new("https://other.example.org:55000"), APIUser: new("neodesk"), APIPassword: new("Other-Passw0rd.")}); err != nil {
			t.Fatal(err)
		}
		if n, _ := countRows(t, db, `SELECT COUNT(*) FROM wazuh_agents WHERE connection_id = ?`, c.ID); n != 0 {
			t.Errorf("rows after the address changed: %d", n)
		}
	})
}

func countRows(t *testing.T, db *store.DB, q string, args ...any) (int, error) {
	t.Helper()
	var n int
	err := db.QueryRow(t.Context(), q, args...).Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	return n, err
}

// The sync reads only the agents of the connection's group, and a list
// of a group is complete without the manager's own agent.
func TestAgentGroupNarrowsTheSync(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		in, out := active("001", "a1", ""), active("002", "a2", "")
		in.Groups = []string{"default", "acme"}
		c, f := fl.connection(ScopeServer, "", in, out)
		if _, _, err := fl.s.Update(t.Context(), c.ID, Input{AgentGroup: new("acme")}); err != nil {
			t.Fatal(err)
		}
		res := fl.sync(c)
		if !res.Complete || res.Agents != 1 || f.groups[0] != "acme" {
			t.Errorf("group sync: %+v, asked %v", res, f.groups)
		}
		if _, err := loadAgent(t.Context(), db, c.ID, "002"); !errors.Is(err, ErrAgentNotFound) {
			t.Errorf("an agent outside the group was stored: %v", err)
		}
		if _, _, err := fl.s.Update(t.Context(), c.ID, Input{AgentGroup: new("<b>")}); err == nil {
			t.Error("a group name with markup was taken")
		}
	})
}

// A person's change that lands while the sync works stays: the sync
// writes only rows that are as it read them. One linked agent per device
// is a constraint of the database.
func TestPersonsChangeDuringASyncSurvives(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		fl.device("100000001", "pc-01", "", "")
		fl.device("100000002", "pc-02", "", "")
		c, _ := fl.connection(ScopeServer, "", active("001", "x1", ""), active("002", "x2", ""))
		fl.sync(c)
		fl.register(c, "001", "100000001")
		fl.next()
		fl.sync(c)
		ctx := t.Context()
		// NeoDesk registers 001 for device 2 now; while the next sync works
		// a person unlinks 001
		fl.register(c, "001", "100000002")
		fl.s.beforeRelinkWrite = func() {
			if _, _, err := fl.s.Unlink(ctx, c.ID, "001", "admin"); err != nil {
				t.Errorf("unlink during the sync: %v", err)
			}
		}
		fl.next()
		fl.sync(c)
		fl.s.beforeRelinkWrite = nil
		if a := fl.agent(c, "001"); a.DeviceID != "" || a.RefusedProof != "registered:100000002" {
			t.Errorf("the sync undid the person's unlink: %+v", a)
		}
		fl.next()
		fl.sync(c)
		if a := fl.agent(c, "001"); a.DeviceID != "" {
			t.Errorf("a refused proof was applied again: %+v", a)
		}
		// The database refuses a second link to one device
		if _, err := fl.s.Link(ctx, c.ID, "002", "100000001", "admin"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(ctx, `UPDATE wazuh_agents SET device_id = '100000001' WHERE connection_id = ? AND agent_id = '001'`, c.ID); err == nil {
			t.Error("two agents linked to one device")
		}
	})
}

// Suggestions never link by themselves and never cross the scope: two
// organizations with machines of the same name each get only their own.
// Two candidates both wait for a person.
func TestSuggestionsNeverLinkAndNeverCrossOrganizations(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		fl.device("100000001", "PC-01.acme.local", "203.0.113.5:4000", "acme")
		fl.device("100000002", "pc-01", "198.51.100.9:4000", "globex")
		fl.device("100000003", "pc-01", "", "globex")
		agents := []Agent{active("001", "pc-01", "203.0.113.5")}
		acme, _ := fl.connection(ScopeOrganization, "acme", agents...)
		if res := fl.sync(acme); res.Linked != 0 || fl.agent(acme, "001").DeviceID != "" {
			t.Fatalf("a suggestion was applied: %+v", res)
		}
		if got := fl.suggestions(acme); len(got) != 1 || got["001>100000001"] != "open" {
			t.Errorf("acme's suggestions: %v", got)
		}
		list, err := fl.s.Suggestions(t.Context(), acme.ID, "", 0, 0)
		if err != nil || len(list.Suggestions) != 1 {
			t.Fatalf("list: %+v %v", list, err)
		}
		if sg := list.Suggestions[0]; sg.Score != ShortNameScore+AddressScore || strings.Join(sg.Reasons, ",") != "short_name,address" ||
			sg.OrgID != "acme" || sg.Candidates != 1 || sg.DeviceName != "PC-01.acme.local" {
			t.Errorf("acme's suggestion: %+v", sg)
		}
		globex, _ := fl.connection(ScopeOrganization, "globex", agents...)
		fl.sync(globex)
		got := fl.suggestions(globex)
		if len(got) != 2 || got["001>100000002"] != "open" || got["001>100000003"] != "open" {
			t.Errorf("globex's suggestions: %v", got)
		}
		for range 3 {
			fl.next()
			fl.sync(globex)
		}
		if fl.agent(globex, "001").DeviceID != "" {
			t.Error("two candidates linked by themselves")
		}
	})
}

// Bulk confirm links each pair on its own: a conflict (the device of
// another pair in the same request) leaves the rest done. A rejected
// suggestion stays rejected; unlinking a proven link keeps it unlinked.
func TestBulkConfirmWithAConflictRejectAndUnlink(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		fl.device("100000001", "pc-01", "", "acme")
		fl.device("100000002", "pc-02", "", "acme")
		fl.device("100000003", "pc-03", "", "acme")
		c, _ := fl.connection(ScopeServer, "", active("001", "pc-01", ""), active("002", "pc-02", ""), active("003", "pc-03", ""),
			active("004", "pc-01", ""), active("005", "pc-05", ""))
		fl.sync(c)
		fl.register(c, "005", "100000003")
		fl.next()
		fl.sync(c)
		ctx := t.Context()
		out, err := fl.s.Confirm(ctx, c.ID, []Pair{{AgentID: "001", DeviceID: "100000001"}, {AgentID: "004", DeviceID: "100000001"}, {AgentID: "002", DeviceID: "100000002"}, {AgentID: "003", DeviceID: "100000003"}, {AgentID: "002", DeviceID: "999"}}, "admin")
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, o := range out {
			got = append(got, o.AgentID+":"+o.Outcome+":"+o.OrgID)
		}
		if strings.Join(got, ",") != "001:confirmed:acme,004:conflict:acme,002:confirmed:acme,003:not_found:acme,002:not_found:" {
			t.Errorf("outcomes: %v", got)
		}
		if a := fl.agent(c, "001"); a.DeviceID != "100000001" || a.LinkKind != LinkConfirmed || a.LinkedBy != "admin" || a.OrgID != "acme" {
			t.Errorf("001: %+v", a)
		}
		if _, was, err := fl.s.Unlink(ctx, c.ID, "005", "admin"); err != nil || was != "100000003" {
			t.Fatalf("unlink: %q %v", was, err)
		}
		fl.next()
		fl.sync(c)
		if a := fl.agent(c, "005"); a.DeviceID != "" || a.RefusedProof != "registered:100000003" {
			t.Errorf("an unlinked proof came back: %+v", a)
		}
		if st := fl.suggestions(c)["003>100000003"]; st != "open" {
			t.Fatalf("pc-03 is free again, 003 should be suggested: %v", fl.suggestions(c))
		}
		out, _ = fl.s.Reject(ctx, c.ID, []Pair{{AgentID: "003", DeviceID: "100000003"}}, "admin")
		if out[0].Outcome != "rejected" || out[0].OrgID != "acme" {
			t.Errorf("reject: %+v", out)
		}
		for range 2 {
			fl.next()
			fl.sync(c)
		}
		if st := fl.suggestions(c)["003>100000003"]; st != "rejected" {
			t.Errorf("rejected suggestion: %q", st)
		}
		if _, err := fl.s.Link(ctx, c.ID, "004", "100000001", "admin"); !errors.Is(err, ErrLinkConflict) {
			t.Errorf("manual link to a taken device: %v", err)
		}
		if _, err := fl.s.Link(ctx, c.ID, "004", "123", "admin"); !errors.Is(err, ErrDeviceNotVisible) {
			t.Errorf("manual link to an unknown device: %v", err)
		}
	})
}

// A link holds only while the device's organization fits: a device moved
// to another organization shows nothing on the device read, also with the
// sync off; the next sync ends the link.
func TestLinkOfAMovedDeviceIsNotShown(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		fl.device("100000001", "pc-01", "", "acme")
		acme, _ := fl.connection(ScopeOrganization, "acme", active("001", "pc-01", ""))
		server, _ := fl.connection(ScopeServer, "", active("001", "pc-01", ""))
		ctx := t.Context()
		for _, c := range []*Connection{acme, server} {
			fl.sync(c)
			if _, err := fl.s.Link(ctx, c.ID, "001", "100000001", "admin"); err != nil {
				t.Fatal(err)
			}
		}
		if got, _ := fl.s.DeviceAgents(ctx, "100000001"); len(got) != 2 {
			t.Fatalf("before the move: %+v", got)
		}
		// The device moves to globex behind the console's back (no hook ran)
		fl.exec(`UPDATE org_devices SET org_id = 'globex' WHERE device_id = '100000001'`)
		if got, _ := fl.s.DeviceAgents(ctx, "100000001"); len(got) != 0 {
			t.Errorf("after the move: %+v", got)
		}
		cov, _ := fl.s.Coverage(ctx, server.ID)
		if cov.DevicesWithoutAgent != 1 {
			t.Errorf("coverage counts the moved device's link: %+v", cov.CoverageNumbers)
		}
		fl.next()
		fl.sync(acme)
		fl.sync(server)
		if fl.agent(acme, "001").DeviceID != "" || fl.agent(server, "001").DeviceID != "" {
			t.Error("the sync kept a link of a moved device")
		}
	})
}

// The coverage numbers of a hand-made fleet, per connection and per
// organization; the outdated filter both ways.
// Devices that can't be read are an error. Counted as none, the page would
// say that no device lacks an agent.
func TestCoverageFailsWhenTheDevicesCannotBeRead(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		fl.device("100000001", "acme-1", "", "acme")
		c, _ := fl.connection(ScopeServer, "")
		if cov, err := fl.s.Coverage(t.Context(), c.ID); err != nil || cov.Devices != 1 {
			t.Fatalf("%+v %v, want one device", cov, err)
		}
		fl.exec(`ALTER TABLE org_devices RENAME TO org_devices_away`)
		if cov, err := fl.s.Coverage(t.Context(), c.ID); err == nil {
			t.Errorf("%d devices and no error", cov.Devices)
		}
	})
}

func TestCoverageNumbers(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		fl.device("100000001", "acme-1", "", "acme")
		fl.device("100000002", "acme-2", "", "acme")
		fl.device("100000003", "acme-3", "", "acme")
		fl.device("100000004", "globex-1", "", "globex")
		fl.device("100000005", "Öse-1", "", "")
		fl.device("100000006", "gone-1", "", "acme")
		fl.exec(db.Pick(`UPDATE peers SET soft_deleted = 1 WHERE id = '100000006'`, `UPDATE peers SET soft_deleted = TRUE WHERE id = '100000006'`))
		old := active("002", "acme-2", "")
		old.Version = "Wazuh v4.10.5"
		disc1 := Agent{ID: "003", Name: "x3", Status: "disconnected", Version: "Wazuh v4.14.11", LastKeepAlive: "2027-01-10T00:00:00+00:00"}
		disc2 := Agent{ID: "004", Name: "globex-1", Status: "disconnected", Version: "Wazuh v4.9.0", LastKeepAlive: "2027-01-12T00:00:00+00:00"}
		c, _ := fl.connection(ScopeServer, "", active("001", "acme-1", ""), old, disc1, disc2,
			Agent{ID: "005", Name: "x5", Status: "never_connected"}, Agent{ID: "006", Name: "x6", Status: "pending"})
		fl.sync(c)
		fl.register(c, "001", "100000001")
		fl.register(c, "002", "100000002")
		fl.next()
		fl.sync(c)
		if _, err := fl.s.Link(t.Context(), c.ID, "004", "100000004", "admin"); err != nil {
			t.Fatal(err)
		}
		cov, err := fl.s.Coverage(t.Context(), c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if cov.Devices != 5 || cov.DevicesWithoutAgent != 2 || cov.Agents != 7 || cov.AgentsWithoutDevice != 3 || cov.Active != 3 ||
			cov.Disconnected != 2 || cov.Pending != 1 || cov.NeverConnected != 1 || cov.Outdated != 2 || cov.ManagerVersion != "4.14.11" ||
			int64(cov.DisconnectedSince) != time.Date(2027, 1, 10, 0, 0, 0, 0, time.UTC).UnixMilli() || cov.ManagerAgentID != "000" ||
			cov.LastSyncOKAt == 0 || !cov.LastSyncComplete {
			t.Errorf("coverage: %+v", cov)
		}
		byOrg := map[string]OrgCoverage{}
		for _, o := range cov.Organizations {
			byOrg[o.OrgID] = o
		}
		if a := byOrg["acme"]; a.Devices != 3 || a.DevicesWithoutAgent != 1 || a.Agents != 2 || a.AgentsWithoutDevice != 0 || a.Outdated != 1 {
			t.Errorf("acme: %+v", a)
		}
		if g := byOrg["globex"]; g.Devices != 1 || g.DevicesWithoutAgent != 0 || g.Agents != 1 || g.Disconnected != 1 || g.Outdated != 1 {
			t.Errorf("globex: %+v", g)
		}
		if n := byOrg[""]; n.Devices != 1 || n.DevicesWithoutAgent != 1 || n.Agents != 4 || n.AgentsWithoutDevice != 3 || n.NeverConnected != 1 || n.Pending != 1 {
			t.Errorf("no organization: %+v", n)
		}
		// The same devices counted for an account, all and Acme's
		if got, err := fl.s.DeviceCoverageOf(t.Context(), nil, false, nil); err != nil ||
			*got != (DeviceCoverage{Devices: 5, Linked: 3, WithoutAgent: 2, Disconnected: 1, Outdated: 2}) {
			t.Errorf("devices by agent: %+v %v", got, err)
		}
		acme := []string{"100000001", "100000002", "100000003"}
		if got, err := fl.s.DeviceCoverageOf(t.Context(), acme, true, []string{c.ID}); err != nil ||
			*got != (DeviceCoverage{Devices: 3, Linked: 2, WithoutAgent: 1, Outdated: 1}) {
			t.Errorf("Acme's devices by agent: %+v %v", got, err)
		}
		if got, err := fl.s.DeviceCoverageOf(t.Context(), acme, true, []string{}); err != nil || *got != (DeviceCoverage{}) {
			t.Errorf("an account that reads no connection counts %+v %v", got, err)
		}
		// The devices without an agent, a page at a time
		without := func(search string, offset, limit int, devices []string) string {
			t.Helper()
			list, err := fl.s.DevicesWithoutAgent(t.Context(), c.ID, search, offset, limit, devices, devices != nil)
			if err != nil {
				t.Fatal(err)
			}
			out := strconv.Itoa(list.Total)
			for _, d := range list.Devices {
				out += " " + d.DeviceID + "=" + d.DeviceName
			}
			return out
		}
		for _, c := range []struct {
			search        string
			offset, limit int
			devices       []string
			want          string
		}{
			{"", 0, 50, nil, "2 100000003=acme-3 100000005=Öse-1"},
			{"", 1, 1, nil, "2 100000005=Öse-1"},
			{"öSE", 0, 50, nil, "1 100000005=Öse-1"},
			{"%", 0, 50, nil, "0"},
			{"", 0, 50, acme, "1 100000003=acme-3"},
			{"", 1, 50, acme, "1"},
			{"", 0, 50, []string{}, "0"},
		} {
			if got := without(c.search, c.offset, c.limit, c.devices); got != c.want {
				t.Errorf("without an agent, %+v: %s", c, got)
			}
		}
		if list, _ := fl.s.Agents(t.Context(), c.ID, AgentFilter{Outdated: "yes"}); list.Total != 2 {
			t.Errorf("outdated=yes: %+v", list)
		}
		if list, _ := fl.s.Agents(t.Context(), c.ID, AgentFilter{Outdated: "no"}); list.Total != 5 {
			t.Errorf("outdated=no: %+v", list)
		}
		list, _ := fl.s.Agents(t.Context(), c.ID, AgentFilter{Linked: "no", Status: []string{"disconnected"}})
		if list.Total != 1 || list.Agents[0].AgentID != "003" {
			t.Errorf("unlinked disconnected: %+v", list)
		}
		devs, err := fl.s.DeviceAgents(t.Context(), "100000004")
		if err != nil || len(devs) != 1 || devs[0].AgentID != "004" || !devs[0].Outdated || devs[0].LinkKind != LinkManual {
			t.Errorf("device agents: %+v %v", devs, err)
		}
		var org sql.NullString
		_ = db.QueryRow(t.Context(), `SELECT org_id FROM wazuh_syncs WHERE connection_id = ?`, c.ID).Scan(&org)
		if org.Valid {
			t.Errorf("a server connection's sync record names an organization: %v", org)
		}
	})
}

// The label reads of one sync share half the connection's budget for the
// time between two syncs with the listing; the rest wait for the next
// sync, and a read label is read again only after LabelRecheck. The
// request count is what went out (the fake counts like the transport).
func TestLabelReadsStayWithinTheBudget(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		var agents []Agent
		for i := range 30 {
			agents = append(agents, active(fmt.Sprintf("1%03d", i), fmt.Sprintf("h%03d", i), ""))
		}
		c, f := fl.connection(ScopeServer, "", agents...)
		f.pageSize = 500
		budget := 4
		if _, _, err := fl.s.Update(t.Context(), c.ID, Input{Budget: &budget}); err != nil {
			t.Fatal(err)
		}
		res := fl.sync(c)
		if res.LabelsRead != 9 || res.LabelsLeft != 21 || res.Requests != 10 {
			t.Errorf("first: %+v", res)
		}
		total := res.LabelsRead
		for range 3 {
			fl.next()
			total += fl.sync(c).LabelsRead
		}
		fl.next()
		if res := fl.sync(c); total != 30 || res.LabelsRead != 0 || res.Requests != 1 {
			t.Errorf("later: %d read, %+v", total, res)
		}
		fl.now = fl.now.Add(LabelRecheck)
		if res := fl.sync(c); res.LabelsRead != 9 {
			t.Errorf("after the recheck time: %+v", res)
		}
	})
}

// An agent that doesn't answer for its labels holds Wazuh's API up for a
// minute. The sync names it and is complete, and the next one goes on with
// the agents behind it and asks that agent last. From its second miss in a
// row on it is asked after growing pauses, or at once when a person starts
// the sync or when it was disconnected in between.
func TestAnAgentThatHangsDoesNotStopTheOthers(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		c, f := fl.connection(ScopeServer, "", active("001", "pc-01", ""), active("002", "pc-02", ""), active("003", "pc-03", ""))
		f.pageSize = 500
		f.hung = map[string]bool{"001": true}
		f.labels["001"], f.labels["003"] = map[string]string{LabelDeviceID: "one"}, map[string]string{LabelDeviceID: "three"}
		step := func(what string, after time.Duration, asked string, read int) *SyncResult {
			t.Helper()
			fl.now = fl.now.Add(after)
			f.reset()
			res := fl.sync(c)
			if got := strings.Join(f.labelReads, " "); got != asked || res.LabelsRead != read || !res.Complete || res.Error != "" {
				t.Errorf("%s: asked %q, want %q; %+v", what, got, asked, res)
			}
			return res
		}
		res := step("the first sync", 0, "001", 0)
		named := func(res *SyncResult) bool {
			return len(res.Notes) == 1 && strings.Contains(res.Notes[0], "no answer in time when it asked agent 001 (pc-01) for its labels")
		}
		if !named(res) || res.LabelsLeft != 3 {
			t.Errorf("the agent isn't named: %+v", res)
		}
		if res := step("the next one", AgentSyncEvery, "002 003 001", 2); !named(res) || res.LabelsLeft != 1 {
			t.Errorf("the agent that missed it twice isn't named: %+v", res)
		}
		if a := fl.agent(c, "003"); a.LabelDeviceID != "three" {
			t.Errorf("agent 003 has the label %q", a.LabelDeviceID)
		}
		if res := step("while it waits", 30*time.Minute, "", 0); !named(res) || res.LabelsLeft != 1 {
			t.Errorf("the agent that waits isn't named: %+v", res)
		}
		fl.exec(`UPDATE wazuh_agents SET label_read_ms = 0 WHERE agent_id = '002'`)
		step("after an hour", time.Hour, "002 001", 1)
		step("an hour later", time.Hour, "", 0)
		step("after two hours", 2*time.Hour, "001", 0)
		// Sync now asks it although it waits, and the next wait is an hour
		fl.now = fl.now.Add(AgentSyncEvery)
		f.reset()
		if res, err := fl.s.SyncAgentsByHand(t.Context(), c.ID); err != nil || strings.Join(f.labelReads, " ") != "001" || !named(res) {
			t.Errorf("started by a person: %v, asked %q, %+v", err, f.labelReads, res)
		}
		step("half an hour after it", 30*time.Minute, "", 0)
		step("an hour after it", 30*time.Minute, "001", 0)
		// Wazuh marks it disconnected, then it is back
		gone := active("001", "pc-01", "")
		gone.Status = "disconnected"
		f.set(gone, active("002", "pc-02", ""), active("003", "pc-03", ""))
		if res := step("disconnected", AgentSyncEvery, "", 0); len(res.Notes) != 0 {
			t.Errorf("notes for an agent that is disconnected: %q", res.Notes)
		}
		f.set(active("001", "pc-01", ""), active("002", "pc-02", ""), active("003", "pc-03", ""))
		f.hung = nil
		step("back", AgentSyncEvery, "001", 1)
		if a := fl.agent(c, "001"); a.LabelDeviceID != "one" {
			t.Errorf("agent 001 has the label %q", a.LabelDeviceID)
		}
	})
}

func TestSuggestionKeepsAllMatchingEvidence(t *testing.T) {
	d := device{ID: "one", Host: "lab.example", Addr: "192.0.2.10"}
	devices := map[string]device{d.ID: d}
	byHost, byShort := map[string][]device{d.Host: {d}}, map[string][]device{"lab": {d}}
	for _, tc := range []struct {
		name    string
		agent   AgentRow
		score   int
		reasons []string
	}{
		// the whole host name matches: its first part is no second reason
		{"label, host name and address", AgentRow{Name: d.Host, IP: d.Addr, LabelDeviceID: d.ID},
			LabelScore + AddressScore, []string{ReasonLabel, ReasonHostName, ReasonAddress}},
		{"label and first part of the host name", AgentRow{Name: "lab.branch", LabelDeviceID: d.ID},
			LabelScore, []string{ReasonLabel, ReasonShortName}},
		{"registered name and address", AgentRow{Name: "lab.example-one", IP: d.Addr},
			NeoDeskNameScore + AddressScore, []string{ReasonNeoDeskName, ReasonAddress}},
		{"host name alone", AgentRow{Name: "LAB.example"}, HostNameScore, []string{ReasonHostName}},
	} {
		got := candidatesFor(&tc.agent, devices, byHost, byShort, nil, nil)
		if len(got) != 1 || got[0].score != tc.score || strings.Join(got[0].reasons, ",") != strings.Join(tc.reasons, ",") {
			t.Errorf("%s: %+v, want score %d and reasons %v", tc.name, got, tc.score, tc.reasons)
		}
	}
}

func TestTheManagersAgentIsNeverSuggestedOrLinked(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		// The Wazuh server is also a NeoDesk device of the same host name
		fl.device("100000001", "wazuh-server", "", "")
		c, _ := fl.connection(ScopeServer, "", active("000", "wazuh-server", ""), active("001", "wazuh-server-2", ""))
		suggest := func(state string) {
			t.Helper()
			fl.exec(`INSERT INTO wazuh_link_suggestions (connection_id, agent_id, device_id, score, reasons, state, created_ms, updated_ms, review_key)
				VALUES (?, '000', '100000001', 50, 'host_name', ?, 0, 0, 'k')`, c.ID, state)
		}
		// One stored before this version, open or rejected, goes at the next sync
		fl.sync(c)
		suggest("rejected")
		fl.next()
		fl.sync(c)
		if got := fl.suggestions(c); len(got) != 0 {
			t.Errorf("suggestions after the sync: %v", got)
		}
		if _, err := fl.s.Link(t.Context(), c.ID, "000", "100000001", "admin"); !errors.Is(err, ErrManagerAgent) {
			t.Errorf("a person links the manager's agent: %v", err)
		}
		suggest("open")
		out, err := fl.s.Confirm(t.Context(), c.ID, []Pair{{AgentID: "000", DeviceID: "100000001"}}, "admin")
		if err != nil || len(out) != 1 || out[0].Outcome != "manager" {
			t.Errorf("confirming a stored suggestion of the manager's agent: %+v %v", out, err)
		}
		if a := fl.agent(c, "000"); a.DeviceID != "" {
			t.Errorf("the manager's agent is linked to %s", a.DeviceID)
		}
	})
}
