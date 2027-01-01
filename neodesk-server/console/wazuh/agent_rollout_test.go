package wazuh

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// `reported` holds only when a device's report names an agent NeoDesk
// registered for that device row and the fingerprint of the key NeoDesk
// issued (W70). A device naming another device's agent with its own
// key, a report with the wrong key, a name that merely fits, a report
// about an agent of another organization's connection, an old report and
// a fingerprint replayed after the agent was registered again prove
// nothing; a report without the key is the strongest suggestion.
func TestReportsProveOnlyWithTheIssuedKey(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		fl.device("100000001", "pc-01", "", "acme")
		fl.device("100000002", "pc-02", "", "acme")
		fl.device("100000003", "pc-03", "", "globex")
		fl.device("100000004", "pc-04", "", "acme")
		c, f := fl.connection(ScopeServer, "",
			active("010", "pc-01-100000001", ""), active("014", "custom-name", ""), active("015", "pc-04-100000004", ""))
		g, _ := fl.connection(ScopeOrganization, "globex", active("010", "pc-01-100000001", ""))
		fl.sync(c)
		fl.sync(g)
		fl.register(c, "010", "100000001")
		fl.register(c, "014", "100000002")
		suggested := func(agent, device string) string {
			var reasons string
			_ = fl.db.QueryRow(t.Context(), `SELECT reasons FROM wazuh_link_suggestions WHERE connection_id = ? AND agent_id = ? AND device_id = ? AND state = 'open'`,
				c.ID, agent, device).Scan(&reasons)
			return reasons
		}

		// Device 2 names device 1's agent with the key NeoDesk issued it
		// for its own agent: nothing proven, a suggestion at most
		fl.reportKey("100000002", "010", testKeyOf("014"))
		fl.next()
		fl.sync(c)
		if a := fl.agent(c, "010"); a.ReportedDeviceID != "" || a.DeviceID != "100000001" || a.LinkKind != LinkRegistered {
			t.Errorf("another device's report: %+v", a)
		}
		// Device 1 names its agent with the wrong key
		fl.reportKey("100000001", "010", "wrong")
		fl.next()
		fl.sync(c)
		if a := fl.agent(c, "010"); a.ReportedDeviceID != "" || a.LinkKind != LinkRegistered {
			t.Errorf("the wrong key: %+v", a)
		}
		// and with the key NeoDesk issued: reported
		fl.report("100000001", "010")
		fl.next()
		fl.sync(c)
		if a := fl.agent(c, "010"); a.ReportedDeviceID != "100000001" || a.DeviceID != "100000001" || a.LinkKind != LinkReported {
			t.Errorf("the issued key: %+v", a)
		}
		// A name that fits proves nothing: the report is a suggestion
		fl.reportKey("100000004", "015", "any")
		fl.next()
		fl.sync(c)
		if a := fl.agent(c, "015"); a.DeviceID != "" || a.ReportedDeviceID != "" {
			t.Errorf("a name that fits linked: %+v", a)
		}
		if got := suggested("015", "100000004"); !strings.HasPrefix(got, ReasonDeviceReport) {
			t.Errorf("the report's suggestion: %q", got)
		}
		// Globex's connection doesn't see device 1
		fl.sync(g)
		if a := fl.agent(g, "010"); a.DeviceID != "" || a.ReportedDeviceID != "" || a.RegisteredDeviceID != "" {
			t.Errorf("another organization's connection took the report: %+v", a)
		}
		// An old report ends `reported`; the registration still holds
		fl.reportAt("100000001", "010", KeyFingerprint(testKeyOf("010")), fl.now.Add(-ReportFresh-time.Minute))
		fl.next()
		fl.sync(c)
		if a := fl.agent(c, "010"); a.ReportedDeviceID != "" || a.LinkKind != LinkRegistered || a.RegisteredDeviceID != "100000001" {
			t.Errorf("an old report: %+v", a)
		}
		// Wazuh registers the id again: the old registration and its
		// fingerprint prove nothing any more
		again := active("010", "pc-01-100000001", "")
		again.DateAdd = "2027-02-01T08:00:00+00:00"
		f.set(again, active("014", "custom-name", ""), active("015", "pc-04-100000004", ""))
		fl.report("100000001", "010")
		fl.next()
		fl.sync(c)
		if a := fl.agent(c, "010"); a.ReportedDeviceID != "" || a.RegisteredDeviceID != "" || a.DeviceID != "" {
			t.Errorf("replayed after a new registration: %+v", a)
		}
	})
}

// fakeRollout is the fleet for InstallAgent.
type fakeRollout struct {
	mu       sync.Mutex
	capable  bool
	restrict string
	// incapable and restricted are devices that differ from the rest
	incapable  map[string]bool
	restricted map[string]string
	// oldActions are devices whose client takes ensure only
	oldActions map[string]bool
	// oldTakeOver are devices whose client takes over no agent
	oldTakeOver map[string]bool
	// devices are the devices of the queued jobs, in order
	devices   []string
	keys      map[string][]byte
	jobs      []json.RawMessage
	queueErr  error
	next      int64
	withdrawn []int64
	// refusal is the run-as account's refusal, outside the devices its
	// scope leaves out
	refusal string
	outside map[string]bool
	// factReads counts the reads of Facts
	factReads int
	// products are the devices' product SKUs, "" for none
	products map[string]string
}

