package wazuh

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// livePolicy is the policy the wazuh CI job's live policy step places
// (routes/wazuh live_rollout_test.go); with another minimum version, an
// earlier text of it. testdata/v4/state_sca_policy_<version>.json are
// Wazuh's /sca answers with it: a throwaway manager of each version
// (.github/test-wazuh/up.sh) with the policy and the live step's
// stand-in files of NeoDesk Headless, listing its own scan (agent 000).
func livePolicy(t *testing.T, minVersion string) *ClientPolicy {
	t.Helper()
	servers := ClientServers{IDServer: "desk.example.com", Relay: "relay.example.com:21117", Key: "OeVuKk5nlHiXp+APNn0Y3pC1Iwpwn44JGqrQCsWqmBw="}
	p, err := GeneratePolicy(servers, minVersion, PolicyTarget{OS: "linux", Product: ProductHeadless, Format: "deb"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// recordedListings are Wazuh's own answers of /sca/{agent} with the live
// step's policy, one per version the CI job runs.
var recordedListings = []string{"state_sca_policy_4.14.11", "state_sca_policy_4.10.5"}

// placedListing is the recorded listing as Wazuh lists today's text of the
// live policy: the recordings were made with an earlier text, so NeoDesk's
// row gets the file hash of `placed`; everything else stays as recorded.
func placedListing(t *testing.T, name string, placed *ClientPolicy) recorded {
	t.Helper()
	rec := load(t, name)
	var body map[string]any
	if err := json.Unmarshal(rec.Body, &body); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, raw := range body["data"].(map[string]any)["affected_items"].([]any) {
		if p := raw.(map[string]any); p["policy_id"] == SCAPolicyID {
			p["hash_file"] = placed.SHA256
			found = true
		}
	}
	if !found {
		t.Fatalf("%s lists no %s", name, SCAPolicyID)
	}
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	rec.Body = b
	return rec
}

// reportPlaced stores the device's report of the agent, naming the
// policy file NeoDesk placed ("" none).
func (fl *fleet) reportPlaced(deviceID, agentID, policy string) {
	fl.t.Helper()
	raw, _ := json.Marshal(map[string]any{"v": 1, "supported": true, "readable": true, "installed": true, "managed": true,
		"agent_id": agentID, "state": "connected", "policy": policy})
	fl.exec(`DELETE FROM device_telemetry_snapshots WHERE device_id = ? AND kind = 'wazuh_agent'`, deviceID)
	received := fl.db.Pick(fl.now.UTC().Format("2006-01-02 15:04:05"), fl.now.UTC().Format(time.RFC3339))
	fl.exec(`INSERT INTO device_telemetry_snapshots (device_id, kind, sample_id, status, payload, collected_at, received_at)
		VALUES (?, 'wazuh_agent', 's', 'ok', `+fl.db.Pick("?", "CAST(? AS JSONB)")+`, ?, ?)`, deviceID, string(raw), received, received)
}

// storedSCAScore is the score the last read stored for the agent, which
// the kept device field takes.
func (fl *fleet) storedSCAScore(c *Connection, agentID string) *float64 {
	fl.t.Helper()
	var raw string
	if err := fl.db.QueryRow(fl.t.Context(), `SELECT payload FROM wazuh_device_state WHERE connection_id = ? AND agent_id = ? AND kind = ?`,
		c.ID, agentID, SyncSCA).Scan(&raw); err != nil {
		fl.t.Fatal(err)
	}
	var st SCAState
	if err := json.Unmarshal([]byte(raw), &st); err != nil {
		fl.t.Fatal(err)
	}
	return st.Score
}

func scoreText(s *float64) string {
	if s == nil {
		return "none"
	}
	b, _ := json.Marshal(*s)
	return string(b)
}

// For a device whose report names the policy NeoDesk placed, the device's
// configuration checks say where its results stand in Wazuh, told apart
// by the file hash Wazuh lists (W101): the placed file's (current),
// another (earlier: the score leaves them out, in the view and in what
// the read stores for the kept field), or no NeoDesk policy (not_listed).
// Without the file's hash, or a listing without hash_file, nothing is
// claimed and the score counts what Wazuh lists. Against the listings of
// both Wazuh versions as recorded.
func TestThePlacedPolicysResultsAreToldApartByTheFileHash(t *testing.T) {
	placed, earlier := livePolicy(t, "1.6.0"), livePolicy(t, "1.6.1")
	for _, listing := range recordedListings {
		t.Run(listing, func(t *testing.T) {
			eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
				fl, c, w := scaFixture(t, db)
				ctx := t.Context()
				fl.s.notePolicyFile(ctx, placed)
				fl.s.notePolicyFile(ctx, earlier)
				rec := placedListing(t, listing, placed)
				// The recorded listing with every check of NeoDesk's policy
				// failed, as an earlier text's results may be: its score is
				// the lowest, so the score shows whether it counts
				var body map[string]any
				if err := json.Unmarshal(rec.Body, &body); err != nil {
					t.Fatal(err)
				}
				var others *float64
				for _, raw := range body["data"].(map[string]any)["affected_items"].([]any) {
					p := raw.(map[string]any)
					if p["policy_id"] == SCAPolicyID {
						p["fail"], p["pass"], p["score"] = p["total_checks"], 0, 0
						continue
					}
					// The lowest score of the policies other than NeoDesk's
					score, _ := strconv.ParseFloat(fmt.Sprint(p["score"]), 64)
					if others == nil || score < *others {
						others = &score
					}
				}
				failing, _ := json.Marshal(body)
				zero := 0.0
				lowest := &zero
				serve := func(b []byte) {
					w.handle = func(rw http.ResponseWriter, r *http.Request, _ []byte) bool {
						if r.URL.Path != "/sca/001" {
							return false
						}
						w.reply(rw, recorded{Status: rec.Status, Body: b})
						return true
					}
				}
				read := func() DeviceState {
					t.Helper()
					// Each read in a ten-second slot of its own
					fl.now = fl.now.Add(10 * time.Second)
					fl.exec(`UPDATE wazuh_agents SET sca_attempt_ms = 0, sca_due_ms = 0, sca_retry_ms = 0 WHERE connection_id = ?`, c.ID)
					if res, err := fl.s.syncSCAState(ctx, c, 1); err != nil || res == nil || res.Error != "" {
						t.Fatalf("read: %+v %v", res, err)
					}
					return fl.scaOf()
				}
				for _, step := range []struct {
					name, report         string
					body                 []byte
					file, results, score string
				}{
					{"placed file listed", placed.Name, failing, placed.Name, PolicyResultsCurrent, scoreText(lowest)},
					{"earlier file listed", earlier.Name, failing, earlier.Name, PolicyResultsEarlier, scoreText(others)},
					{"none listed", placed.Name, load(t, "state_sca").Body, placed.Name, PolicyResultsNotListed, "42.5"},
					{"listing without hashes", earlier.Name, bytes.ReplaceAll(failing, []byte(`"hash_file"`), []byte(`"other_hash"`)), earlier.Name, "", scoreText(lowest)},
					{"a file NeoDesk didn't make", "neodesk-client-00000000.yml", failing, "neodesk-client-00000000.yml", "", scoreText(lowest)},
					{"no policy reported", "", failing, "", "", scoreText(lowest)},
				} {
					fl.reportPlaced("100000001", "001", step.report)
					serve(step.body)
					st := read()
					if st.SCAPolicyFile != step.file || st.SCAPolicyResults != step.results {
						t.Errorf("%s: file %q results %q, want %q %q", step.name, st.SCAPolicyFile, st.SCAPolicyResults, step.file, step.results)
					}
					if st.SCA == nil || scoreText(st.SCA.Score) != step.score {
						t.Errorf("%s: the view's score %s, want %s", step.name, scoreText(st.SCA.Score), step.score)
					}
					if got := fl.storedSCAScore(c, "001"); scoreText(got) != step.score {
						t.Errorf("%s: the stored score %s, want %s", step.name, scoreText(got), step.score)
					}
				}
				// The view follows the device's report without a new read:
				// the report names the earlier file now
				serve(failing)
				fl.reportPlaced("100000001", "001", placed.Name)
				read()
				fl.reportPlaced("100000001", "001", earlier.Name)
				if st := fl.scaOf(); st.SCAPolicyResults != PolicyResultsEarlier || scoreText(st.SCA.Score) != scoreText(others) {
					t.Errorf("after the report changed: %q, score %s", st.SCAPolicyResults, scoreText(st.SCA.Score))
				}
			})
		})
	}
}

// While Wazuh lists an earlier text of the placed policy, or none, the
// agent's checks are read again within the hour, doubling up to a day,
// like an agent without a scan: Wazuh lists the results after any of the
// agent's next scans. With the placed file listed the read is daily.
func TestPolicyResultsNotListedYetAreReadAgainSooner(t *testing.T) {
	placed, earlier := livePolicy(t, "1.6.0"), livePolicy(t, "1.6.1")
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, w := scaFixture(t, db)
		w.answers = map[string]recorded{recordedListings[0]: placedListing(t, recordedListings[0], placed)}
		ctx := t.Context()
		fl.s.notePolicyFile(ctx, placed)
		fl.s.notePolicyFile(ctx, earlier)
		due := func() time.Duration {
			var ms int64
			if err := db.QueryRow(ctx, `SELECT sca_due_ms FROM wazuh_agents WHERE connection_id = ? AND agent_id = '001'`, c.ID).Scan(&ms); err != nil {
				t.Fatal(err)
			}
			return time.Duration(ms-fl.now.UnixMilli()) * time.Millisecond
		}
		readNow := func() {
			t.Helper()
			fl.now = fl.now.Add(10 * time.Second)
			fl.exec(`UPDATE wazuh_agents SET sca_attempt_ms = 0, sca_due_ms = 0 WHERE connection_id = ?`, c.ID)
			if _, err := fl.s.syncSCAState(ctx, c, 1); err != nil {
				t.Fatal(err)
			}
		}
		w.routes["GET /sca/001"] = recordedListings[0]
		fl.reportPlaced("100000001", "001", earlier.Name)
		readNow()
		if got := due(); got != time.Hour {
			t.Errorf("an earlier text listed: next read in %v, want an hour", got)
		}
		w.routes["GET /sca/001"] = "state_sca"
		readNow()
		if got := due(); got != 2*time.Hour {
			t.Errorf("none listed after that: next read in %v, want two hours", got)
		}
		w.routes["GET /sca/001"] = recordedListings[0]
		fl.reportPlaced("100000001", "001", placed.Name)
		readNow()
		if got := due(); got != scaEvery {
			t.Errorf("the placed file listed: next read in %v, want %v", got, scaEvery)
		}
	})
}

