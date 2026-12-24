package db

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// TestAuditView: a view reads the events and reports about its devices and
// its account, in the lists and in the counts, and the same ones Sees tells;
// the zero view reads none and nil all.
func TestAuditView(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		made := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		events := []*ServerEvent{
			{Action: "peer_banned", Target: "mine", Device: "PC-1", ByAccount: "boss"},
			{Action: "peer_banned", Target: "other", Device: "PC-2", ByAccount: "boss"},
			{Action: "peer_banned", Target: "by me", Device: "PC-2", ByAccount: "anna"},
			{Action: "auth_login", Target: "about me", Account: "anna"},
			{Action: "auth_login", Target: "an earlier anna", Account: "anna", Time: made.Add(-time.Hour)},
			{Action: "config_changed", Target: "from before the update"},
		}
		for _, e := range events {
			if e.Time.IsZero() {
				e.Time = made.Add(time.Hour)
			}
		}
		if err := store.AddServerEvents(events); err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			name   string
			view   *AuditView
			action string
			want   []string
		}{
			{"everything", nil, "", []string{"from before the update", "an earlier anna", "about me", "by me", "other", "mine"}},
			{"nothing", &AuditView{}, "", nil},
			{"limited", &AuditView{Account: "anna", Since: made, Devices: []string{"PC-1"}}, "", []string{"about me", "by me", "mine"}},
			{"limited, one action", &AuditView{Account: "anna", Since: made, Devices: []string{"PC-1"}}, "peer_banned", []string{"by me", "mine"}},
			{"an ID that is an account's name", &AuditView{Devices: []string{"anna", ""}}, "", nil},
		} {
			got, err := store.ListServerEvents(c.view, c.action, 10, 0)
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, e := range got {
				names = append(names, e.Target)
			}
			if !slices.Equal(names, c.want) {
				t.Errorf("%s: %q, want %q", c.name, names, c.want)
			}
			if n, err := store.CountServerEvents(c.view, c.action); err != nil || int(n) != len(c.want) {
				t.Errorf("%s: counted %d, %v, want %d", c.name, n, err, len(c.want))
			}
			for _, e := range events {
				if sees := c.view.Sees(e.Device, e.Time, e.Account, e.ByAccount); c.action == "" && sees != slices.Contains(c.want, e.Target) {
					t.Errorf("%s: Sees %q is %v", c.name, e.Target, sees)
				}
			}
		}
	})
}

// TestAuditViewOfReports: a report about one of the view's devices is read
// whole, also when another computer called it; one about another device only
// when the view's account made the connection, which its session tells.
func TestAuditViewOfReports(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		ref := func(host, account string) string {
			t.Helper()
			sess := &PeerConnectionSession{HostID: host, PeerID: "CALLER", Username: account, Transport: "relay", RelayUUID: host + account, Source: "signal", StartedAt: httpx.TimeOf(time.Now())}
			if _, err := store.StartPeerConnectionSession(sess); err != nil {
				t.Fatal(err)
			}
			return sess.ConnRef
		}
		add := func(host, peer, action, ref string) {
			t.Helper()
			if _, err := store.InsertAuditConnection(&AuditConnection{HostID: host, PeerID: peer, PeerName: "anna", Action: action, AuditRef: ref, SessionID: "1"}); err != nil {
				t.Fatal(err)
			}
		}
		add("PC-1", "PC-2", "to mine", ref("PC-1", "boss"))
		add("PC-2", "PC-1", "from mine", ref("PC-2", "boss"))
		add("PC-3", "PC-1", "by me", ref("PC-3", "anna"))
		add("PC-3", "PC-1", "no reference", "")
		for _, host := range []string{"PC-1", "PC-2"} {
			if _, err := store.InsertAuditFile(&AuditFile{HostID: host, PeerID: "PC-1", Path: host}); err != nil {
				t.Fatal(err)
			}
			if _, err := store.InsertAuditAlarm(&AuditAlarm{HostID: host, PeerID: "PC-1", AlarmName: host}); err != nil {
				t.Fatal(err)
			}
		}
		view := &AuditView{Account: "anna", Devices: []string{"PC-1"}}
		for _, c := range []struct {
			filter AuditFilter
			want   string
		}{
			{AuditFilter{View: view, Limit: 10}, "by me, to mine"},
			{AuditFilter{View: view, Limit: 10, HostID: "PC-2"}, ""},
			{AuditFilter{View: view, Limit: 10, PeerID: "PC-1"}, "by me"},
			{AuditFilter{View: &AuditView{}, Limit: 10}, ""},
			{AuditFilter{Limit: 10}, "by me, from mine, no reference, to mine"},
		} {
			rows, err := store.ListAuditConnections(c.filter)
			if err != nil {
				t.Fatal(err)
			}
			got := []string{}
			for _, row := range rows {
				got = append(got, row.Action)
			}
			slices.Sort(got)
			if n, err := store.CountAuditConnections(c.filter); err != nil || n != len(got) || strings.Join(got, ", ") != c.want {
				t.Errorf("%+v: %q, counted %d, %v, want %q", c.filter, got, n, err, c.want)
			}
		}
		filter := AuditFilter{View: view, Limit: 10}
		files, err := store.ListAuditFiles(filter)
		if n, _ := store.CountAuditFiles(filter); err != nil || len(files) != 1 || files[0].HostID != "PC-1" || n != 1 {
			t.Errorf("file reports: %v, %d, %v", files, n, err)
		}
		alarms, err := store.ListAuditAlarms(filter)
		if n, _ := store.CountAuditAlarms(filter); err != nil || len(alarms) != 1 || alarms[0].HostID != "PC-1" || n != 1 {
			t.Errorf("alarms: %v, %d, %v", alarms, n, err)
		}
	})
}

// TestFormerPeerIDs follows more than one change of an ID.
func TestFormerPeerIDs(t *testing.T) {
	freshStores(t, func(t *testing.T, store Database) {
		if err := store.UpsertPeer(&Peer{ID: "FIRST01", Status: "OFFLINE"}); err != nil {
			t.Fatal(err)
		}
		for _, change := range [][2]string{{"FIRST01", "SECOND2"}, {"SECOND2", "THIRD03"}} {
			if err := store.ChangePeerID(change[0], change[1], "test"); err != nil {
				t.Fatal(err)
			}
		}
		got, err := store.FormerPeerIDs([]string{"THIRD03", "OTHER"})
		if err != nil || !slices.Equal(got, []string{"SECOND2", "FIRST01"}) {
			t.Errorf("former IDs %v, %v", got, err)
		}
	})
}
