package devicegroups_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/access"
	"github.com/neo-stk/neodesk/neodesk-server/console/devicegroups"
	"github.com/neo-stk/neodesk/neodesk-server/console/jsbind"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// peersRecording is what testdata/peers_<database>.json recorded.
type peersRecording struct {
	Dialect string            `json:"dialect"`
	Seed    []json.RawMessage `json:"seed"`
	Steps   []struct {
		Op     string  `json:"op"`
		SQL    string  `json:"sql"`
		Result *string `json:"result"`
		Error  *string `json:"error"`
	} `json:"steps"`
}

// rowsJSON returns the rows of a query as JSON objects with the columns
// in order, the values as the Node drivers gave them for these columns.
func rowsJSON(t *testing.T, db *store.DB, query string) string {
	t.Helper()
	res, err := db.Query(context.Background(), query)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer res.Close()
	columns, _ := res.Columns()
	var out []string
	for res.Next() {
		cells := make([]jsbind.Cell, len(columns))
		dest := make([]any, len(columns))
		for i := range cells {
			dest[i] = &cells[i]
		}
		if err := res.Scan(dest...); err != nil {
			t.Fatal(err)
		}
		parts := make([]string, len(columns))
		for i, column := range columns {
			name, _ := json.Marshal(column)
			value, _ := cells[i].MarshalJSON()
			parts[i] = string(name) + ":" + string(value)
		}
		out = append(out, "{"+strings.Join(parts, ",")+"}")
	}
	return "[" + strings.Join(out, ",") + "]"
}

// TestPeerSyncAgainstNode replays the recordings of the Node adapter's
// reads that copy the server's devices into the console's table first
// (getPeerStats and getAllPeers with syncGoPeers): new, refreshed and kept
// rows, a ghost of an id change deleted, and no second copy within 30
// seconds. The counts, the lists and
// the rows of peer afterwards must be Node's, byte for byte.
func TestPeerSyncAgainstNode(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		raw, err := os.ReadFile(filepath.Join("testdata", "peers_"+db.Dialect().String()+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var rec peersRecording
		if err := json.Unmarshal(raw, &rec); err != nil {
			t.Fatal(err)
		}
		for _, seed := range rec.Seed {
			var pair struct {
				SQL    string
				Params []any
			}
			list := []any{&pair.SQL, &pair.Params}
			if err := json.Unmarshal(seed, &list); err != nil {
				t.Fatal(err)
			}
			exec(t, db, pair.SQL, pair.Params...)
		}
		s := devicegroups.New(devicegroups.Options{DB: db, Access: access.New(db, nil, access.Options{})})
		ctx := context.Background()
		for i, step := range rec.Steps {
			var got string
			switch step.Op {
			case "getPeerStats":
				stats, err := s.PeerStats(ctx)
				if err != nil {
					t.Fatalf("step %d: %v", i, err)
				}
				got = string(mustJSON(t, stats))
			case "getAllPeers":
				peers, err := s.AllPeers(ctx)
				if err != nil {
					t.Fatalf("step %d: %v", i, err)
				}
				got = string(mustJSON(t, peers))
			case "rows":
				got = rowsJSON(t, db, step.SQL)
			case "exec":
				exec(t, db, step.SQL)
				continue
			default:
				t.Fatalf("step %d: unknown op %s", i, step.Op)
			}
			want := ""
			if step.Result != nil {
				// The copy takes the server's tags, also when it has none
				want = strings.NewReplacer(`"tags":"keep"`, `"tags":""`, `"tags":["keep"]`, `"tags":[]`).Replace(*step.Result)
				if step.Op != "rows" {
					// Node's times as the API writes them now (the formats standard)
					want = storetest.APITimes(want)
				} else if strings.Contains(want, `"t":"sysinfo"`) {
					// The rows move with the change of the ID now
					// (db.ChangePeerID), the list leaves them
					want = strings.ReplaceAll(want, "NEW3", "OLD3")
				}
			}
			if step.Result == nil || got != want {
				t.Errorf("step %d %s:\n got %s\nwant %v", i, step.Op, got, *step.Result)
			}
		}
	})
}