// The score leaves out an earlier text's results of NeoDesk's policy: with
// nothing else listed there is none.
func TestTheScoreLeavesOutOnlyAnEarlierTextsResults(t *testing.T) {
	only := &SCAState{Policies: []SCAPolicy{{ID: SCAPolicyID, Score: 25}}}
	scoreCurrent(only, PolicyResultsEarlier)
	if only.Score != nil {
		t.Errorf("only an earlier text listed: score %s", scoreText(only.Score))
	}
}

// Neither an earlier text's results nor none in Wazuh is a failure for
// the rollout: a device whose report names the policy it should have gets
// no job, whatever Wazuh lists for it (W101).
func TestTheRolloutLeavesAPlacedPolicyWazuhDoesntListYet(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		b := newRolloutBench(t, db, 2)
		b.s.o.ClientServers = func(context.Context) ClientServers { return testServers }
		b.ro.products = map[string]string{dev(1): ProductHeadless, dev(2): ProductHeadless}
		b.exec(`UPDATE wazuh_connections SET sca_policy = 1 WHERE id = ?`, b.c.ID)
		want, _ := GeneratePolicy(testServers, "", PolicyTarget{OS: "linux", Product: ProductHeadless, Format: "deb"})
		b.on(RolloutInput{})
		b.run()
		for i := 1; i <= 2; i++ {
			b.succeed(dev(i))
		}
		b.connectAll()
		b.next()
		// What NeoDesk last read from Wazuh: an earlier text's results for
		// the first device, no NeoDesk policy for the second
		listings := map[string]SCAState{
			dev(1): {Policies: []SCAPolicy{{ID: SCAPolicyID, Score: 0, Fail: 4, FileHash: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}}},
			dev(2): {Policies: []SCAPolicy{{ID: "cis_ubuntu24-04", Score: 61}}},
		}
		for i := 1; i <= 2; i++ {
			b.reportPolicy(dev(i), &want.Name)
			j := b.job(dev(i))
			raw, _ := json.Marshal(listings[dev(i)])
			b.exec(`INSERT INTO wazuh_device_state (connection_id, agent_id, kind, row_key, device_id, device_key, inventory_gen, attempt_ms, observed_ms, payload)
				SELECT connection_id, agent_id, ?, row_key, device_id, '', 0, ?, ?, ? FROM wazuh_agents WHERE connection_id = ? AND agent_id = ?`,
				SyncSCA, b.now.UnixMilli(), b.now.UnixMilli(), string(raw), b.c.ID, j.AgentID)
			name, hash := b.s.placedPolicy(t.Context(), dev(i), j.AgentID)
			l := listings[dev(i)]
			if got := policyResults(&l, hash); name != want.Name || got == PolicyResultsCurrent || got == "" {
				t.Fatalf("device %d: %q %q", i, name, got)
			}
		}
		before := len(b.ro.jobs)
		tracked, err := b.s.savedDevices(t.Context(), b.c.ID)
		if err != nil {
			t.Fatal(err)
		}
		for range 3 {
			if plan := b.run(); len(plan.Queue) != 0 || plan.Stopped != nil {
				t.Fatalf("the rollout acted on a placed policy Wazuh doesn't list: %v %+v", queuedIDs(plan), plan.Stopped)
			}
			b.next()
		}
		if len(b.ro.jobs) != before {
			t.Errorf("%d jobs queued", len(b.ro.jobs)-before)
		}
		saved, err := b.s.savedDevices(t.Context(), b.c.ID)
		if err != nil {
			t.Fatal(err)
		}
		for i := 1; i <= 2; i++ {
			tr, was := saved[dev(i)].Track, tracked[dev(i)].Track
			if tr.Attempts != was.Attempts || tr.FirstFailed || tr.LastCode != "" || tr.NextTryMS != was.NextTryMS {
				t.Errorf("device %d counted: %+v, before %+v", i, tr, was)
			}
		}
	})
}

