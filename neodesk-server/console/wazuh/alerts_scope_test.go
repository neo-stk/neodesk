package wazuh

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
	"github.com/neodeskapp/neodesk/neodesk-server/console/integrations"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/wazuh/encode"
)

// The sweeps' promise: every alert the indexer takes in at most the
// reach after its own time is read, also when sweeps take longer than
// the reach. A steady stream with late alerts (each taken in 110 s after
// its time, the reach is two minutes) and a reader of one request a
// poll, whose sweeps run behind: every alert ends up read exactly once,
// and the state says "rereading" with its lag while a sweep runs longer
// than the reach.
func TestAlertSweepsCoverTheReach(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		withPageSize(t, 2)
		af := newAlertFleet(t, db, ScopeServer, "")
		af.exec(`UPDATE wazuh_connections SET request_budget = 4 WHERE id = ?`, af.c.ID)
		if _, _, err := af.s.UpdateAlertImport(t.Context(), af.c.ID, AlertImportInput{ReachMinutes: new(2)}); err != nil {
			t.Fatal(err)
		}
		af.switchOn(0)
		af.poll()
		t0 := af.now
		// Thirty alerts the sweeps reread again and again
		for i := range 30 {
			af.idx.add(alertDoc(t0.Add(time.Duration(i)*2*time.Second), "master", fmt.Sprintf("20.%d", i), strconv.Itoa(1000+i), 10, "5760"))
		}
		total := 30
		type late struct {
			id   string
			show time.Time
		}
		var pending []late
		rereading := false
		for i := range 120 {
			now := af.now
			// one alert a poll, and every fourth poll one the indexer takes
			// in 110 s after its own time
			id := fmt.Sprintf("21.%d", i)
			af.idx.add(alertDoc(now.Add(-time.Second), "master", id, strconv.Itoa(2000+i), 10, "5760"))
			total++
			if i%4 == 0 {
				id := fmt.Sprintf("22.%d", i)
				af.idx.add(alertDoc(now.Add(-5*time.Second), "master", id, strconv.Itoa(3000+i), 10, "5760"))
				af.idx.hidden["master/"+id] = true
				pending = append(pending, late{id, now.Add(105 * time.Second)})
				total++
			}
			for j := 0; j < len(pending); j++ {
				if !now.Before(pending[j].show) {
					af.idx.show("master", pending[j].id)
					pending = append(pending[:j], pending[j+1:]...)
					j--
				}
			}
			if res := af.poll(); res.Error != "" || res.Stalled != "" {
				t.Fatalf("poll %d: %+v", i, res)
			}
			if st := af.state(); st.State == "rereading" && st.RereadLagSeconds > 120 {
				// and the metric says the same
				for _, l := range af.s.alertLags(t.Context()) {
					rereading = rereading || (l.connection == af.c.ID && l.reread == st.RereadLagSeconds)
				}
			}
		}
		for _, p := range pending {
			af.idx.show("master", p.id)
		}
		for range 400 {
			af.poll()
		}
		rows := af.rows()
		seen := map[string]bool{}
		for _, r := range rows {
			if seen[r.AlertID] {
				t.Errorf("%s twice", r.AlertID)
			}
			seen[r.AlertID] = true
		}
		if len(rows) != total {
			var missing []string
			for _, a := range af.idx.alerts {
				if !seen[a.Pos.ID] {
					missing = append(missing, a.Pos.ID)
				}
			}
			t.Fatalf("%d rows of %d alerts; missing %v", len(rows), total, missing)
		}
		if !rereading {
			t.Errorf("the state never said rereading while sweeps ran longer than the reach")
		}
	})
}