func (f *fakeRollout) Capable(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.capable && !f.incapable[id]
}
func (f *fakeRollout) CapableOf(id, capability string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.capable && !f.incapable[id] && !f.oldActions[id] && !(capability == WazuhTakeOverCapability && f.oldTakeOver[id])
}
func (f *fakeRollout) Restriction(id string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r := f.restricted[id]; r != "" {
		return r
	}
	return f.restrict
}
func (f *fakeRollout) DeviceKey(id string) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	if k, ok := f.keys[id]; ok {
		return k
	}
	return []byte("pinned-key-of-" + id)
}
func (f *fakeRollout) Queue(account, orgID, deviceID, name string, job json.RawMessage) (int64, int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.queueErr != nil {
		return 0, 0, f.queueErr
	}
	f.next++
	f.jobs = append(f.jobs, append(json.RawMessage(nil), job...))
	f.devices = append(f.devices, deviceID)
	return f.next, 100 + f.next, nil
}
func (f *fakeRollout) Facts(ids []string) (map[string]FleetFacts, error) {
	out := map[string]FleetFacts{}
	for _, id := range ids {
		f.mu.Lock()
		product := f.products[id]
		f.mu.Unlock()
		out[id] = FleetFacts{Capable: f.Capable(id), Restriction: f.Restriction(id), Key: f.DeviceKey(id), Product: product}
	}
	f.mu.Lock()
	f.factReads++
	f.mu.Unlock()
	return out, nil
}
func (f *fakeRollout) AccountScope(account string) (func(string) bool, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refusal != "" {
		return nil, f.refusal, nil
	}
	if len(f.outside) == 0 {
		return nil, "", nil
	}
	outside := maps.Clone(f.outside)
	return func(id string) bool { return !outside[id] }, "", nil
}
func (f *fakeRollout) Withdraw(taskID, runID int64, note string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.withdrawn = append(f.withdrawn, runID)
	return true
}

// The fake Wazuh's registration: names it holds, keys it hands out.
type fakeRegistry struct {
	registers []string
	keys      map[string]string
	// late has Wazuh give up on that many registrations and do them all
	// the same; lost loses the last of them
	late    int
	lost    bool
	groups  []string
	removed []string
	// ungrouped are the agents taken out of a group again
	ungrouped []string
	// beforeConnect refuses a group for an agent that never connected, as
	// Wazuh does for the one-group role (403, 4000: the agent is in no
	// group yet)
	beforeConnect bool
	failIDs       bool
	// failGroups fails that many group assignments, failRemove every
	// delete (as Wazuh does right after the setup, with the old
	// permissions)
	failGroups int
	failRemove bool
	// failIDReads fails that many reads of single agents
	failIDReads int
	// failUngroup refuses that many removals from a group (403, 4000)
	failUngroup int
	// known are the agent groups Wazuh has, made those NeoDesk made
	known []string
	made  []string
}

func (f *fakeAgents) Supported(v Version) string { return "" }

func (f *fakeAgents) RegisterAgent(ctx context.Context, name, key string) (*Registration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, a := range f.agents {
		if a.Name == name {
			return nil, ErrAgentNameTaken
		}
	}
	f.reg.registers = append(f.reg.registers, name)
	id := fmt.Sprintf("%03d", 100+len(f.reg.registers))
	if f.reg.keys == nil {
		f.reg.keys = map[string]string{}
	}
	f.reg.keys[id] = key
	f.agents = append(f.agents, Agent{ID: id, Name: name, Status: "never_connected", RegisterIP: "any", IP: "any", DateAdd: "2027-01-01T00:00:00+00:00"})
	if f.reg.late > 0 {
		f.reg.late--
		if f.reg.lost {
			f.agents = f.agents[:len(f.agents)-1]
		}
		return nil, &RequestError{Target: TargetAPI, Kind: KindFailed, Status: 500, Code: 3021, Message: "timeout"}
	}
	line := base64.StdEncoding.EncodeToString([]byte(id + " " + name + " any " + key))
	return registrationOf(id, name, line)
}

func (f *fakeAgents) AgentKey(ctx context.Context, id, name string) (*Registration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key, ok := f.reg.keys[id]
	if !ok {
		return nil, &RequestError{Target: TargetAPI, Kind: KindFailed, Status: 400, Code: 1701, Message: "no agent"}
	}
	return &Registration{ID: id, Name: name, Key: key}, nil
}

func (f *fakeAgents) AssignAgentGroup(ctx context.Context, id, group string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reg.failGroups > 0 {
		f.reg.failGroups--
		return &RequestError{Target: TargetAPI, Kind: KindFailed, Status: 403, Message: "permission denied"}
	}
	for i, a := range f.agents {
		if a.ID != id {
			continue
		}
		if f.reg.beforeConnect && (a.Status == "never_connected" || a.Status == "") {
			return &RequestError{Target: TargetAPI, Kind: KindDenied, Status: 403, Code: 4000, Message: "Permission denied: Resource type: agent:id"}
		}
		if !slices.Contains(a.Groups, group) {
			f.agents[i].Groups = append(slices.Clone(a.Groups), group)
		}
	}
	f.reg.groups = append(f.reg.groups, id+":"+group)
	return nil
}

func (f *fakeAgents) RemoveAgentGroup(ctx context.Context, id, group string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reg.failUngroup > 0 {
		f.reg.failUngroup--
		return &RequestError{Target: TargetAPI, Kind: KindDenied, Status: 403, Code: 4000, Message: "Permission denied"}
	}
	f.reg.ungrouped = append(f.reg.ungrouped, id+":"+group)
	for i, a := range f.agents {
		if a.ID == id {
			f.agents[i].Groups = slices.DeleteFunc(slices.Clone(a.Groups), func(g string) bool { return g == group })
		}
	}
	return nil
}

func (f *fakeAgents) RemoveAgent(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reg.failRemove {
		return &RequestError{Target: TargetAPI, Kind: KindFailed, Status: 403, Message: "permission denied"}
	}
	f.reg.removed = append(f.reg.removed, id)
	for i, a := range f.agents {
		if a.ID == id {
			f.agents = append(f.agents[:i:i], f.agents[i+1:]...)
			break
		}
	}
	return nil
}

