package wazuh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/neodeskapp/neodesk/neodesk-server/console/alerts"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/catalogue"
)

// fakeIndexer is a Wazuh indexer's alerts index: it answers Alerts as
// the 4.x search does (time range, level, search_after, size), from
// alerts the test adds, and can fail, stall or answer too much.
type fakeIndexer struct {
	*fakeAgents
	mu     sync.Mutex
	alerts []AlertDoc
	// hidden are alerts the indexer has not taken in yet
	hidden map[string]bool
	// failNext fails that many requests as an unreachable indexer
	failNext int
	// tooLarge answers KindTooLarge for a page that would hold one of
	// these alert ids, unless the shape reads less than the one named
	tooLarge map[string]AlertShape
	// ignoreAfter answers the first page again and again
	ignoreAfter bool
	// mangle changes a page before it is answered
	mangle func(q AlertQuery, p *AlertPage)
	// before runs at the start of every request, outside the lock
	before  func(q AlertQuery)
	queries []AlertQuery
	// cluster is the cluster every manager belongs to unless clusters names
	// another ("" for none): a query for a cluster or a manager answers
	// only its alerts, as the 4.x search does
	cluster  string
	clusters map[string]string
}

// mine reports whether an alert is of the manager or cluster a query
// asks for.
func (f *fakeIndexer) mine(q AlertQuery, a AlertDoc) bool {
	cluster, ok := f.clusters[a.Pos.Manager]
	if !ok {
		cluster = f.cluster
	}
	if q.Cluster != "" {
		return cluster == q.Cluster
	}
	return a.Pos.Manager == q.Manager
}

func (f *fakeIndexer) Alerts(ctx context.Context, q AlertQuery) (*AlertPage, error) {
	countRequest(ctx)
	if f.before != nil {
		f.before(q)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, q)
	if f.failNext > 0 {
		f.failNext--
		return nil, &RequestError{Target: TargetIndexer, Kind: KindUnreachable, Message: "connection refused"}
	}
	if q.Cluster == "" && q.Manager == "" {
		return nil, &RequestError{Target: TargetIndexer, Kind: KindInvalid, Message: "the alerts of no manager were asked for"}
	}
	list := append([]AlertDoc{}, f.alerts...)
	sort.Slice(list, func(i, j int) bool { return list[i].Pos.Less(list[j].Pos) })
	p := &AlertPage{}
	for _, a := range list {
		if f.hidden[a.Pos.Manager+"/"+a.Pos.ID] || !f.mine(q, a) {
			continue
		}
		level, ok := jsonInt(a.Level)
		if a.Pos.TimeMS < q.From.UnixMilli() || a.Pos.TimeMS > q.To.UnixMilli() || (ok && int(level) < q.MinLevel) {
			continue
		}
		if q.After != nil && !f.ignoreAfter && !q.After.Less(a.Pos) {
			continue
		}
		if len(p.Alerts) == q.Size {
			break
		}
		if shape, ok := f.tooLarge[a.Pos.ID]; ok && q.Shape < shape {
			return nil, &RequestError{Target: TargetIndexer, Kind: KindTooLarge, Message: "the answer is larger than NeoDesk reads."}
		}
		switch q.Shape {
		case AlertLight:
			a.Data, a.Description = nil, nil
		case AlertKeyOnly:
			a = AlertDoc{Pos: a.Pos}
		}
		p.Alerts = append(p.Alerts, a)
	}
	if f.mangle != nil {
		f.mangle(q, p)
	}
	return p, nil
}

func (f *fakeIndexer) add(docs ...AlertDoc) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.alerts = append(f.alerts, docs...)
}

func (f *fakeIndexer) show(manager, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.hidden, manager+"/"+id)
}

func raw(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// alertDoc is an alert as Wazuh writes it: time, manager, id, agent,
// rule level and id, a description and groups.
func alertDoc(at time.Time, manager, id, agent string, level int, rule string, groups ...string) AlertDoc {
	if len(groups) == 0 {
		groups = []string{"syslog", "sshd", "authentication_failed"}
	}
	return AlertDoc{Pos: AlertPos{TimeMS: at.UnixMilli(), Manager: manager, ID: id}, Index: "wazuh-alerts-4.x-2027.01.15",
		DocID: "doc" + strings.ReplaceAll(id, ".", ""),
		Time:  raw(at.UTC().Format("2006-01-02T15:04:05.000+0000")), AgentID: raw(agent), AgentName: raw("pc-" + agent),
		Level: raw(level), RuleID: raw(rule), Description: raw("sshd: authentication failed."), Groups: raw(groups),
		MITRE: raw([]string{"T1110.001", "T1021.004"}), Data: raw(map[string]any{"srcip": "198.51.100.7", "dstuser": "root"})}
}

// alertFleet is a fleet with an alert connection: an indexer login and
// the import switched on.
type alertFleet struct {
	*fleet
	c      *Connection
	idx    *fakeIndexer
	raiser *fakeRaiser
}

func newAlertFleet(t *testing.T, db *store.DB, scope, org string) *alertFleet {
	t.Helper()
	fl := newFleet(t, db)
	in := Input{Name: ptr("Wazuh " + scope + org), APIURL: ptr("https://wazuh.example.org:55000"), Scope: ptr(scope),
		IndexerURL: ptr("https://wazuh.example.org:9200"), IndexerUser: ptr("neodesk"), IndexerPassword: ptr("Idx-Secr3t."), Sync: syncAgents(true)}
	if org != "" {
		in.OrgID = ptr(org)
	}
	c, err := fl.s.Create(t.Context(), in, "test")
	if err != nil {
		t.Fatal(err)
	}
	fl.fakes[c.ID] = newFakeAgents()
	// A tested connection of the cluster wazuh-test, whose nodes write
	// as master, worker and worker-1; the agent sync keeps it so
	if _, err := db.Exec(t.Context(), `UPDATE wazuh_connections SET cluster_name = 'wazuh-test', state_manager = 'wazuh-test' WHERE id = ?`, c.ID); err != nil {
		t.Fatal(err)
	}
	c.ClusterName, c.StateManager = "wazuh-test", "wazuh-test"
	fl.fakes[c.ID].info = &Info{Hostname: "master", Version: V(4, 14, 11), Cluster: Cluster{Known: true, Enabled: true, Running: true, Name: "wazuh-test", Node: "master"}}
	idx := &fakeIndexer{fakeAgents: fl.fakes[c.ID], hidden: map[string]bool{}, tooLarge: map[string]AlertShape{}, cluster: "wazuh-test",
		clusters: map[string]string{}}
	af := &alertFleet{fleet: fl, c: c, idx: idx, raiser: &fakeRaiser{}}
	fl.s.SetAlertRaiser(af.raiser)
	fl.s.clientFor = func(c *Connection) (Client, error) {
		if c.ID != af.c.ID {
			return nil, errors.New("no fake for " + c.ID)
		}
		return idx, nil
	}
	return af
}

func (af *alertFleet) switchOn(backfill int) {
	af.t.Helper()
	c, _, err := af.s.UpdateAlertImport(af.t.Context(), af.c.ID, AlertImportInput{Enabled: ptr(true), BackfillHours: ptr(backfill)})
	if err != nil {
		af.t.Fatal(err)
	}
	af.c = c
}

// poll moves the clock on by a poll's interval and polls: alerts added
// up to that time before are not in the future any more.
func (af *alertFleet) poll() *AlertPollResult {
	af.t.Helper()
	af.now = af.now.Add(AlertPollEvery)
	res, err := af.s.PollAlertsNow(af.t.Context(), af.c.ID)
	if err != nil {
		af.t.Fatal(err)
	}
	return res
}

// state reads the import's state.
func (af *alertFleet) state() *AlertImport {
	af.t.Helper()
	c, err := af.s.Connection(af.t.Context(), af.c.ID)
	if err != nil {
		af.t.Fatal(err)
	}
	st, err := af.s.AlertImportOf(af.t.Context(), c)
	if err != nil {
		af.t.Fatal(err)
	}
	return st
}

// fakeRaiser takes the rows handed to the rules, or fails.
type fakeRaiser struct {
	mu       sync.Mutex
	handed   []ImportedAlert
	fail     error
	switched int
	// hold holds back the alerts of these Wazuh rules, as a cooldown would
	hold map[string]HeldBack
}

func (r *fakeRaiser) RaiseWazuh(_ context.Context, list []ImportedAlert) (int, map[int64]HeldBack, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		return 0, nil, r.fail
	}
	r.handed = append(r.handed, list...)
	held := map[int64]HeldBack{}
	for _, a := range list {
		if h, ok := r.hold[a.RuleID]; ok {
			held[a.RowID] = h
		}
	}
	return len(list) - len(held), held, nil
}