// The reader asks only for its own manager's alerts (W73): several
// managers write into one indexer, each with an agent 001 and its own
// alert ids. A single manager is asked for by manager.name, a cluster by
// cluster.name, both by the connection's state manager; a connection
// whose state manager isn't known reads nothing and says so; when the
// agent sync finds another manager, the alerts start a new feed.
func TestAlertReadsOnlyItsOwnManager(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		af := newAlertFleet(t, db, ScopeServer, "")
		af.idx.clusters = map[string]string{"master": "", "elsewhere": ""}
		af.exec(`UPDATE wazuh_connections SET cluster_name = '', state_manager = '' WHERE id = ?`, af.c.ID)
		af.switchOn(0)
		if res := af.poll(); res.NotReading != noManagerName || res.Requests != 0 {
			t.Fatalf("without a manager: %+v", res)
		}
		if st := af.state(); st.State != "no_manager" {
			t.Fatalf("state: %+v", st)
		}
		// One manager
		af.exec(`UPDATE wazuh_connections SET state_manager = 'master' WHERE id = ?`, af.c.ID)
		t0 := af.now
		af.idx.add(alertDoc(t0.Add(time.Second), "master", "1.1", "001", 10, "5760"),
			alertDoc(t0.Add(time.Second), "elsewhere", "1.1", "001", 10, "5760"))
		if res := af.poll(); res.New != 1 || res.Error != "" {
			t.Fatalf("one manager: %+v", res)
		}
		if rows := af.rows(); len(rows) != 1 || rows[0].Manager != "master" {
			t.Fatalf("rows: %+v", rows)
		}
		// A cluster: its nodes' alerts, not another cluster's
		af.idx.clusters = map[string]string{"master": "wazuh-test", "worker": "wazuh-test", "elsewhere": "other"}
		af.exec(`UPDATE wazuh_connections SET cluster_name = 'wazuh-test', state_manager = 'wazuh-test' WHERE id = ?`, af.c.ID)
		af.idx.add(alertDoc(t0.Add(2*time.Second), "worker", "1.2", "001", 10, "5712"),
			alertDoc(t0.Add(2*time.Second), "elsewhere", "1.2", "001", 10, "5712"))
		if res := af.poll(); res.New != 1 {
			t.Fatalf("cluster: %+v", res)
		}
		for _, q := range af.idx.queries {
			if q.Cluster == "" && q.Manager == "" {
				t.Fatalf("a query for every manager: %+v", q)
			}
		}
		// The agent sync finds another manager: a new feed
		var before int64
		_ = db.QueryRow(t.Context(), `SELECT alert_feed FROM wazuh_connections WHERE id = ?`, af.c.ID).Scan(&before)
		af.fakes[af.c.ID].info = &Info{Hostname: "wazuh.manager", Version: V(4, 14, 11), Cluster: Cluster{Known: true}}
		if _, err := af.s.SyncAgentsNow(t.Context(), af.c.ID); err != nil {
			t.Fatal(err)
		}
		c, _ := af.s.Connection(t.Context(), af.c.ID)
		var after int64
		_ = db.QueryRow(t.Context(), `SELECT alert_feed FROM wazuh_connections WHERE id = ?`, af.c.ID).Scan(&after)
		if c.StateManager != "wazuh.manager" || c.ClusterName != "" || after != before+1 {
			t.Fatalf("after the agent sync: %q %q, feed %d after %d", c.StateManager, c.ClusterName, after, before)
		}
	})
}

// Without the installation's id, the reader can't tell this installation's
// own events from others', so it reads nothing (W72): no row about
// NeoDesk's events is kept undecided.
func TestAlertNothingIsReadWithoutTheInstallationID(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		af := newAlertFleet(t, db, ScopeServer, "")
		af.switchOn(0)
		af.poll()
		af.exec(`UPDATE settings SET value = 'not-an-id' WHERE key = ?`, installationIDKey)
		mine := alertDoc(af.now.Add(time.Second), "master", "14.1", "000", 10, "117900", "neodesk")
		mine.Integration, mine.Instance = raw("neodesk"), raw("whatever")
		af.idx.add(mine)
		res := af.poll()
		if res.New != 0 || res.Requests != 0 || !strings.Contains(res.Error, "installation ID") {
			t.Fatalf("poll: %+v", res)
		}
		if n := len(af.rows()); n != 0 {
			t.Fatalf("%d rows", n)
		}
	})
}