func (f *fakeAgents) removed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reg.removed...)
}

func rolloutFleet(t *testing.T, db *store.DB) (*fleet, *Connection, *fakeAgents, *fakeRollout) {
	t.Helper()
	fl := newFleet(t, db)
	fl.device("100000001", "PC 01", "", "acme")
	fl.exec(`UPDATE peers SET os = 'Ubuntu 24.04' WHERE id = '100000001'`)
	fl.device("100000002", "srv", "", "acme")
	fl.exec(`UPDATE peers SET os = 'Linux' WHERE id = '100000002'`)
	c, f := fl.connection(ScopeServer, "")
	fl.sync(c)
	ro := &fakeRollout{capable: true, keys: map[string][]byte{}}
	fl.s.SetAgentFleet(ro)
	fl.s.fetchPackageFile = fakePackageFiles(nil)
	// The tests sync and remove themselves, at once
	fl.s.syncAfterAnswer = func(string) {}
	fl.s.removeAfterEnd = func(connID string) { fl.s.processRemovals(t.Context(), connID) }
	return fl, c, f, ro
}

func success(agentID, key string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"output":"done","changes":["installed","config","keys","service"],
		"wazuh_agent":{"agent_id":%q,"key_fp":%q,"version":"4.14.11","state":"connected"}}`, agentID, KeyFingerprint(key)))
}

func (fl *fleet) enrolmentCount(t *testing.T) int {
	var n int
	_ = fl.db.QueryRow(t.Context(), `SELECT COUNT(*) FROM wazuh_enrolments`).Scan(&n)
	return n
}

// Installing reserves the job, registers the agent under <host>-<id>,
// records its registration with the key's fingerprint, links it as
// registered at once, keeps the key only sealed and hands it out only to
// that run of that device with its pinned key. The device's success with
// the agent and the key's fingerprint confirms it: the key goes and the
// state is "installed" until a sync sees the agent connected.
func TestInstallAgentRegistersSealsAndConfirms(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, ro := rolloutFleet(t, db)
		ctx := t.Context()
		view, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001", Account: "admin",
			PublicURL: "https://desk.example.com/"})
		if err != nil {
			t.Fatal(err)
		}
		key := f.reg.keys["101"]
		if len(f.reg.registers) != 1 || f.reg.registers[0] != "PC-01-100000001" {
			t.Fatalf("registered %q", f.reg.registers)
		}
		if view.State != AgentInstalling || view.AgentID != "101" || view.TaskID != 1 || view.RunID != 101 || view.RequestedBy != "admin" {
			t.Errorf("view %+v", view)
		}
		if a := fl.agent(c, "101"); a.RegisteredDeviceID != "100000001" || a.DeviceID != "100000001" || a.LinkKind != LinkRegistered {
			t.Errorf("the registration doesn't link at once: %+v", a)
		}
		var fp string
		_ = fl.db.QueryRow(ctx, `SELECT key_fp FROM wazuh_registrations WHERE connection_id = ? AND agent_id = '101'`, c.ID).Scan(&fp)
		if fp != KeyFingerprint(key) || strings.Contains(fp, key) {
			t.Errorf("the registration's fingerprint %q", fp)
		}
		var job agentJobJSON
		if err := json.Unmarshal(ro.jobs[0], &job); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(ro.jobs[0]), key) || strings.Contains(string(ro.jobs[0]), "enrolment") {
			t.Fatalf("the task holds the key: %s", ro.jobs[0])
		}
		if job.Ref == "" || job.Manager.Address != "wazuh.example.org" || job.Labels["neodesk.org"] != "acme" || len(job.Packages) != 4 {
			t.Errorf("job %+v", job)
		}
		var sealed string
		if err := fl.db.QueryRow(ctx, `SELECT key_sealed FROM wazuh_enrolments WHERE connection_id = ? AND device_id = ?`, c.ID, "100000001").Scan(&sealed); err != nil {
			t.Fatal(err)
		}
		if sealed == "" || strings.Contains(sealed, key) {
			t.Fatalf("the key is stored as %q", sealed)
		}
		pinned := ro.DeviceKey("100000001")
		got, decision := fl.s.Enrolment(ctx, "100000001", 101, ro.jobs[0], pinned)
		var e map[string]string
		_ = json.Unmarshal(got, &e)
		if decision != EnrolmentSend || e["key"] != key || e["agent_id"] != "101" || e["agent_name"] != "PC-01-100000001" {
			t.Fatalf("enrolment %s %v", got, decision)
		}
		// Another run, or another device, gets nothing
		if _, d := fl.s.Enrolment(ctx, "100000001", 999, ro.jobs[0], pinned); d != EnrolmentWithdraw {
			t.Errorf("another run: %v", d)
		}
		if _, d := fl.s.Enrolment(ctx, "100000002", 101, ro.jobs[0], ro.DeviceKey("100000002")); d != EnrolmentWithdraw {
			t.Errorf("another device: %v", d)
		}
		// A second install while the first waits is refused
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001"}); !errors.Is(err, ErrAgentJobBusy) {
			t.Errorf("second install: %v", err)
		}
		// Running keeps the key; a success with another key confirms nothing
		fl.s.RunAnswered(ctx, "100000001", 101, "running", nil)
		if fl.enrolmentCount(t) != 1 {
			t.Fatal("the key went before the device confirmed")
		}
		fl.s.RunAnswered(ctx, "100000001", 101, "success", success("101", key))
		if fl.enrolmentCount(t) != 0 {
			t.Fatal("the key stayed after the confirmation")
		}
		states, err := fl.s.DeviceAgentStates(ctx, "100000001")
		if err != nil || len(states) != 1 || states[0].State != AgentInstalled || states[0].Version != "4.14.11" {
			t.Errorf("before Wazuh saw it: %+v %v", states, err)
		}
		// Pending after the install: still installed; active: connected
		f.set(Agent{ID: "101", Name: "PC-01-100000001", Status: "pending", DateAdd: "2027-01-01T00:00:00+00:00"})
		fl.next()
		fl.sync(c)
		if states, _ = fl.s.DeviceAgentStates(ctx, "100000001"); states[0].State != AgentInstalled {
			t.Errorf("pending: %+v", states)
		}
		f.set(Agent{ID: "101", Name: "PC-01-100000001", Status: "active", Version: "Wazuh v4.14.11", DateAdd: "2027-01-01T00:00:00+00:00"})
		fl.next()
		fl.sync(c)
		if states, _ = fl.s.DeviceAgentStates(ctx, "100000001"); states[0].State != AgentConnected {
			t.Errorf("active: %+v", states)
		}
		for _, entry := range fl.audit {
			if strings.Contains(entry, key) {
				t.Fatalf("the key is in the audit entry %q", entry)
			}
		}
		if len(f.removed()) != 0 {
			t.Errorf("removed %q", f.removed())
		}
	})
}

// A success that names another agent or another key confirms nothing:
// the job ends and its registration is removed from Wazuh.
func TestASuccessWithAnotherKeyEndsTheJob(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, _ := rolloutFleet(t, db)
		ctx := t.Context()
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001"}); err != nil {
			t.Fatal(err)
		}
		fl.s.RunAnswered(ctx, "100000001", 101, "success", success("101", "another key"))
		states, _ := fl.s.DeviceAgentStates(ctx, "100000001")
		if len(states) != 1 || states[0].State != AgentFailed || states[0].Code != "not_confirmed" || fl.enrolmentCount(t) != 0 {
			t.Errorf("states %+v", states)
		}
		if got := f.removed(); len(got) != 1 || got[0] != "101" {
			t.Errorf("removed %q", got)
		}
	})
}

// An enrolment ends when anything it is bound to changes: the
// connection switched off or pointed elsewhere, the device moved,
// re-keyed or deleted, the run cancelled or timed out. Each time the key
// goes, the command is withdrawn and the registration removed from
// Wazuh; a stale ensure never goes out.
func TestEnrolmentEndsWithWhatItIsBoundTo(t *testing.T) {
	cases := []struct {
		name, code string
		change     func(fl *fleet, c *Connection, ro *fakeRollout)
		// answered: the run ended in the fleet (no withdrawal needed)
		answered bool
	}{
		{"connection off", "connection_off", func(fl *fleet, c *Connection, ro *fakeRollout) {
			fl.exec(`UPDATE wazuh_connections SET enabled = 0 WHERE id = ?`, c.ID)
		}, false},
		{"connection pointed elsewhere", "connection_changed", func(fl *fleet, c *Connection, ro *fakeRollout) {
			fl.exec(`UPDATE wazuh_connections SET inventory_gen = inventory_gen + 1 WHERE id = ?`, c.ID)
		}, false},
		{"device moved", "device_moved", func(fl *fleet, c *Connection, ro *fakeRollout) {
			fl.exec(`UPDATE org_devices SET org_id = 'globex' WHERE device_id = '100000001'`)
		}, false},
		{"device re-keyed", "device_rekeyed", func(fl *fleet, c *Connection, ro *fakeRollout) {
			ro.mu.Lock()
			ro.keys["100000001"] = []byte("a new key")
			ro.mu.Unlock()
		}, false},
		{"device deleted", "device_changed", func(fl *fleet, c *Connection, ro *fakeRollout) {
			fl.exec(`DELETE FROM org_devices WHERE device_id = '100000001'`)
			fl.exec(`DELETE FROM peers WHERE id = '100000001'`)
		}, false},
		{"run cancelled", "cancelled", func(fl *fleet, c *Connection, ro *fakeRollout) {
			fl.s.RunAnswered(fl.t.Context(), "100000001", 101, "cancelled", nil)
		}, true},
		{"run timed out", "timeout", func(fl *fleet, c *Connection, ro *fakeRollout) {
			fl.s.RunAnswered(fl.t.Context(), "100000001", 101, "timeout", nil)
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
				fl, c, f, ro := rolloutFleet(t, db)
				ctx := t.Context()
				if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001"}); err != nil {
					t.Fatal(err)
				}
				tc.change(fl, c, ro)
				if !tc.answered {
					got, d := fl.s.Enrolment(ctx, "100000001", 101, ro.jobs[0], ro.DeviceKey("100000001"))
					if d != EnrolmentWithdraw || got != nil {
						t.Fatalf("delivered after the change: %s %v", got, d)
					}
					ro.mu.Lock()
					withdrawn := append([]int64(nil), ro.withdrawn...)
					ro.mu.Unlock()
					if len(withdrawn) != 1 || withdrawn[0] != 101 {
						t.Errorf("withdrawn %v", withdrawn)
					}
				}
				if fl.enrolmentCount(t) != 0 {
					t.Error("the key stayed")
				}
				var state, code string
				_ = fl.db.QueryRow(ctx, `SELECT state, code FROM wazuh_agent_jobs WHERE connection_id = ?`, c.ID).Scan(&state, &code)
				if state != AgentFailed || code != tc.code {
					t.Errorf("job %s/%s", state, code)
				}
				removed := f.removed()
				if tc.code == "connection_off" || tc.code == "connection_changed" {
					// Wazuh can't be asked now: the removal waits
					var n int
					_ = fl.db.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_removals WHERE connection_id = ? AND agent_id = '101'`, c.ID).Scan(&n)
					if n != 1 && len(removed) == 0 {
						t.Errorf("no removal noted: %q, %d noted", removed, n)
					}
					return
				}
				if len(removed) != 1 || removed[0] != "101" {
					t.Errorf("removed from Wazuh: %q", removed)
				}
			})
		})
	}
}