func (r *fakeRaiser) ImportSwitchedOn(context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.switched++
	return nil
}

func (r *fakeRaiser) WorkOf(context.Context, string) (AlertWork, error) { return AlertWork{}, nil }

func (r *fakeRaiser) all() []ImportedAlert {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]ImportedAlert(nil), r.handed...)
}

func (r *fakeRaiser) ids() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, a := range r.handed {
		out = append(out, a.AlertID)
	}
	return out
}

func (af *alertFleet) rows() []*AlertRow {
	af.t.Helper()
	rows, err := af.s.queryAlerts(af.t.Context(), `connection_id = ? ORDER BY time_ms, manager, alert_id`, af.c.ID)
	if err != nil {
		af.t.Fatal(err)
	}
	return rows
}

func (af *alertFleet) cursor() *cursor {
	af.t.Helper()
	cur, err := loadCursor(af.t.Context(), af.db, af.c.ID)
	if err != nil {
		af.t.Fatal(err)
	}
	return cur
}

func withPageSize(t *testing.T, n int) {
	old := alertPageSize
	alertPageSize = n
	t.Cleanup(func() { alertPageSize = old })
}

func keyOf(a *AlertRow) string { return a.Manager + "/" + a.AlertID }

func withVar[T any](t *testing.T, p *T, v T) {
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

// Paging with search_after goes across alerts of the same millisecond:
// 25 alerts in 5 milliseconds, on two managers, read in pages of 4 with
// a budget of one request a poll, each once, in order.
func TestAlertPollPagesAcrossEqualTimes(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		withPageSize(t, 4)
		af := newAlertFleet(t, db, ScopeServer, "")
		af.exec(`UPDATE wazuh_connections SET request_budget = 1 WHERE id = ?`, af.c.ID)
		af.switchOn(0)
		af.poll() // the cursor starts at the switch-on
		base := af.now
		for i := range 25 {
			manager := []string{"master", "worker"}[i%2]
			id := fmt.Sprintf("%d.%d", base.Unix(), 1000+i)
			af.idx.add(alertDoc(base.Add(time.Duration(i/5)*time.Millisecond), manager, id, strconv.Itoa(100+i), 10, "5760"))
		}
		polls, caught := 0, false
		for ; polls < 40 && !caught; polls++ {
			res := af.poll()
			if res.Error != "" || res.Stalled != "" {
				t.Fatalf("poll %d: %+v", polls, res)
			}
			if res.Requests > 1 {
				t.Fatalf("poll %d sent %d requests over a budget share of 1", polls, res.Requests)
			}
			caught = res.CaughtUp
		}
		if polls < 7 {
			t.Errorf("caught up after %d polls of one page of 4: the share was not kept", polls)
		}
		got := map[string]bool{}
		rows := af.rows()
		for _, r := range rows {
			if got[keyOf(r)] {
				t.Errorf("%s twice", keyOf(r))
			}
			got[keyOf(r)] = true
		}
		if len(rows) != 25 {
			t.Errorf("%d rows, want 25", len(rows))
		}
	})
}

// Two copies of one alert (the same time, manager and id, indexed twice)
// are duplicates: they pass, one row, and the walk goes on.
func TestAlertEqualKeysPass(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		af := newAlertFleet(t, db, ScopeServer, "")
		af.switchOn(0)
		af.poll()
		t0 := af.now
		a := alertDoc(t0.Add(time.Second), "master", "2.1", "001", 10, "5760")
		af.idx.add(a, a, alertDoc(t0.Add(2*time.Second), "master", "2.2", "002", 10, "5760"))
		res := af.poll()
		if res.Stalled != "" || res.Error != "" || res.New != 2 || len(af.rows()) != 2 {
			t.Fatalf("poll: %+v", res)
		}
	})
}

// The second walk rereads the last hour (the reach): an alert the
// indexer took in late is kept, counted as late and raised like a live
// one; one taken in later than the reach after its own time is missed,
// as the route says. What was read changes nothing.
func TestAlertSecondWalkFindsLateAlerts(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		af := newAlertFleet(t, db, ScopeServer, "")
		af.switchOn(0)
		af.poll()
		t0 := af.now
		af.idx.add(alertDoc(t0.Add(time.Second), "master", "3.1", "001", 10, "5760"),
			alertDoc(t0.Add(3*time.Second), "master", "3.3", "002", 10, "5760"),
			alertDoc(t0.Add(2*time.Second), "master", "3.2", "003", 12, "5712"),
			alertDoc(t0.Add(2500*time.Millisecond), "master", "3.4", "004", 12, "5712"))
		af.idx.hidden["master/3.2"] = true
		af.idx.hidden["master/3.4"] = true
		res := af.poll()
		if res.New != 2 || !res.CaughtUp {
			t.Fatalf("first: %+v", res)
		}
		// 3.2 arrives 20 minutes late: within the reach
		af.now = af.now.Add(20 * time.Minute)
		af.idx.show("master", "3.2")
		res = af.poll()
		if res.New != 1 || res.Late != 1 || !res.Swept || res.Duplicates != 2 {
			t.Fatalf("late: %+v", res)
		}
		// The sweep read 3.1 again by its key
		var rereads int
		_ = db.QueryRow(t.Context(), `SELECT reread_count FROM wazuh_alert_keys WHERE manager = 'master' AND alert_id = '3.1'`).Scan(&rereads)
		if rereads != 1 {
			t.Errorf("3.1 reread %d times", rereads)
		}
		if st := af.state(); st.Late != 1 {
			t.Errorf("late count %d", st.Late)
		}
		if ids := af.raiser.ids(); strings.Join(ids, ",") != "3.1,3.3,3.2" {
			t.Errorf("raised %v", ids)
		}
		// 3.4 arrives two hours late while the reader polls on: beyond the
		// reach, missed
		for range 120 {
			af.now = af.now.Add(45 * time.Second)
			af.poll()
		}
		af.idx.show("master", "3.4")
		for range 8 {
			if res := af.poll(); res.New != 0 {
				t.Fatalf("an alert beyond the reach was read: %+v", res)
			}
		}
	})
}

// The second walk can't be starved: with a backlog the main walk never
// clears, it still has every fourth poll, and with a share of one request
// every second.
func TestAlertSecondWalkIsNotStarved(t *testing.T) {
	for _, tc := range []struct {
		budget, within int
	}{{30, 4}, {1, 2}} {
		t.Run(strconv.Itoa(tc.budget), func(t *testing.T) {
			eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
				withPageSize(t, 2)
				// the turns, not the spacing of sweeps
				withVar(t, &sweepEvery, 0)
				af := newAlertFleet(t, db, ScopeServer, "")
				af.exec(`UPDATE wazuh_connections SET request_budget = ? WHERE id = ?`, tc.budget, af.c.ID)
				af.switchOn(0)
				af.poll()
				t0 := af.now
				// The late one is older than everything the main walk has
				// still to read
				af.idx.add(alertDoc(t0.Add(time.Millisecond), "master", "4.0", "009", 10, "5712"))
				af.idx.hidden["master/4.0"] = true
				af.idx.add(alertDoc(t0.Add(2*time.Millisecond), "master", "4.1", "100", 10, "5760"))
				// until the main walk passed 4.1 (with one request a poll,
				// every second poll is the second walk's)
				for range 2 {
					af.poll()
				}
				if af.cursor().Pos.ID != "4.1" {
					t.Fatalf("cursor %+v", af.cursor().Pos)
				}
				for i := range 400 {
					af.idx.add(alertDoc(t0.Add(time.Duration(10+i)*time.Millisecond), "master", fmt.Sprintf("4.%d", 100+i), strconv.Itoa(200+i), 10, "5760"))
				}
				af.idx.show("master", "4.0")
				found := -1
				for i := range 8 {
					if res := af.poll(); res.Late > 0 {
						found = i + 1
						break
					}
				}
				if found < 0 || found > tc.within {
					t.Fatalf("the late alert was found after %d polls, want at most %d", found, tc.within)
				}
				if st := af.state(); st.ReadUpToAt.Time().After(t0.Add(time.Second)) {
					t.Fatalf("the backlog was cleared, the test proves nothing: %v", st.ReadUpToAt)
				}
			})
		})
	}
}

