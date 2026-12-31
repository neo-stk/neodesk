package wazuh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/devicefields"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

const vulnerabilitySearch = "POST /wazuh-states-vulnerabilities-*/_search"

func (fl *fleet) stateConnection(c *Connection, f *fakeAgents, httpFake *fake) *Connection {
	fl.t.Helper()
	out, _, err := fl.s.Update(fl.t.Context(), c.ID, Input{IndexerURL: new(httpFake.srv.URL), IndexerUser: new("neodesk"),
		IndexerPassword: new("indexer-Passw0rd."), CACerts: new(httpFake.caPEM())})
	if err != nil {
		fl.t.Fatal(err)
	}
	f.Client = clientOf(fl.t, fl.s, out)
	return out
}

func (fl *fleet) linkedStateFixture(scope, org string) (*Connection, *fakeAgents, *fake) {
	fl.t.Helper()
	w := newFake(fl.t)
	w.routes[vulnerabilitySearch] = "state_vulnerabilities"
	c, f := fl.connection(scope, org, active("001", "pc", ""))
	c = fl.stateConnection(c, f, w)
	fl.device("100000001", "pc", "", org)
	fl.sync(c)
	c, err := fl.s.Connection(fl.t.Context(), c.ID)
	if err != nil {
		fl.t.Fatal(err)
	}
	if _, err := fl.s.Link(fl.t.Context(), c.ID, "001", "100000001", "test"); err != nil {
		fl.t.Fatal(err)
	}
	return c, f, w
}

func (fl *fleet) vulnerabilityState(c *Connection) *VulnerabilityState {
	fl.t.Helper()
	as, err := fl.s.DeviceAgents(fl.t.Context(), "100000001")
	if err != nil || len(as) != 1 {
		fl.t.Fatalf("device summary: %+v %v", as, err)
	}
	return as[0].State.Vulnerabilities
}