// A device whose policy Wazuh doesn't list yet is read again on the
// schedule an agent without a scan has: after an hour. Not before its
// time: a read in the slot before
// leaves the agent alone. Once Wazuh lists the placed file, at the second
// read here, the state is current and the next read is a day later.
func TestPolicyResultsNotListedAreReadOnTheBackoffSchedule(t *testing.T) {
	placed := livePolicy(t, "1.6.0")
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, w := scaFixture(t, db)
		w.answers = map[string]recorded{recordedListings[0]: placedListing(t, recordedListings[0], placed)}
		ctx := t.Context()
		fl.s.notePolicyFile(ctx, placed)
		fl.reportPlaced("100000001", "001", placed.Name)
		readAt := func(after time.Duration) DeviceState {
			t.Helper()
			fl.now = fl.now.Add(after)
			if _, err := fl.s.syncSCAState(ctx, c, 1); err != nil {
				t.Fatal(err)
			}
			return fl.scaOf()
		}
		due := func() time.Duration {
			var ms int64
			if err := db.QueryRow(ctx, `SELECT sca_due_ms FROM wazuh_agents WHERE connection_id = ? AND agent_id = '001'`, c.ID).Scan(&ms); err != nil {
				t.Fatal(err)
			}
			return time.Duration(ms-fl.now.UnixMilli()) * time.Millisecond
		}
		reads := func() int { return w.count("GET /sca/001") }

		// First read: not listed yet, next read in an hour
		w.routes["GET /sca/001"] = "state_sca"
		if st := readAt(0); st.SCAPolicyResults != PolicyResultsNotListed {
			t.Fatalf("first read: %q", st.SCAPolicyResults)
		}
		if got := due(); got != time.Hour {
			t.Fatalf("after the first read: next in %v, want an hour", got)
		}
		// The agent's next scan put it right: Wazuh lists the placed file.
		// The slot before the hour leaves the agent alone
		w.routes["GET /sca/001"] = recordedListings[0]
		if readAt(time.Hour - 10*time.Second); reads() != 1 {
			t.Fatalf("%d reads before the hour", reads())
		}
		if st := readAt(10 * time.Second); reads() != 2 || st.SCAPolicyResults != PolicyResultsCurrent {
			t.Fatalf("second read: %d reads, %q", reads(), st.SCAPolicyResults)
		}
		if got := due(); got != scaEvery {
			t.Errorf("with the placed file listed: next in %v, want %v", got, scaEvery)
		}
	})
}