// The cursor survives an indexer that is down: the polls fail and say
// so, nothing moves, and the alerts of the outage are read once when it
// is back.
func TestAlertCursorAcrossIndexerRestart(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		af := newAlertFleet(t, db, ScopeServer, "")
		af.switchOn(0)
		af.poll()
		t0 := af.now
		af.idx.add(alertDoc(t0.Add(time.Second), "master", "5.1", "001", 10, "5760"))
		if res := af.poll(); res.New != 1 {
			t.Fatalf("before: %+v", res)
		}
		before := af.cursor().Pos
		af.idx.failNext = 3
		for i := range 10 {
			af.idx.add(alertDoc(af.now.Add(time.Duration(1+i)*time.Second), "master", fmt.Sprintf("5.%d", 10+i), "002", 10, strconv.Itoa(5700+i)))
		}
		for range 3 {
			res := af.poll()
			if res.Error == "" || res.New != 0 {
				t.Fatalf("down: %+v", res)
			}
		}
		if st := af.state(); st.State != "failing" || af.cursor().Pos != before {
			t.Fatalf("while down: %+v, cursor %+v", st, af.cursor().Pos)
		}
		res := af.poll()
		if res.New != 10 || res.Error != "" || !res.CaughtUp {
			t.Fatalf("back: %+v", res)
		}
		if n := len(af.rows()); n != 11 {
			t.Errorf("%d rows, want 11", n)
		}
		if st := af.state(); st.State != "ok" || st.Imported != 11 {
			t.Errorf("state: %+v", st)
		}
	})
}

// A poll that lost its claim to another instance in the middle of a page
// writes nothing: the other instance read the page, and the first one's
// write is refused, so nothing is kept twice and the cursor is the
// second's.
func TestAlertPollThatLostItsClaimWritesNothing(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		withPageSize(t, 3)
		af := newAlertFleet(t, db, ScopeServer, "")
		af.exec(`UPDATE wazuh_connections SET request_budget = 300 WHERE id = ?`, af.c.ID)
		af.switchOn(0)
		af.poll()
		t0 := af.now
		for i := range 7 {
			af.idx.add(alertDoc(t0.Add(time.Duration(i)*time.Second), "master", fmt.Sprintf("6.%d", i), strconv.Itoa(100+i), 10, "5760"))
		}
		af.now = af.now.Add(AlertPollEvery)
		started, release := make(chan struct{}), make(chan struct{})
		var first sync.Mutex
		blocked := false
		af.idx.before = func(q AlertQuery) {
			first.Lock()
			if blocked {
				first.Unlock()
				return
			}
			blocked = true
			first.Unlock()
			close(started)
			<-release
		}
		done := make(chan *AlertPollResult)
		go func() {
			res, err := af.s.PollAlertsNow(context.Background(), af.c.ID)
			if err != nil {
				t.Error(err)
			}
			done <- res
		}()
		<-started
		af.exec(`UPDATE wazuh_syncs SET claim_until_ms = 1 WHERE connection_id = ? AND kind = ?`, af.c.ID, SyncAlerts)
		second, err := af.s.PollAlertsNow(t.Context(), af.c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if second.New != 7 || !second.CaughtUp {
			t.Fatalf("second: %+v", second)
		}
		close(release)
		if res := <-done; res.Error != errSuperseded.Error() || res.New != 0 {
			t.Fatalf("first: %+v", res)
		}
		if n := len(af.rows()); n != 7 {
			t.Errorf("%d rows, want 7", n)
		}
	})
}

// Wazuh's alert id repeats across a cluster's nodes: the same id from
// two managers is two alerts.
func TestAlertKeyIsManagerAndID(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		af := newAlertFleet(t, db, ScopeServer, "")
		af.switchOn(0)
		af.poll()
		t0 := af.now
		af.idx.add(alertDoc(t0.Add(time.Second), "master", "1733500000.4711", "001", 10, "5760"),
			alertDoc(t0.Add(time.Second), "worker-1", "1733500000.4711", "002", 10, "5760"))
		if res := af.poll(); res.New != 2 {
			t.Fatalf("poll: %+v", res)
		}
	})
}

// A storm of one rule on one agent's registration and device is one row:
// alerts at most a minute apart join it, for at most ten minutes from
// first to last, also when a late alert comes before the first; a
// backfilled and a live alert never share a row; a new link starts a new
// one.
func TestAlertStormCollapses(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		af := newAlertFleet(t, db, ScopeServer, "")
		af.device("100000001", "pc-01", "203.0.113.5", "")
		af.fakes[af.c.ID].set(active("001", "pc-01", "203.0.113.5"), active("002", "pc-02", "203.0.113.6"))
		if _, err := af.s.SyncAgentsNow(t.Context(), af.c.ID); err != nil {
			t.Fatal(err)
		}
		af.exec(`UPDATE wazuh_connections SET request_budget = 300 WHERE id = ?`, af.c.ID)
		af.now = af.now.Add(time.Hour)
		on := af.now
		af.switchOn(1)
		id := 0
		next := func(at time.Time, agent, rule string) AlertDoc {
			id++
			return alertDoc(at, "master", fmt.Sprintf("7.%d", id), agent, 10, rule)
		}
		// A backfilled alert 30 s before the switch-on and a live one 20 s
		// after it: two rows
		af.idx.add(next(on.Add(-30*time.Second), "001", "5760"), next(on.Add(time.Second), "001", "5760"))
		// 20 more live alerts in 10 s: the live row
		for i := range 20 {
			af.idx.add(next(on.Add(time.Duration(2000+i*500)*time.Millisecond), "001", "5760"))
		}
		// another agent, another rule
		af.idx.add(next(on.Add(2*time.Second), "002", "5760"), next(on.Add(2*time.Second), "001", "5712"))
		res := af.poll()
		if res.New != 4 || res.Collapsed != 20 {
			t.Fatalf("poll: %+v", res)
		}
		var live *AlertRow
		for _, r := range af.rows() {
			if r.AgentID == "001" && r.RuleID == "5760" && r.Live {
				live = r
			}
		}
		if live == nil || live.Count != 21 || live.FirstMS != on.Add(time.Second).UnixMilli() {
			t.Fatalf("live row: %+v", live)
		}
		// The agent is linked now: a new storm
		af.register(af.c, "001", "100000001")
		if _, err := af.s.SyncAgentsNow(t.Context(), af.c.ID); err != nil {
			t.Fatal(err)
		}
		af.idx.add(next(af.now.Add(time.Second), "001", "5760"))
		if res := af.poll(); res.New != 1 {
			t.Fatalf("after the link: %+v", res)
		}
		// A row of ten minutes: one alert every 30 s for 15 minutes is two
		// rows, each at most ten minutes long, also with a late one 70 s
		// before the first
		start := af.now.Add(time.Hour)
		af.now = start
		for i := range 31 {
			af.idx.add(next(start.Add(time.Duration(i)*30*time.Second), "002", "5712"))
		}
		af.now = start.Add(20 * time.Minute)
		af.poll()
		af.idx.add(next(start.Add(-50*time.Second), "002", "5712"))
		// the next sweep starts a minute after the last
		af.now = af.now.Add(time.Minute)
		af.poll()
		var rows []*AlertRow
		var total int64
		for _, r := range af.rows() {
			if r.AgentID == "002" && r.RuleID == "5712" {
				rows = append(rows, r)
				total += r.Count
				if r.LastMS-r.FirstMS > StormSpan.Milliseconds() {
					t.Errorf("row %d spans %d ms", r.ID, r.LastMS-r.FirstMS)
				}
			}
		}
		if total != 32 || len(rows) < 3 {
			t.Fatalf("steady storm: %d rows holding %d alerts", len(rows), total)
		}
	})
}

