package wazuh

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/store"
)

// scaFixture is a linked agent whose configuration checks are read from
// a fake API that replays recorded answers.
func scaFixture(t *testing.T, db *store.DB) (*fleet, *Connection, *fake) {
	t.Helper()
	fl := newFleet(t, db)
	c, f, _ := fl.linkedStateFixture(ScopeServer, "")
	w := newFake(t)
	apiConn := connect(t, fl.s, w)
	f.Client = clientOf(t, fl.s, apiConn)
	return fl, c, w
}

func (fl *fleet) scaOf() DeviceState {
	fl.t.Helper()
	as, err := fl.s.DeviceAgents(fl.t.Context(), "100000001")
	if err != nil || len(as) != 1 || as[0].State == nil {
		fl.t.Fatalf("device summary: %+v %v", as, err)
	}
	return *as[0].State
}

// On Wazuh 4.14.11 an agent answers /sca/{agent} with HTTP 400 and error
// 2007 before it first connected, and with an empty list after that until
// its first scan ends. Both are "no scan yet": stored, shown, and asked
// again within the hour, not in a day.
func TestSCANoScanYetIsAskedAgainWithinTheHour(t *testing.T) {
	for _, first := range []string{"state_sca_none", "state_sca_no_database"} {
		t.Run(first, func(t *testing.T) {
			eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
				fl, c, w := scaFixture(t, db)
				ctx := t.Context()
				w.routes["GET /sca/001"] = first
				res, err := fl.s.syncSCAState(ctx, c, 1)
				if err != nil || res == nil || res.Error != "" {
					t.Fatalf("first read: %+v %v", res, err)
				}
				st := fl.scaOf()
				if st.SCAState != "no_scan" || st.SCAAt == 0 {
					t.Fatalf("no scan yet is shown as %q at %v", st.SCAState, st.SCAAt)
				}
				if want := fl.now.Add(time.Hour).UnixMilli(); int64(st.SCANextAt) != want {
					t.Fatalf("next read at %d, want %d (an hour later)", st.SCANextAt, want)
				}
				views, err := fl.s.StateSyncs(ctx, c)
				if err != nil || views[SyncSCA].NoScanAgentCount != 1 || int64(views[SyncSCA].NextReadAt) != int64(st.SCANextAt) {
					t.Fatalf("connection view: %+v %v", views[SyncSCA], err)
				}
				w.routes["GET /sca/001"] = "state_sca"
				fl.now = fl.now.Add(59 * time.Minute)
				if _, err := fl.s.syncSCAState(ctx, c, 1); err != nil {
					t.Fatal(err)
				}
				if n := w.count("GET /sca/001"); n != 1 {
					t.Fatalf("%d reads before the hour passed, want 1", n)
				}
				fl.now = fl.now.Add(time.Minute)
				if _, err := fl.s.syncSCAState(ctx, c, 1); err != nil {
					t.Fatal(err)
				}
				st = fl.scaOf()
				if st.SCAState != "available" || st.SCA == nil || st.SCA.Score == nil || *st.SCA.Score != 42.5 || st.SCANextAt != 0 {
					t.Fatalf("after the scan: %q %+v next %v", st.SCAState, st.SCA, st.SCANextAt)
				}
			})
		})
	}
}