// While the organization or the device can't be read, an install stays
// open and its key is not handed out; it goes on once they can.
func TestAnInstallStaysOpenWhileTheDatabaseCantBeRead(t *testing.T) {
	for _, table := range []string{"organizations", "peers"} {
		t.Run(table, func(t *testing.T) {
			eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
				fl, c, f, ro := rolloutFleet(t, db)
				ctx := t.Context()
				if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001"}); err != nil {
					t.Fatal(err)
				}
				fl.exec(`UPDATE wazuh_connections SET scope = ?, org_id = 'acme', whole_manager = 1 WHERE id = ?`, ScopeOrganization, c.ID)
				enrol := func() EnrolmentDecision {
					_, d := fl.s.Enrolment(ctx, "100000001", 101, ro.jobs[0], ro.DeviceKey("100000001"))
					return d
				}
				fl.exec(`ALTER TABLE ` + table + ` RENAME TO away`)
				held := enrol()
				fl.s.sweepJobs(ctx)
				fl.s.RunAnswered(ctx, "100000001", 101, "success", success("101", f.reg.keys["101"]))
				fl.exec(`ALTER TABLE away RENAME TO ` + table)
				if held != EnrolmentHold || fl.enrolmentCount(t) != 1 || len(f.removed()) != 0 {
					t.Fatalf("decision %v, %d keys, removed %q", held, fl.enrolmentCount(t), f.removed())
				}
				if d := enrol(); d != EnrolmentSend {
					t.Errorf("once it can be read: %v", d)
				}
			})
		})
	}
}