// Every member of an alert is bounded: a huge description is cut, huge
// data is cut to 4 KB and marked, wrong types are left out and counted,
// a level that is no level skips the alert, and the walk goes on.
func TestAlertMembersAreBounded(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		af := newAlertFleet(t, db, ScopeServer, "")
		af.switchOn(0)
		af.poll()
		t0 := af.now
		huge := alertDoc(t0.Add(time.Second), "master", "8.1", "001", 10, "5760")
		huge.Description = raw(strings.Repeat("A\x00B ", 100_000))
		bigData := map[string]any{}
		for i := range 500 {
			bigData[fmt.Sprintf("k%03d", i)] = strings.Repeat("x", 10_000)
		}
		huge.Data = raw(bigData)
		wrong := alertDoc(t0.Add(2*time.Second), "master", "8.2", "002", 10, "5760")
		wrong.AgentID, wrong.AgentName = raw(17), raw(map[string]any{"x": 1})
		wrong.Groups = raw([]any{"sshd", 5, "has space", strings.Repeat("g", 300)})
		wrong.MITRE = raw("T1110; DROP TABLE")
		wrong.RuleID = raw(5712)
		wrong.Data = raw([]any{"not", "an", "object"})
		noLevel := alertDoc(t0.Add(3*time.Second), "master", "8.3", "003", 10, "5760")
		noLevel.Level = raw("high")
		badLevel := alertDoc(t0.Add(4*time.Second), "master", "8.4", "003", 99, "5760")
		after := alertDoc(t0.Add(5*time.Second), "master", "8.5", "004", 10, "5760")
		af.idx.add(huge, wrong, noLevel, badLevel, after)
		res := af.poll()
		if res.New != 3 || res.Unreadable != 2 || res.Error != "" || !res.CaughtUp {
			t.Fatalf("poll: %+v", res)
		}
		rows := map[string]*AlertRow{}
		for _, r := range af.rows() {
			rows[r.AlertID] = r
		}
		h := rows["8.1"]
		if len([]rune(h.Description)) > maxDescription || strings.ContainsAny(h.Description, "\x00 ") || len(h.Data) > MaxAlertData ||
			!strings.Contains(h.Data, `"_truncated":true`) || !json.Valid([]byte(h.Data)) {
			t.Errorf("huge: description %d runes, data %d bytes", len([]rune(h.Description)), len(h.Data))
		}
		w := rows["8.2"]
		if w.AgentID != "" || w.AgentName != "" || strings.Join(w.Groups, ",") != "sshd" || len(w.MITRE) != 0 || w.RuleID != "5712" ||
			w.Data != "" || w.Hidden < 5 {
			t.Errorf("wrong types: %+v", w)
		}
		if rows["8.5"] == nil || af.cursor().Pos.ID != "8.5" {
			t.Errorf("the walk did not go past the skipped alerts: cursor %+v", af.cursor().Pos)
		}
	})
}

// An alert too large to read whole is read with smaller pages, then
// without its data, then by its position alone; the page size the reader
// fell back to is kept for the next polls, and grows again after
// goodPollsToGrow polls that went well.
func TestAlertTooLargeIsPassedAndThePageSizeKept(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		withPageSize(t, 8)
		af := newAlertFleet(t, db, ScopeServer, "")
		af.exec(`UPDATE wazuh_connections SET request_budget = 300 WHERE id = ?`, af.c.ID)
		af.switchOn(0)
		af.poll()
		t0 := af.now
		for i := range 6 {
			af.idx.add(alertDoc(t0.Add(time.Duration(i)*time.Second), "master", fmt.Sprintf("9.%d", i), strconv.Itoa(100+i), 10, "5760"))
		}
		af.idx.tooLarge["9.2"] = AlertLight
		af.idx.tooLarge["9.4"] = AlertKeyOnly
		res := af.poll()
		if res.Error != "" || !res.CaughtUp || res.New != 5 || res.Unreadable != 1 {
			t.Fatalf("poll: %+v", res)
		}
		// The large alerts are read; later polls reread them without
		// trouble (the test's indexer answers them whole from now on). The
		// smaller shape was for those pages only
		af.idx.tooLarge = map[string]AlertShape{}
		size := af.cursor().PageSize
		if size >= 8 || af.cursor().ShapeAt != "" {
			t.Fatalf("page size %d, shape %d at %q after the fallback", size, af.cursor().PageShape, af.cursor().ShapeAt)
		}
		for range goodPollsToGrow {
			af.poll()
		}
		if grown := af.cursor().PageSize; grown <= size {
			t.Fatalf("page size %d after %d good polls, was %d", grown, goodPollsToGrow, size)
		}
	})
}

// With one request a poll, an alert too large to read even in a page of
// one is still passed: the shape the last poll got to is kept for that
// page, and the next poll takes it up, down to the alert's position.
func TestAlertTooLargeWithOneRequestAPoll(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		withPageSize(t, 4)
		af := newAlertFleet(t, db, ScopeServer, "")
		af.exec(`UPDATE wazuh_connections SET request_budget = 1 WHERE id = ?`, af.c.ID)
		af.switchOn(0)
		af.poll()
		t0 := af.now
		af.idx.add(alertDoc(t0.Add(time.Second), "master", "9.1", "101", 10, "5760"),
			alertDoc(t0.Add(2*time.Second), "master", "9.2", "102", 10, "5760"))
		af.idx.tooLarge["9.1"] = AlertKeyOnly
		for i := 0; i < 12 && af.cursor().Pos.ID != "9.2"; i++ {
			res := af.poll()
			if res.Requests > 1 || res.Stalled != "" || res.Error != "" {
				t.Fatalf("poll %d: %+v", i, res)
			}
		}
		if pos := af.cursor().Pos; pos.ID != "9.2" {
			t.Fatalf("the walk is stuck at %+v, shape %d at %q", pos, af.cursor().PageShape, af.cursor().ShapeAt)
		}
		// 9.1 was read by its position (unreadable), 9.2 whole
		if rows := af.rows(); len(rows) != 1 || rows[0].AlertID != "9.2" {
			t.Fatalf("rows %d", len(rows))
		}
	})
}

// What the reader can't follow stops it with a state that says why and
// since when, never in a loop: a full page that doesn't move forward
// (the same page again, or no usable sort on its last hit) and hits out
// of order. More hits than asked are cut, a hit that can't be read is
// skipped and counted, and a hit ahead of now is skipped and counted and
// never moves the walk past now.
func TestAlertHostileIndexer(t *testing.T) {
	for _, tc := range []struct {
		name    string
		set     func(af *alertFleet, t0 time.Time)
		stalled bool
	}{
		{"same page forever", func(af *alertFleet, t0 time.Time) { af.idx.ignoreAfter = true }, true},
		{"out of order", func(af *alertFleet, t0 time.Time) {
			af.idx.mangle = func(q AlertQuery, p *AlertPage) {
				p.Alerts = append([]AlertDoc{alertDoc(time.Unix(1, 0), "master", "0.1", "001", 10, "1")}, p.Alerts...)
			}
		}, true},
		{"no usable sort at the end of a full page", func(af *alertFleet, t0 time.Time) {
			af.idx.mangle = func(q AlertQuery, p *AlertPage) {
				for i := range p.Alerts {
					p.Alerts[i] = AlertDoc{BadSort: true}
				}
				for len(p.Alerts) < q.Size {
					p.Alerts = append(p.Alerts, AlertDoc{BadSort: true})
				}
			}
		}, true},
		{"more than asked", func(af *alertFleet, t0 time.Time) {
			af.idx.mangle = func(q AlertQuery, p *AlertPage) {
				if len(p.Alerts) > q.Size {
					p.Alerts = p.Alerts[:q.Size]
				}
			}
		}, false},
		{"a hit that can't be read", func(af *alertFleet, t0 time.Time) {
			af.idx.mangle = func(q AlertQuery, p *AlertPage) {
				if len(p.Alerts) > 0 {
					p.Alerts = append([]AlertDoc{{BadSort: true}}, p.Alerts...)
				}
			}
		}, false},
		{"in the future", func(af *alertFleet, t0 time.Time) {
			af.idx.mangle = func(q AlertQuery, p *AlertPage) {
				p.Alerts = append(p.Alerts, alertDoc(t0.Add(24*time.Hour), "master", "9.9", "001", 10, "1"))
			}
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
				withPageSize(t, 2)
				// a sweep in every poll: it is what meets the same page forever
				withVar(t, &sweepEvery, 0)
				af := newAlertFleet(t, db, ScopeServer, "")
				af.exec(`UPDATE wazuh_connections SET request_budget = 300 WHERE id = ?`, af.c.ID)
				af.switchOn(0)
				af.poll()
				t0 := af.now
				for i := range 5 {
					af.idx.add(alertDoc(t0.Add(time.Duration(i)*time.Second), "master", fmt.Sprintf("10.%d", i), strconv.Itoa(100+i), 10, strconv.Itoa(i)))
				}
				if res := af.poll(); res.Error != "" || res.New != 5 {
					t.Fatalf("before: %+v", res)
				}
				af.idx.add(alertDoc(af.now.Add(time.Second), "master", "10.10", "001", 10, "10"),
					alertDoc(af.now.Add(2*time.Second), "master", "10.11", "001", 10, "11"), alertDoc(af.now.Add(3*time.Second), "master", "10.12", "001", 10, "12"))
				tc.set(af, t0)
				res := af.poll()
				if res.Requests > 40 {
					t.Fatalf("poll: %+v", res)
				}
				st := af.state()
				if tc.stalled {
					if res.Stalled == "" || st.State != "stalled" || st.StalledSince == 0 || len(af.rows()) > 8 {
						t.Fatalf("stalled: %+v, state %+v", res, st)
					}
					since := st.StalledSince
					af.poll()
					if af.state().StalledSince != since {
						t.Errorf("the stall's time moved")
					}
					return
				}
				if res.Stalled != "" || res.Error != "" || len(af.rows()) != 8 || af.cursor().Pos.TimeMS > af.now.UnixMilli() {
					t.Fatalf("poll: %+v, %d rows, cursor %+v", res, len(af.rows()), af.cursor().Pos)
				}
				if tc.name == "in the future" && st.Future == 0 {
					t.Errorf("the future hit wasn't counted: %+v", st)
				}
				if tc.name == "a hit that can't be read" && st.Unreadable == 0 {
					t.Errorf("the unreadable hit wasn't counted: %+v", st)
				}
			})
		})
	}
}