func TestStateAggregationPagesAndInventoryScope(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		c, _, w := fl.linkedStateFixture(ScopeOrganization, "acme")
		ctx := t.Context()
		bulk := func(start, end int, org string) {
			t.Helper()
			if err := db.InTx(ctx, func(tx *store.Tx) error {
				for i := start; i <= end; i++ {
					id, device := fmt.Sprintf("%03d", i), fmt.Sprintf("2%08d", i)
					if _, err := tx.Exec(ctx, `INSERT INTO peers (id, hostname) VALUES (?, ?)`, device, id); err != nil {
						return err
					}
					if _, err := tx.Exec(ctx, `INSERT INTO org_devices (device_id, org_id) VALUES (?, ?)`, device, org); err != nil {
						return err
					}
					a := &AgentRow{ConnectionID: c.ID, AgentID: id, RegisteredMS: 1_796_000_000_000, OrgID: org, DeviceID: device, Name: id}
					if err := insertAgent(ctx, tx, a); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		bulk(2, 251, "acme")
		bulk(998, 998, "globex")
		w.mu.Lock()
		w.handle = func(rw http.ResponseWriter, r *http.Request, payload []byte) bool {
			if r.Method+" "+r.URL.Path != vulnerabilitySearch {
				return false
			}
			var req struct {
				Query struct {
					Bool struct {
						Filter []struct {
							Terms map[string][]string `json:"terms"`
							Term  map[string]string   `json:"term"`
						} `json:"filter"`
					} `json:"bool"`
				} `json:"query"`
			}
			if err := json.Unmarshal(payload, &req); err != nil {
				t.Errorf("query: %v", err)
				rw.WriteHeader(400)
				return true
			}
			var ids []string
			var manager string
			for _, f := range req.Query.Bool.Filter {
				ids = append(ids, f.Terms["agent.id"]...)
				if n := f.Term[stateManagerField]; n != "" {
					manager = n
				}
			}
			if manager != "wazuh.manager" {
				t.Errorf("aggregate reads manager %q", manager)
			}
			if len(ids) == 0 || len(ids) > 250 {
				t.Errorf("unbounded query has %d agents", len(ids))
			}
			template := load(t, "state_vulnerabilities")
			var page map[string]any
			_ = json.Unmarshal([]byte(strings.ReplaceAll(string(template.Body), "CVE-2099-0001", "GHSA-1234")), &page)
			group := page["aggregations"].(map[string]any)["agents"].(map[string]any)
			buckets := map[string]any{}
			for _, id := range ids {
				if id == "998" || id == "000" {
					t.Errorf("queried agent outside the organization's linked inventory: %s", id)
				}
				if id == "001" {
					buckets[id] = group["buckets"].(map[string]any)["001"]
					continue
				}
				buckets[id] = map[string]any{"doc_count": 0, "detected": map[string]any{"value": nil},
					"severity": map[string]any{"buckets": map[string]any{"critical": docCountZero(), "high": docCountZero(), "medium": docCountZero(), "low": docCountZero()}},
					"worst":    map[string]any{"hits": map[string]any{"hits": []any{}}}}
			}
			group["buckets"] = buckets
			_ = json.NewEncoder(rw).Encode(page)
			return true
		}
		w.mu.Unlock()
		got, err := fl.s.syncVulnerabilityState(ctx, c, 2)
		if err != nil || got == nil || got.Requests != 2 || got.Agents != 251 {
			t.Fatalf("sync: %+v %v", got, err)
		}
		if v := fl.vulnerabilityState(c); v == nil || v.Critical != 1 || v.Worst == nil || v.Worst.ID != "GHSA-1234" || v.Detected != 1796599920000 {
			t.Fatalf("summary: %+v", v)
		}
	})
}

func docCountZero() map[string]any { return map[string]any{"doc_count": 0} }

func TestStatePartialReadKeepsTheLastCompleteObservation(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		c, _, w := fl.linkedStateFixture(ScopeServer, "")
		ctx := t.Context()
		if _, err := fl.s.syncVulnerabilityState(ctx, c, 1); err != nil {
			t.Fatal(err)
		}
		fl.now = fl.now.Add(stateEvery + time.Second)
		w.mu.Lock()
		w.handle = func(rw http.ResponseWriter, r *http.Request, _ []byte) bool {
			if r.Method+" "+r.URL.Path != vulnerabilitySearch {
				return false
			}
			body := load(t, "state_vulnerabilities").Body
			bad := strings.NewReplacer(`"failed": 0`, `"failed": 1`, `"Critical"`, `"High"`)
			_, _ = rw.Write([]byte(bad.Replace(string(body))))
			return true
		}
		w.mu.Unlock()
		got, err := fl.s.syncVulnerabilityState(ctx, c, 1)
		if err == nil || got.Complete || got.Agents != 0 || got.PageSize >= stateBatchSize {
			t.Fatalf("partial page: %+v %v", got, err)
		}
		if v := fl.vulnerabilityState(c); v == nil || v.Critical != 1 || v.Worst.Severity != "critical" {
			t.Fatalf("partial result overwrote old state: %+v", v)
		}
		status, err := fl.s.StateSyncs(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		failure := status[SyncVulnerabilities]
		if failure.PageAgentCount != stateBatchSize/2 || failure.LastError == "" || failure.LastErrorAt == 0 ||
			failure.LastCompleteRound == 0 || failure.StateAgentCount != 1 || failure.WaitingAgentCount != 0 || failure.State != "available" {
			t.Fatalf("status after a failed refresh: %+v", failure)
		}
		w.mu.Lock()
		w.handle = nil
		w.mu.Unlock()
		fl.now = fl.now.Add(stateEvery + time.Second)
		if _, err := fl.s.syncVulnerabilityState(ctx, c, 1); err != nil {
			t.Fatal(err)
		}
		status, err = fl.s.StateSyncs(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		recovered := status[SyncVulnerabilities]
		if recovered.PageAgentCount != 0 || recovered.LastCompleteRound <= failure.LastCompleteRound ||
			recovered.LastError != failure.LastError || recovered.LastErrorAt != failure.LastErrorAt {
			t.Fatalf("status after recovery: %+v", recovered)
		}

	})
}

type stateReadHook struct {
	Client
	beforeReturn func()
}

func (c stateReadHook) VulnerabilitySummary(ctx context.Context, manager string, agents []stateAgent) (map[string]VulnerabilityState, error) {
	out, err := c.Client.VulnerabilitySummary(ctx, manager, agents)
	c.beforeReturn()
	return out, err
}

func TestStateWritesAreFencedByRegistrationScopeAndFeed(t *testing.T) {
	for _, change := range []string{"reregistered", "moved", "repointed", "manager_changed", "disabled", "claim_expired"} {
		t.Run(change, func(t *testing.T) {
			eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
				fl := newFleet(t, db)
				c, f, w := fl.linkedStateFixture(ScopeOrganization, "acme")
				if change == "reregistered" || change == "repointed" || change == "manager_changed" || change == "disabled" {
					if got, err := fl.s.syncVulnerabilityState(t.Context(), c, 1); err != nil || got.Agents != 1 {
						t.Fatalf("seed the old observation: %+v %v", got, err)
					}
					fl.now = fl.now.Add(stateEvery + time.Second)
				}
				fl.s.clientFor = func(*Connection) (Client, error) {
					return stateReadHook{f, func() {
						switch change {
						case "reregistered":
							replacement := active("001", "pc", "")
							replacement.DateAdd = "2026-12-07T01:00:00Z"
							f.set(replacement)
							fl.s.clientFor = func(*Connection) (Client, error) { return f, nil }
							fl.sync(c)
						case "moved":
							fl.exec(`UPDATE org_devices SET org_id = 'globex' WHERE device_id = '100000001'`)
						case "repointed":
							if _, _, err := fl.s.Update(t.Context(), c.ID, Input{IndexerURL: new(w.srv.URL + "/new"),
								IndexerUser: new("neodesk"), IndexerPassword: new("new-Passw0rd.")}); err != nil {
								t.Fatal(err)
							}
						case "manager_changed":
							ctx := t.Context()
							if err := db.InTx(ctx, func(tx *store.Tx) error {
								if err := lockConnection(c.ID)(ctx, tx); err != nil {
									return err
								}
								current, err := loadConnection(ctx, tx, c.ID)
								if err != nil {
									return err
								}
								return fl.s.changeStateManager(ctx, tx, current, "different.manager", "")
							}); err != nil {
								t.Fatal(err)
							}
						case "disabled":
							in := Input{}
							_ = json.Unmarshal([]byte(`{"sync":{"vulnerabilities":false}}`), &in)
							if _, _, err := fl.s.Update(t.Context(), c.ID, in); err != nil {
								t.Fatal(err)
							}
						case "claim_expired":
							fl.exec(`UPDATE wazuh_syncs SET claim_until_ms = 1 WHERE connection_id = ? AND kind = ?`, c.ID, SyncVulnerabilities)
						}
					}}, nil
				}
				result, err := fl.s.syncVulnerabilityState(t.Context(), c, 1)
				superseded := change == "repointed" || change == "manager_changed" || change == "disabled" || change == "claim_expired"
				if result == nil || result.Agents != 0 || (superseded && !errors.Is(err, errSuperseded)) {
					t.Fatalf("%s read: %+v %v", change, result, err)
				}
				var n int
				if err := db.QueryRow(t.Context(), `SELECT COUNT(*) FROM wazuh_device_state WHERE connection_id = ?`, c.ID).Scan(&n); err != nil || n != 0 {
					t.Fatalf("late write left %d rows: %v", n, err)
				}
			})
		})
	}
}