// The link of an agent to a device is read in each page's transaction,
// never kept across pages: a device unlinked (moved, renamed, deleted)
// between two pages of one poll gets no alert of the second page.
func TestAlertLinkIsReadForEachPage(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		withPageSize(t, 1)
		af := newAlertFleet(t, db, ScopeServer, "")
		af.exec(`UPDATE wazuh_connections SET request_budget = 300 WHERE id = ?`, af.c.ID)
		af.device("100000001", "pc-01", "203.0.113.5", "")
		af.fakes[af.c.ID].set(active("001", "pc-01", "203.0.113.5"))
		if _, err := af.s.SyncAgentsNow(t.Context(), af.c.ID); err != nil {
			t.Fatal(err)
		}
		af.register(af.c, "001", "100000001")
		af.next()
		if _, err := af.s.SyncAgentsNow(t.Context(), af.c.ID); err != nil {
			t.Fatal(err)
		}
		af.switchOn(0)
		af.poll()
		t0 := af.now
		af.idx.add(alertDoc(t0.Add(time.Second), "master", "30.1", "001", 10, "5760"),
			alertDoc(t0.Add(2*time.Second), "master", "30.2", "001", 10, "5712"))
		var mu sync.Mutex
		calls := 0
		af.idx.before = func(AlertQuery) {
			mu.Lock()
			defer mu.Unlock()
			calls++
			if calls == 2 {
				af.exec(`UPDATE wazuh_agents SET device_id = '', rev = rev + 1 WHERE agent_id = '001'`)
			}
		}
		if res := af.poll(); res.New != 2 {
			t.Fatalf("poll: %+v", res)
		}
		devices := map[string]string{}
		for _, r := range af.rows() {
			devices[r.AlertID] = r.DeviceID
		}
		if devices["30.1"] != "100000001" || devices["30.2"] != "" {
			t.Fatalf("devices %v", devices)
		}
	})
}

// Pruning removes only keys of feeds older than the one it read at its
// start: a feed that begins while it runs keeps its keys.
func TestAlertPruneKeepsNewerFeeds(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		af := newAlertFleet(t, db, ScopeServer, "")
		af.switchOn(0)
		af.poll()
		var feed int64
		_ = db.QueryRow(t.Context(), `SELECT alert_feed FROM wazuh_connections WHERE id = ?`, af.c.ID).Scan(&feed)
		now := af.now.UnixMilli()
		for _, f := range []int64{feed - 1, feed, feed + 1} {
			af.exec(`INSERT INTO wazuh_alert_keys (connection_id, feed, manager, alert_id, row_id, time_ms) VALUES (?, ?, 'master', ?, 0, ?)`,
				af.c.ID, f, "k"+strconv.FormatInt(f, 10), now)
		}
		if err := af.s.PruneAlerts(t.Context()); err != nil {
			t.Fatal(err)
		}
		rows, err := db.Query(t.Context(), `SELECT feed FROM wazuh_alert_keys WHERE connection_id = ? ORDER BY feed`, af.c.ID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var f int64
			_ = rows.Scan(&f)
			got = append(got, strconv.FormatInt(f-feed, 10))
		}
		if strings.Join(got, ",") != "0,1" {
			t.Fatalf("feeds left (relative to the pruner's): %v", got)
		}
	})
}