// The switch-on time is stored: an alert between the switch-on and the
// first poll is read; the backfill reads up to a day before and keeps
// those alerts without raising them; switching off and on starts a new
// feed.
func TestAlertSwitchOnStartsThenOrBackfills(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		af := newAlertFleet(t, db, ScopeServer, "")
		t0 := af.now
		af.idx.add(alertDoc(t0.Add(-time.Hour), "master", "11.1", "001", 10, "5760"))
		if _, err := af.s.PollAlertsNow(t.Context(), af.c.ID); !errors.Is(err, ErrAlertsOff) {
			t.Fatalf("off: %v", err)
		}
		af.switchOn(0)
		af.idx.add(alertDoc(t0.Add(time.Second), "master", "11.2", "001", 10, "5761"))
		if res := af.poll(); res.New != 1 {
			t.Fatalf("the alert after the switch-on: %+v", res)
		}
		if _, _, err := af.s.UpdateAlertImport(t.Context(), af.c.ID, AlertImportInput{Enabled: ptr(false)}); err != nil {
			t.Fatal(err)
		}
		af.idx.add(alertDoc(af.now.Add(time.Second), "master", "11.3", "001", 10, "5762"))
		af.now = af.now.Add(time.Hour)
		af.switchOn(24)
		res := af.poll()
		// A new feed: 11.1, 11.2 and 11.3 again, all backfilled
		if res.New != 3 {
			t.Fatalf("backfill: %+v", res)
		}
		for _, r := range af.rows() {
			if r.RaiseState == RaisePending {
				t.Errorf("%s waits for the rules", r.AlertID)
			}
		}
	})
}

// A feed is the connection's generation: another indexer starts a new
// one, whose alerts aren't deduplicated against the old keys and whose
// cursor starts afresh, and the old feed's waiting rows are never raised;
// a poll that read under the old feed writes nothing into the new one.
func TestAlertFeedIdentity(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		af := newAlertFleet(t, db, ScopeServer, "")
		af.switchOn(0)
		af.poll()
		af.raiser.fail = errors.New("rules down")
		af.idx.add(alertDoc(af.now.Add(time.Second), "master", "12.1", "001", 10, "5760"))
		af.poll()
		if n, _ := pendingAlerts(t.Context(), db, af.c.ID); n != 1 {
			t.Fatalf("%d pending", n)
		}
		// Another indexer
		if _, _, err := af.s.Update(t.Context(), af.c.ID, Input{IndexerURL: ptr("https://other.example.org:9200"), IndexerUser: ptr("neodesk"),
			IndexerPassword: ptr("Idx-Secr3t.")}); err != nil {
			t.Fatal(err)
		}
		af.raiser.fail = nil
		// The same manager and id on the new indexer, after the change
		af.idx.alerts = nil
		af.idx.add(alertDoc(af.now.Add(time.Second), "master", "12.1", "001", 10, "5760"))
		res := af.poll()
		if res.New != 1 {
			t.Fatalf("the new feed: %+v", res)
		}
		if ids := af.raiser.ids(); len(ids) != 1 {
			t.Fatalf("raised %v: the old feed's waiting row was raised too", ids)
		}
		// A quick off and on while a poll reads: its write is refused
		var once sync.Once
		af.idx.before = func(AlertQuery) {
			once.Do(func() {
				_, _, _ = af.s.UpdateAlertImport(t.Context(), af.c.ID, AlertImportInput{Enabled: ptr(false)})
				_, _, _ = af.s.UpdateAlertImport(t.Context(), af.c.ID, AlertImportInput{Enabled: ptr(true)})
			})
		}
		af.idx.add(alertDoc(af.now.Add(time.Second), "master", "12.2", "001", 10, "5760"))
		if res := af.poll(); res.New != 0 || res.Error != errSuperseded.Error() {
			t.Fatalf("a poll across an off and on: %+v", res)
		}
	})
}

// The poller keeps to its share of the budget and says it is behind;
// the lag grows while it is, and is small once it caught up.
func TestAlertPollKeepsItsBudgetShareAndReportsLag(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		withPageSize(t, 2)
		af := newAlertFleet(t, db, ScopeServer, "")
		if got := alertPages(af.c); got != 2 {
			t.Fatalf("share of 30 a minute: %d requests a poll", got)
		}
		af.switchOn(0)
		af.poll()
		t0 := af.now
		for i := range 30 {
			af.idx.add(alertDoc(t0.Add(time.Duration(i)*100*time.Millisecond), "master", fmt.Sprintf("13.%d", i), strconv.Itoa(100+i), 10, "5760"))
		}
		res := af.poll()
		if res.Requests != 2 || !res.Behind || res.CaughtUp {
			t.Fatalf("poll: %+v", res)
		}
		if st := af.state(); st.State != "behind" || st.LagSeconds < AlertPollEvery.Seconds() {
			t.Errorf("behind: %+v", st)
		}
		for range 30 {
			af.poll()
		}
		if st := af.state(); st.State != "ok" || st.Imported != 30 || st.LagSeconds > AlertPollEvery.Seconds() {
			t.Errorf("caught up: %+v", st)
		}
	})
}

// The loop guard: an alert about an event this installation sent is kept
// and marked, and never handed to the rules; one about another
// installation's event is.
func TestAlertAboutOwnEventsNeverRaises(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		af := newAlertFleet(t, db, ScopeServer, "")
		own, err := af.s.installationID(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		af.switchOn(0)
		af.poll()
		t0 := af.now
		mine := alertDoc(t0.Add(time.Second), "master", "14.1", "000", 10, "117900", "neodesk", "neodesk_signin")
		mine.Integration, mine.Instance = raw("neodesk"), raw(own)
		other := alertDoc(t0.Add(2*time.Second), "master", "14.2", "000", 10, "117901", "neodesk")
		other.Integration, other.Instance = raw("neodesk"), raw("another-installation")
		af.idx.add(mine, other)
		if res := af.poll(); res.New != 2 || res.NeoDesk != 2 {
			t.Fatalf("poll: %+v", res)
		}
		if ids := af.raiser.ids(); strings.Join(ids, ",") != "14.2" {
			t.Fatalf("handed %v", ids)
		}
		for _, r := range af.rows() {
			if r.AlertID == "14.1" && (!r.OwnEvent || r.RaiseState != RaiseNone) {
				t.Errorf("own event: %+v", r)
			}
		}
	})
}