// The hashes of files no device's report names go once no job carried
// them for policyFilesKept; a file a report names stays however old, and
// one a job carried again counts from then.
func TestPolicyFilesNoReportNamesArePruned(t *testing.T) {
	named, gone, again := livePolicy(t, "1.6.0"), livePolicy(t, "1.6.1"), livePolicy(t, "1.6.2")
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, _, _ := scaFixture(t, db)
		ctx := t.Context()
		for _, p := range []*ClientPolicy{named, gone, again} {
			fl.s.notePolicyFile(ctx, p)
		}
		fl.reportPlaced("100000001", "001", named.Name)
		fl.now = fl.now.Add(policyFilesKept - time.Hour)
		fl.s.notePolicyFile(ctx, again)
		if n, err := fl.s.prunePolicyFiles(ctx); err != nil || n != 0 {
			t.Fatalf("before policyFilesKept: %d dropped, %v", n, err)
		}
		fl.now = fl.now.Add(2 * time.Hour)
		if n, err := fl.s.prunePolicyFiles(ctx); err != nil || n != 1 {
			t.Fatalf("after policyFilesKept: %d dropped, %v", n, err)
		}
		left, err := store.ReadStrings(ctx, db, `SELECT name FROM wazuh_policy_files ORDER BY name`)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{named.Name, again.Name}
		slices.Sort(want)
		if !slices.Equal(left, want) {
			t.Errorf("left %v, want %v", left, want)
		}
		// The report is older than ReportFresh: its file still stays
		fl.now = fl.now.Add(30 * 24 * time.Hour)
		if _, err := fl.s.prunePolicyFiles(ctx); err != nil {
			t.Fatal(err)
		}
		var hash string
		if err := db.QueryRow(ctx, `SELECT sha256 FROM wazuh_policy_files WHERE name = ?`, named.Name).Scan(&hash); err != nil || hash != named.SHA256 {
			t.Errorf("the reported file's hash went: %q %v", hash, err)
		}
	})
}