// TestPeerSyncRunsOncePer30Seconds checks the clock of the copy: a read
// copies, a read within 30 seconds does not, a read after does.
func TestPeerSyncRunsOncePer30Seconds(t *testing.T) {
	db := storetest.Migrated(t)
	ctx := context.Background()
	exec(t, db, `CREATE TABLE peers (id TEXT PRIMARY KEY, uuid TEXT DEFAULT '', pk BLOB, ip TEXT DEFAULT '', user TEXT DEFAULT '',
		hostname TEXT DEFAULT '', os TEXT DEFAULT '', version TEXT DEFAULT '', status TEXT DEFAULT 'OFFLINE', last_online TEXT,
		created_at TEXT, banned INTEGER DEFAULT 0, banned_at TEXT, ban_reason TEXT DEFAULT '', soft_deleted INTEGER DEFAULT 0, tags TEXT DEFAULT '')`)
	exec(t, db, `INSERT INTO peers (id, status, created_at) VALUES ('A', 'ONLINE', '2020-01-01 00:00:00')`)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s := devicegroups.New(devicegroups.Options{DB: db, Access: access.New(db, nil, access.Options{}), Now: func() time.Time { return now }})
	count := func() float64 {
		stats, err := s.PeerStats(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return stats.Get("total").(float64)
	}
	if got := count(); got != 1 {
		t.Fatalf("first read: %v devices, want 1", got)
	}
	exec(t, db, `INSERT INTO peers (id, created_at) VALUES ('B', '2020-01-01 00:00:00')`)
	now = now.Add(29 * time.Second)
	if got := count(); got != 1 {
		t.Errorf("read after 29 seconds: %v devices, want the copy of the first read (1)", got)
	}
	now = now.Add(time.Second)
	if got := count(); got != 2 {
		t.Errorf("read after 30 seconds: %v devices, want 2", got)
	}
}

// On SQLite the stale device sweep compares last contacts as times, in
// any form datetime() reads and as Unix seconds for digits alone, so a
// time written with a T goes once it is older than the threshold and a
// recent number stays (BUGS JB11). Text that is no time compares as text,
// as before.
func TestStaleSweepReadsTimesOfEveryForm(t *testing.T) {
	db := storetest.Migrated(t)
	for id, value := range map[string]string{
		"iso-old":   `strftime('%Y-%m-%dT%H:%M:%SZ', 'now', '-1000 seconds')`,
		"iso-new":   `strftime('%Y-%m-%dT%H:%M:%fZ', 'now', '-100 seconds')`,
		"unix-old":  `strftime('%s', 'now', '-1000 seconds')`,
		"unix-new":  `strftime('%s', 'now', '-100 seconds')`,
		"plain-old": `datetime('now', '-1000 seconds')`,
		"plain-new": `datetime('now', '-100 seconds')`,
		"garbage":   `'garbage'`,
	} {
		exec(t, db, `INSERT INTO peer (id, status_online, last_online) VALUES ('`+id+`', 1, `+value+`)`)
	}
	exec(t, db, `INSERT INTO peer (id, status_online, last_online, created_at) VALUES
		('empty-old', 1, '', datetime('now', '-1000 seconds')), ('empty-new', 1, '', datetime('now', '-100 seconds'))`)
	s := devicegroups.New(devicegroups.Options{DB: db})
	changed, err := s.CleanupStaleOnlinePeers(context.Background(), 500)
	if err != nil {
		t.Fatal(err)
	}
	if changed != 4 {
		t.Errorf("%d devices set offline, want 4", changed)
	}
	var offline []string
	res, err := db.Query(context.Background(), `SELECT id FROM peer WHERE status_online = 0 ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	for res.Next() {
		var id string
		if err := res.Scan(&id); err != nil {
			t.Fatal(err)
		}
		offline = append(offline, id)
	}
	if got := strings.Join(offline, " "); got != "empty-old iso-old plain-old unix-old" {
		t.Errorf("offline after the sweep: %s", got)
	}
}

func TestCleanupStaleOnlinePeersExpiresSharedPeersTable(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		storetest.GoServerMigrate(t, db)
		ctx := context.Background()
		oldTime := db.Pick(`datetime('now', '-600 seconds')`, `NOW() - INTERVAL '600 seconds'`)
		freshTime := db.Pick(`datetime('now', '-10 seconds')`, `NOW() - INTERVAL '10 seconds'`)
		exec(t, db, `INSERT INTO peers (id, uuid, status, last_online) VALUES ('STALE1', 'u1', 'ONLINE', `+oldTime+`), ('LIVE1', 'u2', 'ONLINE', `+freshTime+`)`)

		now := time.Now()
		s := devicegroups.New(devicegroups.Options{DB: db, Now: func() time.Time { return now }})
		s.SyncServerPeers(ctx)
		if _, err := s.CleanupStaleOnlinePeers(ctx, 90); err != nil {
			t.Fatal(err)
		}
		// Advance past serverPeerSyncInterval so SyncServerPeers runs again.
		now = now.Add(time.Minute)
		s.SyncServerPeers(ctx)

		var staleOnline, liveOnline bool
		var staleStatus, liveStatus string
		if err := db.QueryRow(ctx, `SELECT status_online FROM peer WHERE id = 'STALE1'`).Scan(&staleOnline); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(ctx, `SELECT status_online FROM peer WHERE id = 'LIVE1'`).Scan(&liveOnline); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(ctx, `SELECT status FROM peers WHERE id = 'STALE1'`).Scan(&staleStatus); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(ctx, `SELECT status FROM peers WHERE id = 'LIVE1'`).Scan(&liveStatus); err != nil {
			t.Fatal(err)
		}
		if staleOnline || staleStatus != "OFFLINE" {
			t.Fatalf("STALE1 bounced back online: peer.status_online=%v peers.status=%q", staleOnline, staleStatus)
		}
		if !liveOnline || liveStatus != "ONLINE" {
			t.Fatalf("LIVE1 should stay online: peer.status_online=%v peers.status=%q", liveOnline, liveStatus)
		}
	})
}

// A device that was approved and never connected has no time of a last
// contact. It counts as online for as long as one that was just seen, then
// it is offline in both tables and stays so.
func TestADeviceThatNeverConnectsGoesOffline(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		storetest.GoServerMigrate(t, db)
		ctx := context.Background()
		ago := func(seconds string) string {
			return db.Pick(`datetime('now', '-`+seconds+` seconds')`, `NOW() - INTERVAL '`+seconds+` seconds'`)
		}
		none := db.Pick(`''`, `NULL`)
		exec(t, db, `INSERT INTO peers (id, uuid, status, last_online, created_at) VALUES
			('NEW1', 'u1', 'ONLINE', `+none+`, `+ago("100")+`), ('NEVER1', 'u2', 'ONLINE', `+none+`, `+ago("200")+`)`)
		now := time.Now()
		s := devicegroups.New(devicegroups.Options{DB: db, Now: func() time.Time { return now }})
		for range 2 {
			s.SyncServerPeers(ctx)
			if _, err := s.CleanupStaleOnlinePeers(ctx, 90); err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Minute) // past serverPeerSyncInterval
			for id, want := range map[string]string{"NEW1": "true ONLINE", "NEVER1": "false OFFLINE"} {
				var online bool
				var status string
				if err := db.QueryRow(ctx, `SELECT peer.status_online, peers.status FROM peer JOIN peers ON peers.id = peer.id WHERE peer.id = ?`, id).Scan(&online, &status); err != nil {
					t.Fatal(err)
				}
				if got := fmt.Sprint(online, " ", status); got != want {
					t.Errorf("%s is %s, want %s", id, got, want)
				}
			}
		}
	})
}

// A device whose info is the JSON text null is listed like one without.
func TestADeviceWithNullInfoIsListed(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		null := db.Pick(`'null'`, `'"null"'`)
		exec(t, db, `INSERT INTO peer (id, info) VALUES ('dev-null', `+null+`), ('dev-ok', '{"hostname":"ok"}')`)
		peers, err := newService(t, db).AllPeers(context.Background())
		if err != nil || len(peers) != 2 || peers[1].Get("hostname") != "ok" {
			t.Errorf("%d devices, %v", len(peers), err)
		}
	})
}