// An alert about a line of a device's own audit file (origin device) is
// about NeoDesk and reaches the rules, also when the line carries this
// installation's id: the server never sends such a line, so it can't
// loop through the event target, and a device can't silence its own
// alerts by writing the id. v4 reads the origin from the alert's data.
func TestAlertAboutADeviceAuditLineIsNotOwn(t *testing.T) {
	sample := catalogue.Sample(func() catalogue.Row { r, _ := catalogue.Lookup(catalogue.Event, "client.session.started"); return r }())
	integration, instance, origin := v4LoopMarks(sample)
	if string(integration) != `"neodesk"` || instance != nil || string(origin) != `"device"` {
		t.Fatalf("loop marks of a device line: %s %s %s", integration, instance, origin)
	}
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		af := newAlertFleet(t, db, ScopeServer, "")
		own, err := af.s.installationID(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		// The session row is level 3
		if _, _, err := af.s.Update(t.Context(), af.c.ID, Input{MinLevel: ptr(3)}); err != nil {
			t.Fatal(err)
		}
		af.switchOn(0)
		af.poll()
		t0 := af.now
		// The session row, and the endpoint rules on it, with the groups the
		// pack gives them; the endpoint one carries this installation's id
		session := alertDoc(t0.Add(time.Second), "master", "16.1", "000", 3, "117094", "neodesk", "neodesk_session", catalogue.SessionLetInGroup)
		session.Integration, session.Origin = raw("neodesk"), raw("device")
		endpoint := []string{"neodesk", "neodesk_session", catalogue.CorrelationGroup, catalogue.SessionLetInGroup, catalogue.EndpointGroup}
		forged := alertDoc(t0.Add(2*time.Second), "master", "16.2", "000", 12, "117908", endpoint...)
		forged.Integration, forged.Instance, forged.Origin = raw("neodesk"), raw(own), raw("device")
		relay := alertDoc(t0.Add(3*time.Second), "master", "16.3", "000", 12, "117909", endpoint...)
		relay.Integration, relay.Origin = raw("neodesk"), raw("device")
		mine := alertDoc(t0.Add(4*time.Second), "master", "16.4", "000", 10, "117900", "neodesk", "neodesk_signin")
		mine.Integration, mine.Instance, mine.Origin = raw("neodesk"), raw(own), raw("server")
		af.idx.add(session, forged, relay, mine)
		if res := af.poll(); res.New != 4 {
			t.Fatalf("poll: %+v", res)
		}
		handed := map[string]bool{}
		for _, a := range af.raiser.all() {
			handed[a.AlertID] = a.AboutNeoDesk
		}
		if len(handed) != 3 || !handed["16.1"] || handed["16.2"] || handed["16.3"] {
			t.Fatalf("handed (alert: about NeoDesk) %v; want 16.1 true, 16.2 and 16.3 false, 16.4 kept back as own", handed)
		}
		for _, r := range af.rows() {
			if r.AlertID != "16.4" && r.OwnEvent {
				t.Errorf("device line taken for this installation's own event: %+v", r)
			}
		}
	})
}

// An imported endpoint detection goes through the import and the alert
// rules to one NeoDesk alert: the default rule takes it because the
// import doesn't count it as about NeoDesk, and the session row it
// follows, which is about NeoDesk, raises nothing.
func TestImportedEndpointDetectionRaisesOneNeoDeskAlert(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		af := newAlertFleet(t, db, ScopeServer, "")
		ctx := t.Context()
		if err := integrations.Ensure(ctx, db); err != nil {
			t.Fatal(err)
		}
		engine := alerts.New(alerts.Options{DB: db, Integrations: integrations.New(integrations.Options{DB: db})})
		af.s.SetAlertRaiser(engineRaiser{e: engine, db: db})
		if _, _, err := af.s.Update(ctx, af.c.ID, Input{MinLevel: ptr(3)}); err != nil {
			t.Fatal(err)
		}
		af.switchOn(0)
		af.poll()
		t0 := af.now
		session := alertDoc(t0.Add(time.Second), "master", "18.1", "001", 3, "117094", "neodesk", "neodesk_session", catalogue.SessionLetInGroup)
		session.Integration, session.Origin = raw("neodesk"), raw("device")
		detection := alertDoc(t0.Add(2*time.Second), "master", "18.2", "001", 12, "117908",
			"neodesk", "neodesk_session", catalogue.CorrelationGroup, catalogue.SessionLetInGroup, catalogue.EndpointGroup)
		detection.Integration, detection.Origin = raw("neodesk"), raw("device")
		af.idx.add(session, detection)
		if res := af.poll(); res.New != 2 {
			t.Fatalf("poll: %+v", res)
		}
		engine.Wait()
		rows, err := db.Query(ctx, `SELECT COALESCE(external_id, '') FROM alert_history ORDER BY id`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var raised []string
		for rows.Next() {
			var ext string
			if err := rows.Scan(&ext); err != nil {
				t.Fatal(err)
			}
			raised = append(raised, ext)
		}
		if len(raised) != 1 || !strings.Contains(raised[0], "18.2") {
			t.Fatalf("raised %v, want one alert for the detection 18.2", raised)
		}
	})
}

// engineRaiser hands imported alerts to the alert rules, as the console
// does (console/wazuh_alerts.go).
type engineRaiser struct {
	e  *alerts.Engine
	db *store.DB
}

func (r engineRaiser) RaiseWazuh(ctx context.Context, list []ImportedAlert) (int, map[int64]HeldBack, error) {
	out := make([]alerts.WazuhAlert, 0, len(list))
	for _, a := range list {
		out = append(out, alerts.WazuhAlert{RowID: a.RowID, Feed: a.Feed, ConnectionID: a.ConnectionID, ConnectionName: a.ConnectionName,
			Manager: a.Manager, AlertID: a.AlertID, TimeMS: a.TimeMS, AgentID: a.AgentID, AgentName: a.AgentName, DeviceID: a.DeviceID,
			DeviceName: a.DeviceName, OrgID: a.OrgID, Level: a.Level, RuleID: a.RuleID, Description: a.Description, Groups: a.Groups,
			MITRE: a.MITRE, AboutNeoDesk: a.AboutNeoDesk})
	}
	n, _, err := r.e.RaiseWazuhHeld(ctx, out)
	return n, nil, err
}

func (r engineRaiser) ImportSwitchedOn(ctx context.Context) error {
	_, err := alerts.EnsureDefaultWazuhRule(ctx, r.db)
	return err
}

func (r engineRaiser) WorkOf(context.Context, string) (AlertWork, error) { return AlertWork{}, nil }

// An endpoint rule's alert is a detection on a device: the import keeps
// it out of "about NeoDesk", so ordinary Wazuh alert rules and the
// default rule take it; the session row it follows stays about NeoDesk.
func TestEndpointAlertsAreNotAboutNeoDesk(t *testing.T) {
	for _, c := range []struct {
		rule        string
		integration string
		groups      []string
		about       bool
	}{
		{"117094", "neodesk", []string{"neodesk", "neodesk_session", catalogue.SessionLetInGroup}, true},
		{"117908", "neodesk", []string{"neodesk", "neodesk_session", catalogue.CorrelationGroup, catalogue.SessionLetInGroup, catalogue.EndpointGroup}, false},
		{"117910", "", []string{"neodesk", "neodesk_device", catalogue.CorrelationGroup, catalogue.EndpointGroup}, false},
		// A direct session is a detection too (W88)
		{"117916", "neodesk", []string{"neodesk_session", catalogue.CorrelationGroup, catalogue.SessionLetInGroup, catalogue.EndpointGroup}, false},
	} {
		doc := alertDoc(time.Unix(1_765_000_000, 0), "master", "17.1", "001", 12, c.rule, c.groups...)
		if c.integration != "" {
			doc.Integration, doc.Origin = raw(c.integration), raw("device")
		}
		a, ok := cleanAlert(doc, "own-installation")
		if !ok || a.AboutNeoDesk != c.about || a.OwnEvent {
			t.Errorf("rule %s: about NeoDesk %v (want %v), own %v", c.rule, a.AboutNeoDesk, c.about, a.OwnEvent)
		}
	}
}