// What a person does on a ticket an alert opened is the person's action
// and goes out without a source; when a site's Wazuh rule alerts on it,
// the alert is about this installation's own event and never raises
// (W72). The event as the encoder writes it for Wazuh, read back as
// Wazuh stores it under data.
func TestAlertAboutAPersonsTicketActionIsOwn(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		af := newAlertFleet(t, db, ScopeServer, "")
		own, err := af.s.installationID(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		af.switchOn(0)
		af.poll()
		ev := integrations.Event{ID: "evt_01a24dcc-6111-761c-8c16-3640bdf70dad", Type: integrations.TicketChanged, OccurredAt: httpx.TimeOf(af.now),
			Subject: "Wazuh: sshd: brute force trying to get access to the system.", Device: &integrations.Device{ID: "100000001"},
			Data: map[string]any{"id": "7", "title": "Wazuh: sshd: brute force trying to get access to the system.", "status": "resolved",
				"previous_status": "open", "changed": []any{"status"}, "created_by": "alert #3", "origin": "console"}}
		if ev.Source != "" {
			t.Fatal("a person's action carries no source")
		}
		line, err := encode.Encode(ev, encode.Input{Server: encode.Server{Name: "NeoDesk", Instance: own}})
		if err != nil {
			t.Fatal(err)
		}
		var data map[string]any
		if err := json.Unmarshal(line, &data); err != nil {
			t.Fatal(err)
		}
		nd, _ := data["neodesk"].(map[string]any)
		server, _ := nd["server"].(map[string]any)
		if data["integration"] != "neodesk" || server["instance"] != own {
			t.Fatalf("the encoded event: %s", line)
		}
		doc := alertDoc(af.now.Add(time.Second), "master", "40.1", "000", 12, "117950", "neodesk", "neodesk_ticket")
		doc.Data, doc.Integration, doc.Instance = line, raw(data["integration"]), raw(server["instance"])
		af.idx.add(doc)
		if res := af.poll(); res.New != 1 || res.NeoDesk != 1 {
			t.Fatalf("poll: %+v", res)
		}
		if rows := af.rows(); !rows[0].OwnEvent || rows[0].RaiseState != RaiseNone {
			t.Fatalf("row: %+v", rows[0])
		}
		if ids := af.raiser.ids(); len(ids) != 0 {
			t.Fatalf("handed %v", ids)
		}
	})
}

// A ticket opened later takes its device from the alert's row as it is
// now (point 1 of W72): the row follows a new id, and a link that ended
// or a row that went gives no device.
func TestAlertDeviceNow(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		af := newAlertFleet(t, db, ScopeServer, "")
		af.device("100000001", "pc-01", "203.0.113.5", "")
		af.fakes[af.c.ID].set(active("001", "pc-01", "203.0.113.5"))
		if _, err := af.s.SyncAgentsNow(t.Context(), af.c.ID); err != nil {
			t.Fatal(err)
		}
		af.register(af.c, "001", "100000001")
		af.next()
		if _, err := af.s.SyncAgentsNow(t.Context(), af.c.ID); err != nil {
			t.Fatal(err)
		}
		af.switchOn(0)
		af.poll()
		af.idx.add(alertDoc(af.now.Add(time.Second), "master", "50.1", "001", 10, "5760"))
		af.poll()
		row := af.rows()[0].ID
		check := func(want string, wantOK bool) {
			t.Helper()
			dev, _, ok, err := af.s.AlertDeviceNow(t.Context(), row)
			if err != nil || ok != wantOK || dev != want {
				t.Fatalf("device %q %v %v, want %q %v", dev, ok, err, want, wantOK)
			}
		}
		check("100000001", true)
		// a new id, as the device's lifecycle writes it
		af.exec(`UPDATE wazuh_agents SET device_id = '100000009' WHERE device_id = '100000001'`)
		af.exec(`UPDATE wazuh_alerts SET device_id = '100000009' WHERE device_id = '100000001'`)
		check("100000009", true)
		af.exec(`UPDATE wazuh_agents SET device_id = '' WHERE agent_id = '001'`)
		check("", false)
		af.exec(`DELETE FROM wazuh_alerts WHERE id = ?`, row)
		check("", false)
	})
}