// What happened on the first real server: a read stored its result, then
// the connection learned its manager's name and cleared every stored
// state and sync record, while the agent's daily schedule stayed. The
// configuration checks then waited a day with nothing stored, no run and
// no error. A cleared result is read again at once.
func TestSCAResultClearedIsReadAgainAtOnce(t *testing.T) {
	for _, clear := range []string{"manager learned", "switched off and on", "relinked", "device deleted", "device moved"} {
		t.Run(clear, func(t *testing.T) {
			eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
				fl, c, w := scaFixture(t, db)
				ctx := t.Context()
				w.routes["GET /sca/001"] = "state_sca"
				if _, err := fl.s.syncSCAState(ctx, c, 1); err != nil {
					t.Fatal(err)
				}
				if st := fl.scaOf(); st.SCAState != "available" {
					t.Fatalf("first read: %q", st.SCAState)
				}
				switch clear {
				case "manager learned":
					if _, err := db.Exec(ctx, `UPDATE wazuh_connections SET state_manager = '' WHERE id = ?`, c.ID); err != nil {
						t.Fatal(err)
					}
					fresh, err := loadConnection(ctx, db, c.ID)
					if err != nil {
						t.Fatal(err)
					}
					if err := db.InTx(ctx, func(tx *store.Tx) error {
						return fl.s.changeStateManager(ctx, tx, fresh, "wazuh-manager", SyncAgents)
					}); err != nil {
						t.Fatal(err)
					}
				case "switched off and on":
					for _, body := range []string{`{"sync":{"sca":false}}`, `{"sync":{"sca":true}}`} {
						var in Input
						if err := json.Unmarshal([]byte(body), &in); err != nil {
							t.Fatal(err)
						}
						if _, _, err := fl.s.Update(ctx, c.ID, in); err != nil {
							t.Fatal(err)
						}
					}
				case "relinked":
					fl.device("100000002", "pc2", "", "")
					if _, _, err := fl.s.Unlink(ctx, c.ID, "001", "test"); err != nil {
						t.Fatal(err)
					}
					if _, err := fl.s.Link(ctx, c.ID, "001", "100000002", "test"); err != nil {
						t.Fatal(err)
					}
				case "device deleted", "device moved":
					// What the signal server's database does in the transaction
					// that deletes the device or moves it to another
					// organization (db/wazuh_links.go wazuhDeviceDeleted,
					// wazuhDeviceMoved): the link ends and its stored results
					// go, outside this package. The agent is then linked to the
					// device again, or to the reinstalled device's new id
					fl.exec(`UPDATE wazuh_agents SET device_id = '', link_kind = '', linked_ms = 0, linked_by = '', rev = rev + 1
						WHERE device_id <> '' AND device_id = '100000001'`)
					fl.exec(`DELETE FROM wazuh_device_state WHERE device_id = '100000001'`)
					target := "100000001"
					if clear == "device deleted" {
						fl.exec(`DELETE FROM peers WHERE id = '100000001'`)
						fl.device("100000002", "pc2", "", "")
						target = "100000002"
					}
					if _, err := fl.s.Link(ctx, c.ID, "001", target, "test"); err != nil {
						t.Fatal(err)
					}
				}
				c, err := fl.s.Connection(ctx, c.ID)
				if err != nil {
					t.Fatal(err)
				}
				fl.now = fl.now.Add(time.Minute)
				res, err := fl.s.syncSCAState(ctx, c, 1)
				if err != nil {
					t.Fatal(err)
				}
				if n := w.count("GET /sca/001"); n != 2 || res == nil || res.Agents != 1 {
					t.Fatalf("after the result was cleared: %d reads, %+v; want the second read at once", n, res)
				}
			})
		})
	}
}