func TestStateIndexerWaitsForManagerIdentity(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		c, _, w := fl.linkedStateFixture(ScopeServer, "")
		ctx := t.Context()
		fl.exec(`UPDATE wazuh_connections SET state_manager = '' WHERE id = ?`, c.ID)
		c, err := fl.s.Connection(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		state, err := fl.s.StateSyncs(ctx, c)
		if err != nil || state[SyncVulnerabilities].State != "manager_unknown" || state[SyncInventory].State != "manager_unknown" {
			t.Fatalf("connection without known manager: %+v %v", state, err)
		}
		if _, err := fl.s.syncVulnerabilityState(ctx, c, 1); err != nil {
			t.Fatal(err)
		}
		if _, err := fl.s.syncInventoryState(ctx, c, 1); err != nil {
			t.Fatal(err)
		}
		if w.count(vulnerabilitySearch) != 0 || w.count("POST /_msearch") != 0 {
			t.Fatal("unknown manager issued an indexer request")
		}
	})
}

func TestStateRoundReportsCoverageAcrossSCABatches(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		c, f, _ := fl.linkedStateFixture(ScopeServer, "")
		w := newFake(t)
		w.routes["GET /sca/001"] = "state_sca"
		w.routes["GET /sca/002"] = "state_sca"
		w.routes["GET /sca/003"] = "state_sca"
		f.Client = clientOf(t, fl.s, connect(t, fl.s, w))
		ctx := t.Context()
		link := func(id, dev string) {
			t.Helper()
			fl.device(dev, "next", "", "")
			if _, err := fl.s.Link(ctx, c.ID, id, dev, "test"); err != nil {
				t.Fatal(err)
			}
		}
		batch := func() StateSyncView {
			t.Helper()
			if got, err := fl.s.syncSCAState(ctx, c, 1); err != nil || got.Agents != 1 {
				t.Fatalf("SCA batch: %+v %v", got, err)
			}
			status, err := fl.s.StateSyncs(ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			return status[SyncSCA]
		}
		f.set(active("001", "pc", ""), active("002", "other", ""), active("003", "third", ""))
		fl.sync(c)
		link("002", "100000002")
		first := batch()
		if first.StateAgentCount != 1 || first.WaitingAgentCount != 1 || first.LastCompleteRound != 0 {
			t.Fatalf("first SCA batch: %+v", first)
		}
		fl.now = fl.now.Add(time.Minute)
		link("003", "100000003")
		second := batch()
		if second.StateAgentCount != 2 || second.WaitingAgentCount != 1 || second.LastCompleteRound == 0 || second.LastRunAgents != 1 {
			t.Fatalf("completed the starting cohort: %+v", second)
		}
	})
}