// An organization's connection imports only its own agents' alerts: an
// agent it doesn't have is skipped and counted, and the import can't be
// switched on without the agents sync. An alert carries the device its
// agent is linked to, and a device that left the organization before
// its row's turn makes the row unfit: it isn't raised.
func TestAlertOrganizationConnection(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		af := newAlertFleet(t, db, ScopeOrganization, "acme")
		af.exec(`UPDATE wazuh_connections SET sync_agents = 0 WHERE id = ?`, af.c.ID)
		if _, _, err := af.s.UpdateAlertImport(t.Context(), af.c.ID, AlertImportInput{Enabled: ptr(true)}); err == nil || !strings.Contains(err.Error(), "agent sync") {
			t.Fatalf("switched on without the agents sync: %v", err)
		}
		af.exec(`UPDATE wazuh_connections SET sync_agents = 1, agent_group = '' WHERE id = ?`, af.c.ID)
		// Without an agent group every agent of a shared manager would count
		// (a connection made before groups were required)
		if _, _, err := af.s.UpdateAlertImport(t.Context(), af.c.ID, AlertImportInput{Enabled: ptr(true)}); err == nil || !strings.Contains(err.Error(), "agent group") {
			t.Fatalf("switched on without an agent group: %v", err)
		}
		af.exec(`UPDATE wazuh_connections SET agent_group = 'default' WHERE id = ?`, af.c.ID)
		// Switched on before any agent sync: nothing is read until one is
		// complete, so no alert spends its key
		af.switchOn(0)
		af.idx.add(alertDoc(af.now.Add(time.Second), "master", "15.0", "001", 10, "5760"))
		if res := af.poll(); res.NotReading != noAgentSync || res.Requests != 0 || res.New+res.Foreign != 0 {
			t.Fatalf("before the agent sync: %+v", res)
		}
		if st := af.state(); st.State != "waiting_agents" {
			t.Fatalf("state before the agent sync: %+v", st)
		}
		af.device("100000001", "pc-01", "203.0.113.5", "acme")
		af.device("100000002", "pc-02", "203.0.113.6", "acme")
		af.fakes[af.c.ID].set(active("001", "pc-01", "203.0.113.5"), active("002", "pc-02", "203.0.113.6"))
		if _, err := af.s.SyncAgentsNow(t.Context(), af.c.ID); err != nil {
			t.Fatal(err)
		}
		for _, l := range [][2]string{{"001", "100000001"}, {"002", "100000002"}} {
			af.register(af.c, l[0], l[1])
		}
		af.next()
		if _, err := af.s.SyncAgentsNow(t.Context(), af.c.ID); err != nil {
			t.Fatal(err)
		}
		af.c, _ = af.s.Connection(t.Context(), af.c.ID)
		// 15.0 came before the sync and is read now, its key unspent
		if res := af.poll(); res.New != 1 || res.Foreign != 0 {
			t.Fatalf("after the agent sync: %+v", res)
		}
		t0 := af.now
		af.raiser.fail = errors.New("rules down")
		af.idx.add(alertDoc(t0.Add(time.Second), "master", "15.1", "001", 10, "5760"),
			alertDoc(t0.Add(time.Second), "master", "15.2", "002", 10, "5760"),
			alertDoc(t0.Add(time.Second), "master", "15.9", "009", 10, "5760"))
		res := af.poll()
		if res.New != 2 || res.Foreign != 1 {
			t.Fatalf("poll: %+v", res)
		}
		if st := af.state(); st.Foreign != 1 {
			t.Errorf("foreign count %d", st.Foreign)
		}
		// 100000002 moves to globex before its row's turn
		af.exec(`UPDATE org_devices SET org_id = 'globex' WHERE device_id = '100000002'`)
		af.raiser.fail = nil
		res = af.poll()
		if res.Handed != 1 || res.Unfit != 1 || strings.Join(af.raiser.ids(), ",") != "15.0,15.1" {
			t.Fatalf("raise: %+v, handed %v", res, af.raiser.ids())
		}
		if a := af.raiser.handed[1]; a.DeviceID != "100000001" || a.OrgID != "acme" {
			t.Errorf("handed: %+v", a)
		}
	})
}

// Raising: what is stored and waiting is raised also while the search
// fails; a failed raise leaves it waiting; when more than the bound waits
// the reader waits ("raising"); a row that waited longer than a day is
// counted expired, never pruned while waiting.
func TestAlertRaising(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		withVar(t, &maxPendingAlerts, 3)
		af := newAlertFleet(t, db, ScopeServer, "")
		af.exec(`UPDATE wazuh_connections SET request_budget = 300 WHERE id = ?`, af.c.ID)
		af.switchOn(0)
		af.poll()
		af.raiser.fail = errors.New("rules down")
		for i := range 5 {
			af.idx.add(alertDoc(af.now.Add(time.Duration(1+i)*time.Second), "master", fmt.Sprintf("16.%d", i), strconv.Itoa(100+i), 10, "5760"))
		}
		res := af.poll()
		if res.New != 5 || res.Handed != 0 || res.Error == "" {
			t.Fatalf("rules down: %+v", res)
		}
		af.idx.add(alertDoc(af.now.Add(time.Second), "master", "16.9", "199", 10, "5760"))
		if res := af.poll(); !res.Raising || res.New != 0 || res.Requests != 0 {
			t.Fatalf("over the bound: %+v", res)
		}
		if st := af.state(); st.State != "raising" || st.Pending != 5 {
			t.Fatalf("state: %+v", st)
		}
		// Pruning keeps the waiting rows whatever their age
		af.exec(`UPDATE wazuh_alerts SET last_ms = 1 WHERE connection_id = ?`, af.c.ID)
		if err := af.s.PruneAlerts(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := len(af.rows()); n != 5 {
			t.Fatalf("pruned waiting rows: %d left", n)
		}
		// The search fails, the rules are back: what waits is raised
		af.raiser.fail = nil
		af.idx.failNext = 10
		res = af.poll()
		if res.Handed != 5 || res.Error == "" {
			t.Fatalf("search down: %+v", res)
		}
		// A row waiting longer than a day is expired
		af.raiser.fail = errors.New("rules down")
		af.idx.failNext = 0
		af.poll()
		af.exec(`UPDATE wazuh_alerts SET imported_ms = 1 WHERE connection_id = ? AND raise_state = ?`, af.c.ID, RaisePending)
		af.poll()
		if st := af.state(); st.Expired != 1 {
			t.Errorf("expired %d", st.Expired)
		}
	})
}

// Rows go after the days the connection keeps them and beyond the cap,
// in batches, at import and every hour, and the state says when the cap
// dropped rows; keys go after 26 hours, whatever the reach is.
func TestAlertRetention(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		withVar(t, &pruneBatch, 2)
		withVar(t, &maxAlertRows, 4)
		af := newAlertFleet(t, db, ScopeServer, "")
		af.exec(`UPDATE wazuh_connections SET request_budget = 300 WHERE id = ?`, af.c.ID)
		if _, _, err := af.s.UpdateAlertImport(t.Context(), af.c.ID, AlertImportInput{KeepDays: ptr(1)}); err != nil {
			t.Fatal(err)
		}
		af.switchOn(24)
		t0 := af.now
		for i := range 6 {
			af.idx.add(alertDoc(t0.Add(-time.Duration(20-i)*time.Hour), "master", fmt.Sprintf("17.%d", i), strconv.Itoa(100+i), 10, "5760"))
		}
		af.poll()
		// The cap at import: four rows of six, the oldest gone
		rows := af.rows()
		if len(rows) != 4 || rows[0].AlertID != "17.2" {
			t.Fatalf("after the import: %d rows from %s", len(rows), rows[0].AlertID)
		}
		if st := af.state(); st.Capped != 2 || st.CappedAt == 0 {
			t.Errorf("capped: %+v", st)
		}
		// 17.2 is 25 hours old now
		af.now = t0.Add(7 * time.Hour)
		if err := af.s.PruneAlerts(t.Context()); err != nil {
			t.Fatal(err)
		}
		if rows := af.rows(); len(rows) != 3 || rows[0].AlertID != "17.3" {
			t.Fatalf("after the days: %d rows", len(rows))
		}
		// Keys are kept 26 hours whatever the reach is (an hour here): of
		// the keys 20 to 15 hours before t0, only 17.0's is older than that
		keys := func() int {
			var n int
			_ = db.QueryRow(t.Context(), `SELECT COUNT(*) FROM wazuh_alert_keys`).Scan(&n)
			return n
		}
		if n := keys(); n != 5 {
			t.Errorf("%d keys at t0 + 7 h, want 5", n)
		}
		if st := af.state(); st.Pruned != 1 {
			t.Errorf("pruned %d", st.Pruned)
		}
		af.now = t0.Add(27 * time.Hour)
		if err := af.s.PruneAlerts(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := keys(); n != 0 {
			t.Errorf("%d keys at t0 + 27 h, want 0", n)
		}
	})
}

// A live alert of a correlation rule about this installation's own events
// that the server acts on (117900) is handed to the server's responder
// once, with its data; another installation's alert, and the same alert
// read again, are not.
func TestOwnCorrelationAlertReachesTheServerResponder(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		af := newAlertFleet(t, db, ScopeServer, "")
		own, err := af.s.installationID(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var got []ServerAlert
		af.s.SetServerResponder(func(_ context.Context, a ServerAlert) { got = append(got, a) })
		af.switchOn(0)
		af.poll()
		t0 := af.now
		mine := alertDoc(t0.Add(time.Second), "master", "15.1", "000", 10, "117900", "neodesk", "neodesk_correlation")
		mine.Integration, mine.Instance = raw("neodesk"), raw(own)
		mine.Data = raw(map[string]any{"neodesk": map[string]any{"actor": map[string]any{"ip": "198.51.100.9"}}})
		other := alertDoc(t0.Add(2*time.Second), "master", "15.2", "001", 10, "117900", "neodesk", "neodesk_correlation")
		other.Integration, other.Instance = raw("neodesk"), raw("another-installation")
		af.idx.add(mine, other)
		af.poll()
		af.poll()
		if len(got) != 1 || got[0].RuleID != "117900" {
			t.Fatalf("handed %+v", got)
		}
		if _, _, _, ip := got[0].Actor(); ip != "198.51.100.9" {
			t.Fatalf("the alert's address: %q", ip)
		}
	})
}