// The sweep ends what nothing else ended: a job stuck while it was being
// queued, a key nobody took, a binding that changed while the device was
// away; and removes what Wazuh couldn't take before.
func TestSweepEndsStuckAndStaleJobs(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, ro := rolloutFleet(t, db)
		ctx := t.Context()
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001"}); err != nil {
			t.Fatal(err)
		}
		// A job reserved by a request that died before it registered
		fl.exec(`INSERT INTO wazuh_agent_jobs (connection_id, device_id, state, ref, requested_ms, updated_ms) VALUES (?, '100000002', 'reserved', 'r2', ?, ?)`,
			c.ID, fl.now.UnixMilli(), fl.now.UnixMilli())
		// An early heartbeat while it is queued waits
		if _, d := fl.s.Enrolment(ctx, "100000002", 102, json.RawMessage(`{"action":"ensure","connection":"`+c.ID+`","ref":"r2"}`), ro.DeviceKey("100000002")); d != EnrolmentHold {
			t.Errorf("early heartbeat: %v", d)
		}
		fl.now = fl.now.Add(queueLimit + time.Minute)
		fl.s.sweepJobs(ctx)
		var code string
		_ = fl.db.QueryRow(ctx, `SELECT code FROM wazuh_agent_jobs WHERE device_id = '100000002'`).Scan(&code)
		if code != "queue_failed" {
			t.Errorf("stuck job: %q", code)
		}
		if fl.enrolmentCount(t) != 1 {
			t.Error("the sweep ended a job that waits for its device")
		}
		fl.now = fl.now.Add(EnrolmentWait)
		fl.s.sweepJobs(ctx)
		_ = fl.db.QueryRow(ctx, `SELECT code FROM wazuh_agent_jobs WHERE device_id = '100000001'`).Scan(&code)
		if code != "not_picked_up" || fl.enrolmentCount(t) != 0 {
			t.Errorf("a key nobody took: %q", code)
		}
		if got := f.removed(); len(got) != 1 || got[0] != "101" {
			t.Errorf("removed %q", got)
		}
	})
}

// Queueing is one recoverable piece: a failure after the registration
// removes it again and leaves a job that says why; nothing of it blocks
// the next install.
func TestAFailedQueueRemovesItsRegistration(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, ro := rolloutFleet(t, db)
		ctx := t.Context()
		ro.queueErr = errors.New("fleet down")
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001"}); err == nil {
			t.Fatal("no error")
		}
		states, _ := fl.s.DeviceAgentStates(ctx, "100000001")
		if len(states) != 1 || states[0].State != AgentFailed || states[0].Code != "queue_failed" || fl.enrolmentCount(t) != 0 {
			t.Errorf("states %+v", states)
		}
		if got := f.removed(); len(got) != 1 || got[0] != "101" {
			t.Errorf("removed %q", got)
		}
		ro.queueErr = nil
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001"}); err != nil {
			t.Fatalf("the next install: %v", err)
		}
	})
}