func TestStateSCADailyScheduleAndWorstPolicy(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		c, f, _ := fl.linkedStateFixture(ScopeServer, "")
		w := newFake(t)
		w.routes["GET /sca/001"] = "state_sca"
		// Use a real endpoint client for this API read and fake only the
		// inventory sync that linked the agent.
		apiConn := connect(t, fl.s, w)
		f.Client = clientOf(t, fl.s, apiConn)
		ctx := t.Context()
		for _, advance := range []time.Duration{0, time.Minute, 24*time.Hour - time.Minute} {
			fl.now = fl.now.Add(advance)
			if _, err := fl.s.syncSCAState(ctx, c, 1); err != nil {
				t.Fatal(err)
			}
		}
		agents, err := fl.s.DeviceAgents(ctx, "100000001")
		if err != nil || len(agents) != 1 || agents[0].State.SCA == nil || agents[0].State.SCA.Score == nil || *agents[0].State.SCA.Score != 42.5 {
			t.Fatalf("SCA state: %+v %v", agents, err)
		}
		if n := w.count("GET /sca/001"); n != 2 {
			t.Fatalf("%d SCA requests across two days, want 2", n)
		}
		for _, budget := range []int{1, 10, 30} {
			var slots int
			for i := 0; i < 6*1440; i++ {
				n := stateIntervalSlots(fl.now.Add(time.Duration(i)*10*time.Second), budget, 15, 10*time.Second)
				if n > 1 {
					t.Fatalf("budget %d bunched %d SCA reads", budget, n)
				}
				slots += n
			}
			if want := budget * 1440 * 15 / 100; slots != want {
				t.Errorf("budget %d gives %d daily slots, want %d", budget, slots, want)
			}
		}
	})
}

type stateSCATemporaryError struct {
	Client
	failure error
}

func (cl *stateSCATemporaryError) SCASummary(ctx context.Context, a stateAgent) (SCAState, error) {
	if cl.failure != nil {
		return SCAState{}, cl.failure
	}
	return cl.Client.SCASummary(ctx, a)
}

func TestStateSCARetriesTemporaryFailures(t *testing.T) {
	for _, kind := range []string{KindRateLimited, KindUnreachable} {
		t.Run(kind, func(t *testing.T) {
			eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
				fl := newFleet(t, db)
				w := newFake(t)
				w.routes["GET /sca/001"] = "state_sca"
				c, f, _ := fl.linkedStateFixture(ScopeServer, "")
				ctx := t.Context()
				apiConn := connect(t, fl.s, w)
				api := &stateSCATemporaryError{Client: clientOf(t, fl.s, apiConn), failure: &RequestError{
					Target: TargetAPI, Kind: kind, Message: "temporary SCA failure",
				}}
				f.Client = api
				fl.now = fl.now.Add(time.Minute)
				if _, err := fl.s.syncSCAState(ctx, c, 1); !errors.Is(err, api.failure) {
					t.Fatalf("SCA failure: %v", err)
				}
				api.failure = nil
				fl.now = fl.now.Add(59 * time.Minute)
				if got, err := fl.s.syncSCAState(ctx, c, 1); err != nil || got.Agents != 0 {
					t.Fatalf("retried before an hour: %+v %v", got, err)
				}
				fl.now = fl.now.Add(time.Minute)
				if got, err := fl.s.syncSCAState(ctx, c, 1); err != nil || got.Agents != 1 {
					t.Fatalf("did not retry after an hour: %+v %v", got, err)
				}
			})
		})
	}
}