// A read that fails for good keeps the agent's attempt and records the
// error with its time; an admin can ask for a read now.
func TestSCAFailedReadIsRecordedAndCanBeReadNow(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, w := scaFixture(t, db)
		ctx := t.Context()
		w.routes["GET /sca/001"] = "forbidden"
		if _, err := fl.s.syncSCAState(ctx, c, 1); err == nil {
			t.Fatal("a refused read reported no error")
		}
		views, err := fl.s.StateSyncs(ctx, c)
		if err != nil || views[SyncSCA].LastError == "" || int64(views[SyncSCA].LastErrorAt) == 0 || views[SyncSCA].LastRun == 0 {
			t.Fatalf("the failed read left no record: %+v %v", views[SyncSCA], err)
		}
		var attempt int64
		if err := db.QueryRow(ctx, `SELECT attempt_ms FROM wazuh_device_state WHERE connection_id = ? AND agent_id = '001' AND kind = ?`,
			c.ID, SyncSCA).Scan(&attempt); err != nil || attempt != fl.now.UnixMilli() {
			t.Fatalf("the agent's attempt: %d %v", attempt, err)
		}
		w.routes["GET /sca/001"] = "state_sca"
		fl.now = fl.now.Add(time.Minute)
		res, err := fl.s.ReadSCANow(ctx, c.ID)
		if err != nil || res == nil || res.Agents != 1 || res.Waiting != 0 || w.count("GET /sca/001") != 2 {
			t.Fatalf("read now: %+v %v, %d reads", res, err, w.count("GET /sca/001"))
		}
		if st := fl.scaOf(); st.SCAState != "available" {
			t.Fatalf("after read now: %q", st.SCAState)
		}

		// The reader holds this slot and the next: the agents are due, the
		// reader reads them itself, and the request says it is busy
		fl.exec(`UPDATE wazuh_syncs SET claim_token = 'reader', claim_until_ms = ? WHERE connection_id = ? AND kind = ?`,
			fl.now.Add(time.Hour).UnixMilli(), c.ID, SyncSCA)
		if _, err := fl.s.ReadSCANow(ctx, c.ID); !errors.Is(err, ErrSyncRunning) {
			t.Fatalf("read now while the reader runs: %v, want ErrSyncRunning", err)
		}
		var due int64
		if err := db.QueryRow(ctx, `SELECT sca_due_ms FROM wazuh_agents WHERE agent_id = '001'`).Scan(&due); err != nil || due != 0 {
			t.Fatalf("the agent isn't due after read now: %d %v", due, err)
		}
	})
}

// An agent that never scans (registered and never connected, or SCA off)
// is asked again after 1 hour, then 2, 4 and so on up to a day, so a few
// hundred of them don't hold up the other agents' daily reads. A scan
// seen, or the agent's first contact, starts the wait at an hour again.
func TestSCANoScanBacksOff(t *testing.T) {
	eachWithOrganizations(t, func(t *testing.T, db *store.DB) {
		fl, c, w := scaFixture(t, db)
		ctx := t.Context()
		w.routes["GET /sca/001"] = "state_sca_no_database"
		read := func() time.Duration {
			t.Helper()
			if _, err := fl.s.syncSCAState(ctx, c, 1); err != nil {
				t.Fatal(err)
			}
			return time.UnixMilli(int64(fl.scaOf().SCANextAt)).Sub(fl.now)
		}
		var waits []time.Duration
		for i := range 7 {
			wait := read()
			waits = append(waits, wait)
			if i < 6 {
				fl.now = fl.now.Add(wait)
			}
		}
		want := []time.Duration{time.Hour, 2 * time.Hour, 4 * time.Hour, 8 * time.Hour, 16 * time.Hour, 24 * time.Hour, 24 * time.Hour}
		if !slices.Equal(waits, want) {
			t.Fatalf("waits without a scan: %v, want %v", waits, want)
		}
		if n := w.count("GET /sca/001"); n != 7 {
			t.Fatalf("%d reads, want 7", n)
		}

		// The agent connects for the first time, an hour into its day-long
		// wait: asked again at once
		fl.now = fl.now.Add(time.Hour)
		fl.exec(`UPDATE wazuh_agents SET last_keepalive_ms = 0 WHERE agent_id = '001'`)
		// What the agent sync writes for an agent it saw (updateSeen)
		row := fl.agent(c, "001")
		row.LastKeepAliveMS, row.LastSeenMS = fl.now.UnixMilli(), fl.now.UnixMilli()
		if err := updateSeen(ctx, db, row); err != nil {
			t.Fatal(err)
		}
		if wait := read(); wait != time.Hour || w.count("GET /sca/001") != 8 {
			t.Fatalf("after the first contact: read %d times, next wait %v, want a read at once and an hour", w.count("GET /sca/001"), wait)
		}

		// A scan seen, then none again: the wait starts at an hour
		fl.now = fl.now.Add(time.Hour)
		w.routes["GET /sca/001"] = "state_sca"
		read()
		fl.now = fl.now.Add(scaEvery)
		w.routes["GET /sca/001"] = "state_sca_none"
		if wait := read(); wait != time.Hour {
			t.Fatalf("no scan after a scan: next wait %v, want an hour", wait)
		}
	})
}