// A registration is reused only while Wazuh has the same id with the
// same registration time; a new registration under the old id is not
// taken, and an id that can't be read stops the install (fail closed).
func TestRegistrationReuseNeedsTheSameRegistration(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, ro := rolloutFleet(t, db)
		ctx := t.Context()
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000002"}); err != nil {
			t.Fatal(err)
		}
		fl.s.RunAnswered(ctx, "100000002", 101, "success", success("101", f.reg.keys["101"]))
		// Wazuh saw the agent connected: then the device installs again
		f.set(Agent{ID: "101", Name: "srv-100000002", Status: "active", Version: "Wazuh v4.14.11", DateAdd: "2027-01-01T00:00:00+00:00"})
		fl.next()
		fl.sync(c)
		fl.next()
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000002"}); err != nil {
			t.Fatal(err)
		}
		if len(f.reg.registers) != 1 {
			t.Fatalf("registered again: %q", f.reg.registers)
		}
		if e, d := fl.s.Enrolment(ctx, "100000002", 102, ro.jobs[1], ro.DeviceKey("100000002")); d != EnrolmentSend || !strings.Contains(string(e), `"agent_id":"101"`) {
			t.Errorf("reuse: %s %v", e, d)
		}
		fl.next()
		fl.s.RunAnswered(ctx, "100000002", 102, "success", success("101", f.reg.keys["101"]))
		// What Wazuh said before this install doesn't make it connected
		if states, _ := fl.s.DeviceAgentStates(ctx, "100000002"); len(states) != 1 || states[0].State != AgentInstalled {
			t.Errorf("an old sync counted: %+v", states)
		}
		// A re-run on the enrolled device that is cancelled ends only its
		// own job: the agent it reused stays in Wazuh
		fl.next()
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000002"}); err != nil {
			t.Fatal(err)
		}
		fl.s.RunAnswered(ctx, "100000002", 103, "cancelled", nil)
		var noted int
		_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_removals`).Scan(&noted)
		if got := f.removed(); len(got) != 0 || noted != 0 {
			t.Errorf("the reused agent was removed: %q, %d noted", got, noted)
		}
		// Wazuh gives id 101 to a new registration of the same name
		f.mu.Lock()
		for i := range f.agents {
			if f.agents[i].ID == "101" {
				f.agents[i].DateAdd = "2027-03-01T00:00:00+00:00"
			}
		}
		f.mu.Unlock()
		f.set(Agent{ID: "101", Name: "srv-100000002x", Status: "active", DateAdd: "2027-03-01T00:00:00+00:00"})
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000002"}); err != nil {
			t.Fatal(err)
		}
		if len(f.reg.registers) != 2 {
			t.Errorf("the new registration was taken as NeoDesk's: %q", f.reg.registers)
		}
		fl.s.RunAnswered(ctx, "100000002", 104, "success", success("102", f.reg.keys["102"]))
		// Wazuh can't be read: nothing is reused or registered
		f.mu.Lock()
		f.reg.failIDs = true
		f.mu.Unlock()
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000002"}); err == nil {
			t.Fatal("an unreadable registration was reused")
		}
		if len(f.reg.registers) != 2 {
			t.Errorf("registered while Wazuh couldn't be read: %q", f.reg.registers)
		}
	})
}

// Before anything is registered in Wazuh, InstallAgent refuses a device
// whose client can't take the task, one with an agent NeoDesk didn't
// install, one of a system NeoDesk doesn't install on, and a name another
// agent has.
func TestInstallAgentRefusesBeforeRegistering(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, ro := rolloutFleet(t, db)
		ctx := t.Context()
		ro.capable = false
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001"}); !errors.Is(err, ErrClientTooOld) {
			t.Errorf("old client: %v", err)
		}
		ro.capable = true
		ro.restrict = "support_agent_restricted"
		var restricted *DeviceRestrictedError
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001"}); !errors.As(err, &restricted) {
			t.Errorf("restricted: %v", err)
		}
		ro.restrict = ""
		fl.reportAt("100000001", "055", "", fl.now)
		fl.exec(`UPDATE device_telemetry_snapshots SET payload = `+fl.db.Pick("?", "CAST(? AS JSONB)")+` WHERE device_id = '100000001'`,
			`{"installed":true,"managed":false,"agent_id":"055"}`)
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001"}); !errors.Is(err, ErrAgentNotManaged) {
			t.Errorf("unmanaged agent: %v", err)
		}
		fl.exec(`UPDATE peers SET os = 'FreeBSD 14' WHERE id = '100000002'`)
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000002"}); !errors.Is(err, ErrAgentOSUnsupported) {
			t.Errorf("FreeBSD: %v", err)
		}
		// A Windows or macOS device whose client doesn't announce the job
		// is refused by the capability
		ro.capable = false
		for _, os := range []string{"macOS 15", "Windows 11"} {
			fl.exec(`UPDATE peers SET os = ? WHERE id = '100000002'`, os)
			if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000002"}); !errors.Is(err, ErrClientTooOld) {
				t.Errorf("%s: %v", os, err)
			}
		}
		ro.capable = true
		fl.exec(`UPDATE peers SET os = 'Linux' WHERE id = '100000002'`)
		f.set(active("077", "srv-100000002", ""))
		fl.next()
		fl.sync(c)
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000002"}); !errors.Is(err, ErrAgentNameTaken) {
			t.Errorf("name taken: %v", err)
		}
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000002", ManagerAddress: "wazuh lan"}); !errors.Is(err, ErrManagerAddress) {
			t.Errorf("address: %v", err)
		}
		if len(f.reg.registers) != 0 || len(ro.jobs) != 0 {
			t.Errorf("registered %q, queued %d", f.reg.registers, len(ro.jobs))
		}
	})
}

// A device's report of an agent NeoDesk doesn't manage refuses an install
// only while it is newer than the device's last install: the report the
// device sent with its own refusal stays until the next hourly one, the
// person may have removed the agent since, and the device checks again.
func TestOnlyANewerReportRefusesTheNextInstall(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, _ := rolloutFleet(t, db)
		ctx := t.Context()
		unmanaged := func(at time.Time) {
			fl.reportAt("100000001", "055", "", at)
			fl.exec(`UPDATE device_telemetry_snapshots SET payload = `+fl.db.Pick("?", "CAST(? AS JSONB)")+` WHERE device_id = '100000001'`,
				`{"installed":true,"managed":false,"agent_id":"055"}`)
		}
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001"}); err != nil {
			t.Fatal(err)
		}
		refused := fl.now
		unmanaged(refused)
		fl.s.RunAnswered(ctx, "100000001", 101, "error", json.RawMessage(`{"code":"agent_not_managed","wazuh_agent":{"installed":true,"managed":false,"agent_id":"055"}}`))
		if states, _ := fl.s.DeviceAgentStates(ctx, "100000001"); len(states) != 1 || states[0].State != AgentUnmanaged {
			t.Fatalf("after the device's refusal: %+v", states)
		}
		fl.next()
		unmanaged(fl.now)
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001"}); !errors.Is(err, ErrAgentNotManaged) {
			t.Errorf("a newer report: %v", err)
		}
		unmanaged(refused)
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001"}); err != nil {
			t.Errorf("the report sent with the refusal refused the next install: %v", err)
		}
		if len(f.reg.registers) != 2 {
			t.Errorf("registered %q", f.reg.registers)
		}
	})
}

// The name NeoDesk gives a device's agent.
func TestAgentNames(t *testing.T) {
	for host, want := range map[string]string{
		"pc-01": "pc-01-123", "PC 01": "PC-01-123", "büro.lan": "b-ro.lan-123", "": "device-123", "--": "device-123",
		strings.Repeat("h", 200): strings.Repeat("h", 124) + "-123",
	} {
		if got := AgentNameFor(host, "123"); got != want || !agentNamePattern.MatchString(got) {
			t.Errorf("%q: %q, want %q", host, got, want)
		}
	}
}

// fakePackageFiles answers Wazuh's checksum files and apt index;
// override replaces a file's body by URL suffix.
func fakePackageFiles(override map[string]string) func(ctx context.Context, url string, max int64) ([]byte, error) {
	return func(ctx context.Context, url string, max int64) ([]byte, error) {
		for suffix, body := range override {
			if strings.HasSuffix(url, suffix) {
				if body == "" {
					return nil, errors.New("404")
				}
				return []byte(body), nil
			}
		}
		file := url[strings.LastIndex(url, "/")+1:]
		switch {
		case strings.HasSuffix(url, "Packages.gz"):
			return gzipped(aptIndexFor(url)), nil
		case strings.HasSuffix(file, ".sha512"):
			name := strings.TrimSuffix(file, ".sha512")
			return []byte(testHash(name) + "  " + name + "\n"), nil
		}
		return nil, errors.New("404")
	}
}

// NeoDesk removes a registration from Wazuh only when it proves it its
// own (W74): its registration time was read, the connection still points
// at the manager it was made on, and Wazuh, read just before the delete,
// still has the id with that name and time. Anything else is listed for
// the admin, on the device's state and the connection's coverage, and
// never deleted.
func TestARemovalNeedsNeoDesksOwnRegistration(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, _ := rolloutFleet(t, db)
		ctx := t.Context()
		fl.device("100000003", "ws", "", "acme")
		fl.exec(`UPDATE peers SET os = 'Linux' WHERE id = '100000003'`)
		fl.sync(c)
		fl.s.removeAfterEnd = func(string) {}
		install := func(device string) *AgentJobView {
			t.Helper()
			fl.next()
			v, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: device})
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
		left := func(device string) []string {
			states, err := fl.s.DeviceAgentStates(ctx, device)
			if err != nil || len(states) != 1 {
				t.Fatalf("states: %+v %v", states, err)
			}
			var ids []string
			for _, l := range states[0].LeftInWazuh {
				ids = append(ids, l.AgentID)
			}
			return ids
		}
		failReads := func(on bool) {
			f.mu.Lock()
			f.reg.failIDs = on
			f.mu.Unlock()
		}

		// The registration time can't be read back after registering: no
		// removal with a zero time is queued, the admin's list has it
		failReads(true)
		if _, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000003"}); err == nil {
			t.Fatal("an install without its registration time went on")
		}
		failReads(false)
		var queued int
		_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_removals WHERE manual = 0`).Scan(&queued)
		fl.s.processRemovals(ctx, c.ID)
		if got := left("100000003"); len(got) != 1 || got[0] != "101" || queued != 0 || len(f.removed()) != 0 {
			t.Errorf("unread registration: listed %q, queued %d, removed %q", got, queued, f.removed())
		}

		// Wazuh can't be read just before the delete: listed, not deleted,
		// also once Wazuh can be read again
		v := install("100000001")
		failReads(true)
		fl.s.RunAnswered(ctx, "100000001", v.RunID, "cancelled", nil)
		fl.s.processRemovals(ctx, c.ID)
		failReads(false)
		fl.s.processRemovals(ctx, c.ID)
		if got := left("100000001"); len(got) != 1 || got[0] != v.AgentID || len(f.removed()) != 0 {
			t.Errorf("failed read: listed %q, removed %q", got, f.removed())
		}
		// The admin removed it in Wazuh: it leaves the list
		f.mu.Lock()
		for i, a := range f.agents {
			if a.ID == v.AgentID {
				f.agents = append(f.agents[:i:i], f.agents[i+1:]...)
				break
			}
		}
		f.mu.Unlock()
		fl.s.processRemovals(ctx, c.ID)
		if got := left("100000001"); len(got) != 0 {
			t.Errorf("removed by hand, still listed: %q", got)
		}

		// Wazuh gave the id to a stranger before the worker ran: the
		// stranger stays, the note goes
		v = install("100000002")
		fl.s.RunAnswered(ctx, "100000002", v.RunID, "cancelled", nil)
		f.mu.Lock()
		for i, a := range f.agents {
			if a.ID == v.AgentID {
				f.agents[i].Name, f.agents[i].DateAdd = "stranger", "2027-03-01T00:00:00+00:00"
			}
		}
		f.mu.Unlock()
		fl.s.processRemovals(ctx, c.ID)
		var notes int
		_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM wazuh_removals WHERE agent_id = ?`, v.AgentID).Scan(&notes)
		if got := f.removed(); len(got) != 0 || notes != 0 {
			t.Errorf("stranger: removed %q, %d notes left", got, notes)
		}

		// The connection is re-pointed between the note and the worker:
		// nothing is deleted on the other manager, the admin's list has it
		v = install("100000002")
		fl.s.RunAnswered(ctx, "100000002", v.RunID, "cancelled", nil)
		if _, _, err := fl.s.Update(ctx, c.ID, Input{AgentGroup: new("acme")}); err != nil {
			t.Fatal(err)
		}
		fl.s.processRemovals(ctx, c.ID)
		cov, err := fl.s.Coverage(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		var listed []string
		for _, l := range cov.LeftInWazuh {
			listed = append(listed, l.AgentID)
		}
		if got := f.removed(); len(got) != 0 || !slices.Contains(listed, v.AgentID) {
			t.Errorf("re-pointed: removed %q, listed %q", got, listed)
		}
	})
}

// What ends an install ends it in its own transaction, and a late
// success for an ended install confirms nothing (W74): a re-point ends
// the connection's waiting installs with their keys and commands; a
// success after the device was re-keyed ends the install instead of
// marking it installed; a registration waiting for its removal proves
// nothing and isn't reused.
func TestAnInstallEndsWithWhatEndsIt(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, f, ro := rolloutFleet(t, db)
		ctx := t.Context()
		state := func(device string) (string, string) {
			var st, code string
			_ = db.QueryRow(ctx, `SELECT state, code FROM wazuh_agent_jobs WHERE connection_id = ? AND device_id = ?`, c.ID, device).Scan(&st, &code)
			return st, code
		}

		// A late success after a re-key
		v, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000002"})
		if err != nil {
			t.Fatal(err)
		}
		ro.mu.Lock()
		ro.keys["100000002"] = []byte("another key")
		ro.mu.Unlock()
		fl.s.RunAnswered(ctx, "100000002", v.RunID, "success", success(v.AgentID, f.reg.keys["101"]))
		if st, code := state("100000002"); st != AgentFailed || code != "device_rekeyed" {
			t.Errorf("a late success after a re-key: %s %s", st, code)
		}
		ro.mu.Lock()
		delete(ro.keys, "100000002")
		ro.mu.Unlock()

		// A registration waiting for its removal is not reused: device 1's
		// confirmed install, then a removal noted for its registration
		fl.next()
		v1, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001"})
		if err != nil {
			t.Fatal(err)
		}
		fl.s.RunAnswered(ctx, "100000001", v1.RunID, "success", success(v1.AgentID, f.reg.keys[v1.AgentID]))
		if st, _ := state("100000001"); st != AgentInstalled {
			t.Fatalf("device 1's install: %s", st)
		}
		fl.exec(`INSERT INTO wazuh_removals (connection_id, agent_id, registered_ms, agent_name, conn_gen, manager, device_id, reason, manual, created_ms)
			SELECT connection_id, agent_id, registered_ms, agent_name, conn_gen, manager, device_id, 'test', 1, 1 FROM wazuh_registrations WHERE device_id = '100000001'`)
		fl.next()
		fl.sync(c)
		if a := fl.agent(c, v1.AgentID); a.RegisteredDeviceID != "" {
			t.Errorf("a registration waiting for its removal still proves: %+v", a)
		}
		// The next install doesn't reuse it: NeoDesk deletes its own
		// registration (read back as its own just before) and registers
		// anew
		again, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000001"})
		if err != nil || again.AgentID == v1.AgentID || !slices.Contains(f.removed(), v1.AgentID) {
			t.Errorf("a registration waiting for its removal was reused: %+v %v, removed %v", again, err, f.removed())
		}

		fl.next()
		v2, err := fl.s.InstallAgent(ctx, InstallRequest{ConnectionID: c.ID, DeviceID: "100000002"})
		if err != nil {
			t.Fatal(err)
		}

		// A re-point ends the waiting installs in its own transaction
		if _, _, err := fl.s.Update(ctx, c.ID, Input{AgentGroup: new("acme")}); err != nil {
			t.Fatal(err)
		}
		if st, code := state("100000002"); st != AgentFailed || code != "connection_changed" || fl.enrolmentCount(t) != 0 {
			t.Errorf("after a re-point: %s %s, %d keys", st, code, fl.enrolmentCount(t))
		}
		ro.mu.Lock()
		withdrawn := append([]int64(nil), ro.withdrawn...)
		ro.mu.Unlock()
		if len(withdrawn) == 0 || withdrawn[len(withdrawn)-1] != v2.RunID {
			t.Errorf("the run wasn't withdrawn: %v", withdrawn)
		}
	})
}

// A proof by the device's report runs out when its report is older than
// ReportFresh, also when nothing syncs: it is checked when it is read.
func TestReportedRunsOutWhenRead(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		fl.device("100000001", "pc-01", "", "acme")
		c, _ := fl.connection(ScopeServer, "", active("010", "pc-01-100000001", ""))
		fl.sync(c)
		fl.register(c, "010", "100000001")
		fl.report("100000001", "010")
		fl.next()
		fl.sync(c)
		if a := fl.agent(c, "010"); a.LinkKind != LinkReported {
			t.Fatalf("before: %+v", a)
		}
		// The agent sync is off; a day and more goes by
		fl.exec(`UPDATE wazuh_connections SET sync_agents = 0 WHERE id = ?`, c.ID)
		fl.now = fl.now.Add(ReportFresh + time.Hour)
		view, err := fl.s.Agent(t.Context(), c.ID, "010")
		if err != nil {
			t.Fatal(err)
		}
		if view.LinkKind != LinkRegistered || view.DeviceID != "100000001" {
			t.Errorf("an old report still proves: %s %s", view.LinkKind, view.DeviceID)
		}
		agents, err := fl.s.DeviceAgents(t.Context(), "100000001")
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range agents {
			if a.LinkKind == LinkReported {
				t.Errorf("the device route shows an old report: %+v", a)
			}
		}
	})
}