func TestStateSCAScoresFirst64Policies(t *testing.T) {
	s := testService(t, nil)
	w := newFake(t)
	w.handle = func(rw http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.URL.Path != "/sca/001" {
			return false
		}
		if got := r.URL.Query().Get("limit"); got != "64" {
			t.Errorf("policy limit = %q", got)
		}
		items := make([]map[string]any, 0, 64)
		for i := 0; i < 64; i++ {
			items = append(items, map[string]any{
				"policy_id": fmt.Sprintf("policy-%d", i), "name": "Recorded policy", "end_scan": "2026-12-06T23:32:00Z",
				"score": 99 - i, "pass": 1, "fail": 2, "invalid": 0,
			})
		}
		_ = json.NewEncoder(rw).Encode(map[string]any{"error": 0, "data": map[string]any{
			"total_affected_items": 65, "total_failed_items": 0, "affected_items": items,
		}})
		return true
	}
	cl := clientOf(t, s, connect(t, s, w))
	sca, err := cl.SCASummary(t.Context(), stateAgent{ID: "001", RegisteredMS: 1_796_000_000_000})
	if err != nil || !sca.PoliciesTruncated || len(sca.Policies) != 64 || sca.Score == nil || *sca.Score != 36 ||
		sca.Policies[0].ID != "policy-0" || sca.Policies[63].ID != "policy-63" {
		t.Fatalf("truncated SCA answer: %d policies, score %v, truncated %v, err %v", len(sca.Policies), sca.Score, sca.PoliciesTruncated, err)
	}
}

func TestStateCacheAndHostileValues(t *testing.T) {
	var cache stateListCache
	now := time.Now()
	key := stateCacheKey{connection: "test", generation: 1}
	for i := 0; i <= stateCachePages; i++ {
		k := key
		k.query.Offset = i
		cache.put(k, StateList{Items: []byte("[]")}, now)
	}
	if len(cache.items) != stateCachePages {
		t.Fatalf("cache grew to %d pages", len(cache.items))
	}
	if _, ok := cache.get(key, now); ok {
		t.Fatal("oldest entry was not evicted")
	}
	cache.put(key, StateList{Items: []byte("[]")}, now)
	if _, ok := cache.get(key, now.Add(stateCacheTTL)); ok {
		t.Fatal("entry served after its TTL")
	}
	cache.put(key, StateList{Items: []byte("[]")}, now)
	cache.invalidate(key.connection)
	if len(cache.items) != 0 {
		t.Fatal("cache retained the re-pointed feed")
	}
	for i := 0; i < 10; i++ {
		k := key
		k.query.Offset = i
		cache.put(k, StateList{Items: make([]byte, 1<<20)}, now)
	}
	if cache.bytes != stateCacheBytes || len(cache.items) != 8 {
		t.Fatalf("cache consumed %d bytes in %d pages", cache.bytes, len(cache.items))
	}
	if text := stateText("a\x00\u202eb"+strings.Repeat("ü", 10), 5); text != "abü" {
		t.Fatalf("hostile text retained or split: %q", text)
	}
	for _, ref := range []string{"http://example.org", "javascript:alert(1)", "https://user@example.org", "https://example.org/\u202e"} {
		if httpsReference(ref) != "" {
			t.Errorf("unsafe reference accepted: %q", ref)
		}
	}
	if got, valid := stateNumber([]byte(`"NaN"`), 100); valid || got != 0 {
		t.Fatal("non-finite score was accepted")
	}
	if normalizedMAC("52-54-00-AA-01-02") != "52:54:00:aa:01:02" || normalizedMAC("ff:ff:ff:ff:ff:ff") != "" {
		t.Fatal("MAC normalization")
	}
	cl := &v4{}
	if cl.DeviceStateAvailable(V(4, 10, 5), SyncInventory) || !cl.DeviceStateAvailable(V(4, 13, 0), SyncInventory) ||
		cl.DeviceStateAvailable(V(4, 7, 0), SyncVulnerabilities) || !cl.DeviceStateAvailable(V(4, 10, 5), SyncSCA) {
		t.Fatal("version gates")
	}
}