// A server alert counts for the ban only when it came through this
// installation's own transport: the agent and location of the heartbeat
// the last delivery check found. An event anyone wrote to a log another
// agent reads ("logger -t neodesk" on a monitored device) carries the
// installation's id but another agent or location; before a heartbeat
// was found the connection can't tell.
func TestServerAlertTrustsOnlyItsOwnTransport(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		af := newAlertFleet(t, db, ScopeServer, "")
		own, err := af.s.installationID(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var got []ServerAlert
		af.s.SetServerResponder(func(_ context.Context, a ServerAlert) { got = append(got, a) })
		af.switchOn(0)
		af.poll()
		t0 := af.now
		const file = "/var/lib/neodesk/wazuh/neodesk.json"
		sent := alertDoc(t0.Add(time.Second), "master", "16.1", "000", 10, "117900", "neodesk", "neodesk_correlation")
		sent.Integration, sent.Instance, sent.Location = raw("neodesk"), raw(own), raw(file)
		forged := alertDoc(t0.Add(2*time.Second), "master", "16.2", "007", 10, "117900", "neodesk", "neodesk_correlation")
		forged.Integration, forged.Instance, forged.Location = raw("neodesk"), raw(own), raw("journald")
		sameAgent := alertDoc(t0.Add(3*time.Second), "master", "16.3", "000", 10, "117902", "neodesk", "neodesk_correlation")
		sameAgent.Integration, sameAgent.Instance, sameAgent.Location = raw("neodesk"), raw(own), raw("/var/log/syslog")
		// The same path on another agent: its own copy of the file
		samePath := alertDoc(t0.Add(4*time.Second), "master", "16.4", "008", 10, "117900", "neodesk", "neodesk_correlation")
		samePath.Integration, samePath.Instance, samePath.Location = raw("neodesk"), raw(own), raw(file)
		// A line of a device's own audit file (origin device), even with
		// this installation's id: never this installation's event (#990),
		// so it isn't handed over at all
		deviceLine := alertDoc(t0.Add(5*time.Second), "master", "16.5", "009", 10, "117900", "neodesk", "neodesk_correlation")
		deviceLine.Integration, deviceLine.Instance, deviceLine.Origin = raw("neodesk"), raw(own), raw("device")
		deviceLine.Location = raw("/var/lib/neodesk-audit/device-audit.json")
		af.idx.add(sent, forged, sameAgent, samePath, deviceLine)
		af.poll()
		af.poll()
		if len(got) != 4 || got[0].AgentID != "000" || got[0].Location != file || got[1].AgentID != "007" || got[1].Location != "journald" {
			t.Fatalf("handed %+v", got)
		}
		// Events in file mode, the one mode the ban acts on
		if _, err := db.Exec(t.Context(), `UPDATE wazuh_connections SET event_settings = '{"enabled":true,"mode":"file"}' WHERE id = ?`, af.c.ID); err != nil {
			t.Fatal(err)
		}
		// A check that didn't find its heartbeat proves nothing, whatever
		// it holds
		missed, _ := json.Marshal(LoopbackResult{State: "not_found", Stage: "pipeline", AgentID: "000", Location: file})
		if _, err := db.Exec(t.Context(), `UPDATE wazuh_connections SET event_loopback = ? WHERE id = ?`, string(missed), af.c.ID); err != nil {
			t.Fatal(err)
		}
		for i, want := range []string{"unknown", "unknown", "unknown", "unknown"} {
			if ok, why := af.s.OwnTransport(t.Context(), got[i]); ok || why != want {
				t.Errorf("alert %d before a heartbeat was found: %v %q", i, ok, why)
			}
		}
		mode := func(m string) {
			t.Helper()
			if _, err := db.Exec(t.Context(), `UPDATE wazuh_connections SET event_settings = ? WHERE id = ?`,
				`{"enabled":true,"mode":"`+m+`"}`, af.c.ID); err != nil {
				t.Fatal(err)
			}
		}
		// In API mode every event is agent 000 at API-Webhook, whoever sent
		// it (the probe's case); in syslog mode the location is the
		// sender's address: neither says it was NeoDesk's (W95)
		apiHeartbeat, _ := json.Marshal(LoopbackResult{State: "found", Stage: "complete", AgentID: "000", Location: "API-Webhook"})
		if _, err := db.Exec(t.Context(), `UPDATE wazuh_connections SET event_loopback = ? WHERE id = ?`, string(apiHeartbeat), af.c.ID); err != nil {
			t.Fatal(err)
		}
		viaAPI := got[0]
		viaAPI.AgentID, viaAPI.Location = "000", "API-Webhook"
		for _, m := range []string{ModeAPI, ModeSyslog} {
			mode(m)
			if ok, why := af.s.OwnTransport(t.Context(), viaAPI); ok || why != "mode" {
				t.Errorf("an alert through the %s mode: %v %q", m, ok, why)
			}
		}
		if af.s.BanTransport(t.Context()) {
			t.Error("the ban's transport is there without file mode")
		}
		mode(ModeFile)
		if !af.s.BanTransport(t.Context()) {
			t.Error("the ban's transport isn't there in file mode")
		}
		found, _ := json.Marshal(LoopbackResult{State: "found", Stage: "complete", AgentID: "000", Location: file})
		if _, err := db.Exec(t.Context(), `UPDATE wazuh_connections SET event_loopback = ? WHERE id = ?`, string(found), af.c.ID); err != nil {
			t.Fatal(err)
		}
		for i, want := range []string{"", "elsewhere", "elsewhere", "elsewhere"} {
			if ok, why := af.s.OwnTransport(t.Context(), got[i]); ok != (want == "") || why != want {
				t.Errorf("alert %d: %v %q, want %q", i, ok, why, want)
			}
		}
		// The same connection as one of an organization, which doesn't get the
		// events of the whole installation
		if _, err := db.Exec(t.Context(), `UPDATE wazuh_connections SET scope = 'organization', org_id = 'acme' WHERE id = ?`, af.c.ID); err != nil {
			t.Fatal(err)
		}
		if ok, why := af.s.OwnTransport(t.Context(), got[0]); ok || why != "organization" {
			t.Errorf("an alert of an organization's connection: %v %q", ok, why)
		}
		if af.s.BanTransport(t.Context()) {
			t.Error("the ban's transport is there through an organization's connection")
		}
	})
}

// The metric of the reader's state names the state the connection page
// shows, one state at a time.
func TestAlertReaderStateMetric(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		af := newAlertFleet(t, db, ScopeServer, "")
		now := func() string {
			t.Helper()
			reg := prometheus.NewRegistry()
			reg.MustRegister(af.s.Collector())
			families, err := reg.Gather()
			if err != nil {
				t.Fatal(err)
			}
			var on []string
			for _, f := range families {
				if f.GetName() != "neodesk_wazuh_alert_reader_state" {
					continue
				}
				if len(f.GetMetric()) != len(ReaderStates) {
					t.Errorf("%d states, want %d", len(f.GetMetric()), len(ReaderStates))
				}
				for _, m := range f.GetMetric() {
					if m.GetGauge().GetValue() == 1 {
						for _, l := range m.GetLabel() {
							if l.GetName() == "state" {
								on = append(on, l.GetValue())
							}
						}
					}
				}
			}
			return strings.Join(on, ",")
		}
		if got := now(); got != "off" {
			t.Errorf("before the switch-on: %q", got)
		}
		af.switchOn(0)
		if got := now(); got != "waiting" {
			t.Errorf("before the first poll: %q", got)
		}
		af.poll()
		if got, shown := now(), af.state().State; got != shown || got != "ok" {
			t.Errorf("after a poll: %q, the page shows %q", got, shown)
		}
		if _, err := db.Exec(t.Context(), `UPDATE wazuh_cursors SET stalled_reason = 'x', stalled_ms = 1`); err != nil {
			t.Fatal(err)
		}
		if got := now(); got != "stalled" {
			t.Errorf("stalled: %q", got)
		}
	})
}