func TestStateKeptFieldsTakeUpTogetherAndClearWithTheirSync(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, df := fieldFleet(t, db)
		c, _, _ := fl.linkedStateFixture(ScopeServer, "")
		ctx := t.Context()
		if _, err := df.Create(ctx, devicefields.Input{Key: new(FieldSCAScore), Label: new("Test"), Type: new(devicefields.TypeText)}); err != nil {
			t.Fatal(err)
		}
		if _, err := fl.s.EditKeptFields(ctx, c.ID, []string{FieldCriticalVulnerabilities, FieldSCAScore}, nil, nil); !errors.Is(err, ErrFieldsTaken) {
			t.Fatalf("incompatible second field: %v", err)
		}
		if fields, err := df.KeptFields(ctx, keeperOf(c.ID)); err != nil || len(fields) != 0 {
			t.Fatalf("take-up was partial: %v %v", fields, err)
		}
		if _, err := fl.s.syncVulnerabilityState(ctx, c, 1); err != nil {
			t.Fatal(err)
		}
		if _, err := fl.s.EditKeptFields(ctx, c.ID, []string{FieldHighVulnerabilities, FieldCriticalVulnerabilities}, nil, nil); err != nil {
			t.Fatal(err)
		}
		var n int
		if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM device_field_values WHERE device_id = '100000001' AND value_num IN (0, 1)`).Scan(&n); err != nil || n != 2 {
			t.Fatalf("expected two numeric counts, have %d: %v", n, err)
		}
		var off Input
		_ = json.Unmarshal([]byte(`{"sync":{"vulnerabilities":false}}`), &off)
		if _, _, err := fl.s.Update(ctx, c.ID, off); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM device_field_values WHERE device_id = '100000001'`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("switch-off left %d kept values: %v", n, err)
		}
	})
}

func TestInventoryMACOnlyBoostsExistingSuggestions(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		fl.device("one", "pc", "", "")
		fl.device("two", "other", "", "")
		fl.exec(`INSERT INTO device_inventory (device_id, hardware) VALUES (?, ?), (?, ?)`,
			"one", `{"network_interfaces":[{"mac":"00-16-3E-00-01-02"},{"mac":"02:42:00:00:01:02"},{"mac":"00:05:9a:3c:7a:00"},{"mac":"00:50:56:c0:00:08"}]}`,
			"two", `{"network_interfaces":[{"mac":"0005.9A3C.7A00"}]}`)
		d := device{ID: "one"}
		a := &AgentRow{AgentID: "001", Name: "pc"}
		other := &AgentRow{AgentID: "002", DeviceID: "two", InventoryMACs: []string{"00-50-56-C0-00-08"}}
		devices := map[string]device{d.ID: d}
		for _, data := range []struct {
			name, mac        string
			candidate, match bool
		}{
			{"MAC alone", "00:16:3e:00:01:02", false, false},
			{"unique MAC", "0016.3e00.0102", true, true},
			{"local Docker bridge", "02:42:00:00:01:02", true, false},
			{"shared device VPN adapter", "00:05:9a:3c:7a:00", true, false},
			{"shared agent adapter", "00:50:56:c0:00:08", true, false},
		} {
			t.Run(data.name, func(t *testing.T) {
				a.InventoryMACs = []string{data.mac}
				var hosts map[string][]device
				if data.candidate {
					hosts = map[string][]device{"pc": {d}}
				}
				matches := fl.s.candidateMACMatches(t.Context(), []*AgentRow{a, other}, func(a *AgentRow) []candidate {
					return candidatesFor(a, devices, hosts, nil, nil, nil)
				})
				if got := matches[suggestionKey{"001", "one"}]; got != data.match {
					t.Fatalf("MAC match = %v, want %v", got, data.match)
				}
			})
		}
	})
}

func TestStateListCachesCurrentFeedAndInvalidatesOnRepoint(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl := newFleet(t, db)
		c, f, first := fl.linkedStateFixture(ScopeServer, "")
		recordPage := func(w *fake, cve string) {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.handle = func(rw http.ResponseWriter, r *http.Request, _ []byte) bool {
				if r.Method+" "+r.URL.Path != vulnerabilitySearch {
					return false
				}
				_, _ = fmt.Fprintf(rw, `{"timed_out":false,"_shards":{"total":1,"successful":1,"failed":0},
					"hits":{"total":{"value":1,"relation":"eq"},"hits":[{"_source":{"agent":{"id":"001"},
					"vulnerability":{"id":%q,"severity":"High","detected_at":"2026-12-06T23:32:00Z",
					"score":{"base":"8.1"},"description":"Hello\u0000there","reference":"javascript:bad(), https://example.org/one, http://example.org/two, https://example.org/three"}}}]}}`, cve)
				return true
			}
		}
		recordPage(first, "GHSA-1234")
		ctx := t.Context()
		q := StateListQuery{Kind: ListVulnerabilities, Limit: 1, Severity: "high"}
		read := func() StateList {
			t.Helper()
			page, err := fl.s.DeviceStateList(ctx, "100000001", c.ID, q)
			if err != nil || page.State != "available" {
				t.Fatalf("list: %+v %v", page, err)
			}
			return page
		}
		firstPage, cached := read(), read()
		var items []VulnerabilityItem
		if err := json.Unmarshal(cached.Items, &items); err != nil || len(items) != 1 ||
			items[0].ID != "GHSA-1234" || items[0].Description != "Hellothere" || items[0].Reference != "https://example.org/one" || len(items[0].References) != 2 || items[0].References[1] != "https://example.org/three" || items[0].Score != 8.1 {
			t.Fatalf("unclean item: %s (%v)", cached.Items, err)
		}
		if string(firstPage.Items) != string(cached.Items) || first.count(vulnerabilitySearch) != 1 {
			t.Fatal("second request did not use the cache")
		}
		second := newFake(t)
		recordPage(second, "CVE-2099-0002")
		c = fl.stateConnection(c, f, second)
		if page := read(); !strings.Contains(string(page.Items), "CVE-2099-0002") || second.count(vulnerabilitySearch) != 1 {
			t.Fatalf("re-pointed feed didn't read current data: %+v", page)
		}
	})
}

func TestStateAggregationBoundsBeforeDecoding(t *testing.T) {
	s := testService(t, nil)
	w := newFake(t)
	w.handle = func(rw http.ResponseWriter, r *http.Request, _ []byte) bool {
		if r.Method+" "+r.URL.Path != vulnerabilitySearch {
			return false
		}
		_, _ = rw.Write([]byte(strings.Repeat("x", (2<<20)+1)))
		return true
	}
	cl := clientOf(t, s, connect(t, s, w))
	agents := make([]stateAgent, stateBatchSize+1)
	for i := range agents {
		agents[i] = stateAgent{ID: fmt.Sprintf("%03d", i+1), RegisteredMS: 1_796_000_000_000}
	}
	if _, err := cl.VulnerabilitySummary(t.Context(), "wazuh.manager", agents); err == nil || w.count(vulnerabilitySearch) != 0 {
		t.Fatal("sent a query larger than one agent batch")
	}
	if _, err := cl.VulnerabilitySummary(t.Context(), "wazuh.manager", agents[:1]); err == nil {
		t.Fatal("oversized answer was accepted")
	} else {
		var req *RequestError
		if !errors.As(err, &req) || req.Kind != KindTooLarge {
			t.Fatalf("oversized answer was decoded: %v", err)
		}
	}
}

func TestStateReadsSCAForTheManagerAgent(t *testing.T) {
	s := testService(t, nil)
	w := newFake(t)
	w.routes["GET /sca/000"] = "state_sca"
	cl := clientOf(t, s, connect(t, s, w))
	value, err := cl.SCASummary(t.Context(), stateAgent{ID: "000", RegisteredMS: 1_796_000_000_000})
	if err != nil || value.Score == nil || *value.Score != 42.5 {
		t.Fatalf("configuration checks of the manager's agent: %+v %v", value, err)
	}
}
