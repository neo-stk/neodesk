package db

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// wazuhExec runs a statement on the database under test, written with
// $1 placeholders.
func wazuhExec(t *testing.T, database Database, q string, args ...any) {
	t.Helper()
	var err error
	switch d := database.(type) {
	case *SQLiteDB:
		_, err = d.db.Exec(sqlitePlaceholders(q), args...)
	case *PostgresDB:
		_, err = d.pool.Exec(d.ctx, q, args...)
	}
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func wazuhRow(t *testing.T, database Database, q string, args ...any) string {
	t.Helper()
	var out string
	var err error
	switch d := database.(type) {
	case *SQLiteDB:
		err = d.db.QueryRow(sqlitePlaceholders(q), args...).Scan(&out)
	case *PostgresDB:
		err = d.pool.QueryRow(d.ctx, q, args...).Scan(&out)
	}
	if err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return out
}

// A link of a Wazuh agent belongs to the device row: deleting the device
// ends it and takes the proofs and suggestions naming it, so a new device
// with the same id inherits nothing; a changed id keeps the link and its
// proofs; a device that changes organization loses its links. All of it
// happens in the transaction that changes the device. A database without
// the console's Wazuh tables is left alone.
func TestDeviceLifecycleActsOnWazuhLinks(t *testing.T) {
	panelGroupStores(t, func(t *testing.T, database Database) {
		suffix := strings.NewReplacer("/", "", "_", "").Replace(t.Name())
		if len(suffix) > 20 {
			suffix = suffix[len(suffix)-20:]
		}
		dev := func(n string) string { return "wz" + n + suffix }
		// Without the tables nothing fails
		if err := database.UpsertPeer(&Peer{ID: dev("0"), UUID: "u0" + suffix}); err != nil {
			t.Fatal(err)
		}
		if err := database.DeletePeer(dev("0")); err != nil {
			t.Fatalf("delete without the Wazuh tables: %v", err)
		}
		wazuhExec(t, database, `CREATE TABLE IF NOT EXISTS wazuh_connections (id TEXT PRIMARY KEY, org_id TEXT)`)
		wazuhExec(t, database, `CREATE TABLE IF NOT EXISTS wazuh_agents (connection_id TEXT NOT NULL, agent_id TEXT NOT NULL, org_id TEXT,
			device_id TEXT NOT NULL DEFAULT '', link_kind TEXT NOT NULL DEFAULT '', linked_ms BIGINT NOT NULL DEFAULT 0,
			linked_by TEXT NOT NULL DEFAULT '', registered_device_id TEXT NOT NULL DEFAULT '', reported_device_id TEXT NOT NULL DEFAULT '',
			label_device_id TEXT NOT NULL DEFAULT '', rev BIGINT NOT NULL DEFAULT 1, first_seen_ms BIGINT NOT NULL DEFAULT 0,
			last_seen_ms BIGINT NOT NULL DEFAULT 0, PRIMARY KEY (connection_id, agent_id))`)
		wazuhExec(t, database, `CREATE TABLE IF NOT EXISTS wazuh_link_suggestions (connection_id TEXT NOT NULL, agent_id TEXT NOT NULL,
			device_id TEXT NOT NULL, state TEXT NOT NULL DEFAULT 'open', PRIMARY KEY (connection_id, agent_id, device_id))`)
		wazuhExec(t, database, `CREATE TABLE IF NOT EXISTS wazuh_device_state (
			connection_id TEXT NOT NULL, agent_id TEXT NOT NULL, kind TEXT NOT NULL, device_id TEXT NOT NULL, org_id TEXT,
			PRIMARY KEY (connection_id, agent_id, kind))`)
		// The console's own tables may be there already (a shared test
		// database): rows of this run only, removed afterwards. The
		// connection has no row: its organization reads as NULL
		conn := "wzc" + suffix
		t.Cleanup(func() {
			wazuhExec(t, database, `DELETE FROM wazuh_agents WHERE connection_id = $1`, conn)
			wazuhExec(t, database, `DELETE FROM wazuh_device_state WHERE connection_id = $1`, conn)
			wazuhExec(t, database, `DELETE FROM wazuh_link_suggestions WHERE connection_id = $1`, conn)
		})
		org := &Organization{ID: "o" + suffix, Name: "Org " + suffix, Slug: "o" + strings.ToLower(suffix), Settings: "{}",
			CreatedAt: httpx.TimeOf(time.Now().UTC())}
		if err := database.CreateOrganization(org); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = database.DeleteOrganization(org.ID)
			for _, n := range []string{"0", "1", "2", "3", "9"} {
				_ = database.HardDeletePeer(dev(n))
			}
		})
		for _, n := range []string{"1", "2", "3"} {
			if err := database.UpsertPeer(&Peer{ID: dev(n), UUID: "u" + n + suffix}); err != nil {
				t.Fatal(err)
			}
			wazuhExec(t, database, `INSERT INTO wazuh_agents (connection_id, agent_id, org_id, device_id, link_kind, registered_device_id,
				first_seen_ms, last_seen_ms) VALUES ($1, $2, 'acme', $3, 'registered', $3, 1, 1)`, conn, "00"+n, dev(n))
			for _, kind := range []string{"vulnerabilities", "sca", "inventory"} {
				wazuhExec(t, database, `INSERT INTO wazuh_device_state (connection_id, agent_id, kind, device_id) VALUES ($1, $2, $3, $4)`,
					conn, "00"+n, kind, dev(n))
			}
			wazuhExec(t, database, `INSERT INTO wazuh_link_suggestions (connection_id, agent_id, device_id) VALUES ($1, $2, $3)`, conn, "10"+n, dev(n))
		}
		// Rows that only name a device in a proof: their revision moves
		// too when the device goes or changes its id
		wazuhExec(t, database, `INSERT INTO wazuh_agents (connection_id, agent_id, reported_device_id, first_seen_ms, last_seen_ms)
			VALUES ($1, '004', $2, 1, 1)`, conn, dev("1"))
		wazuhExec(t, database, `INSERT INTO wazuh_agents (connection_id, agent_id, label_device_id, first_seen_ms, last_seen_ms)
			VALUES ($1, '005', $2, 1, 1)`, conn, dev("2"))
		rev := func(agent string) string {
			return wazuhRow(t, database, `SELECT CAST(rev AS TEXT) FROM wazuh_agents WHERE connection_id = $1 AND agent_id = $2`, conn, agent)
		}
		link := func(agent string) string {
			return wazuhRow(t, database, `SELECT device_id || '|' || link_kind || '|' || registered_device_id || '|' || COALESCE(org_id, '')
				FROM wazuh_agents WHERE connection_id = $1 AND agent_id = $2`, conn, agent)
		}
		count := func(q string, args ...any) string { return wazuhRow(t, database, q, args...) }
		countState := func(d string) string {
			return count(`SELECT CAST(COUNT(*) AS TEXT) FROM wazuh_device_state WHERE device_id = $1 AND connection_id = $2`, d, conn)
		}

		// Deleted: the link ends, the proof and the suggestion go
		if err := database.DeletePeer(dev("1")); err != nil {
			t.Fatal(err)
		}
		if got := link("001"); got != "|||" {
			t.Errorf("after delete: %q", got)
		}
		for _, a := range []string{"001", "004"} {
			if rev(a) == "1" {
				t.Errorf("agent %s: the delete left its revision", a)
			}
		}
		if got := count(`SELECT CAST(COUNT(*) AS TEXT) FROM wazuh_link_suggestions WHERE device_id = $1`, dev("1")); got != "0" {
			t.Errorf("suggestions of the deleted device: %s", got)
		}
		if got := countState(dev("1")); got != "0" {
			t.Errorf("state rows after delete: %s", got)
		}
		// Changed id: link, proof and suggestion follow
		if err := database.ChangePeerID(dev("2"), dev("9"), "test"); err != nil {
			t.Fatal(err)
		}
		if got := link("002"); got != dev("9")+"|registered|"+dev("9")+"|acme" {
			t.Errorf("after the id changed: %q", got)
		}
		for _, a := range []string{"002", "005"} {
			if rev(a) == "1" {
				t.Errorf("agent %s: the new id left its revision", a)
			}
		}
		if got := count(`SELECT CAST(COUNT(*) AS TEXT) FROM wazuh_link_suggestions WHERE device_id = $1`, dev("9")); got != "1" {
			t.Errorf("suggestions after the id changed: %s", got)
		}
		if before, after := countState(dev("2")), countState(dev("9")); before != "0" || after != "3" {
			t.Errorf("state rows after rename, old/new: %s/%s", before, after)
		}
		// Kept values of a Wazuh connection and a field of people's
		wazuhExec(t, database, `CREATE TABLE IF NOT EXISTS device_field_defs (id BIGINT PRIMARY KEY, org_id TEXT NOT NULL DEFAULT '',
			field_key TEXT NOT NULL, label TEXT NOT NULL, type TEXT NOT NULL, kept_by TEXT NOT NULL DEFAULT '')`)
		wazuhExec(t, database, `CREATE TABLE IF NOT EXISTS device_field_values (field_id BIGINT NOT NULL, device_id TEXT NOT NULL,
			value TEXT NOT NULL, PRIMARY KEY (field_id, device_id))`)
		if _, ok := database.(*PostgresDB); ok {
			wazuhExec(t, database, `ALTER TABLE device_field_defs ADD COLUMN IF NOT EXISTS kept_by TEXT NOT NULL DEFAULT ''`)
		}
		kept := 970000000 + time.Now().UnixNano()%1000000*2
		people := kept + 1
		t.Cleanup(func() { wazuhExec(t, database, `DELETE FROM device_field_defs WHERE id IN ($1, $2)`, kept, people) })
		wazuhExec(t, database, `INSERT INTO device_field_defs (id, field_key, label, type, kept_by) VALUES ($1, $2, 'Agent', 'text', $3)`,
			kept, "wz_agent_"+suffix, "wazuh:"+conn)
		wazuhExec(t, database, `INSERT INTO device_field_defs (id, field_key, label, type) VALUES ($1, $2, 'Note', 'text')`, people, "wz_note_"+suffix)
		for _, d := range []string{dev("3"), dev("9")} {
			wazuhExec(t, database, `INSERT INTO device_field_values (field_id, device_id, value) VALUES ($1, $2, 'Active'), ($3, $2, 'note')`, kept, d, people)
		}
		values := func(d string) string {
			return wazuhRow(t, database, `SELECT CAST(COUNT(*) AS TEXT) || '/' || CAST(COALESCE(SUM(CASE WHEN field_id = $2 THEN 1 ELSE 0 END), 0) AS TEXT)
				FROM device_field_values WHERE device_id = $1 AND field_id IN ($2, $3)`, d, kept, people)
		}
		// An organization move (in one and out again: a first organization
		// alone ends nothing of the server's, W98): the link ends, the proof
		// stays (the sync may prove it again), the kept value goes
		if err := database.AssignDeviceToOrg(&OrgDevice{OrgID: org.ID, DeviceID: dev("3")}); err != nil {
			t.Fatal(err)
		}
		if err := database.UnassignDeviceFromOrg(org.ID, dev("3")); err != nil {
			t.Fatal(err)
		}
		if got := count(`SELECT CAST(COUNT(*) AS TEXT) FROM wazuh_link_suggestions WHERE device_id = $1 AND state = 'open'`, dev("3")); got != "0" {
			t.Errorf("open suggestions of the moved device: %s", got)
		}
		if got := countState(dev("3")); got != "0" {
			t.Errorf("state rows after an organization move: %s", got)
		}
		if got := values(dev("3")); got != "1/0" {
			t.Errorf("values of the moved device (all/kept): %s", got)
		}
		if got := values(dev("9")); got != "2/1" {
			t.Errorf("values of a device that stayed (all/kept): %s", got)
		}
		if got := link("003"); got != "||"+dev("3")+"|" {
			t.Errorf("after the move: %q", got)
		}
		// Assigning the same organization again changes nothing
		wazuhExec(t, database, `UPDATE wazuh_agents SET device_id = $1, link_kind = 'registered' WHERE connection_id = $2 AND agent_id = '003'`, dev("3"), conn)
		if err := database.AssignDeviceToOrg(&OrgDevice{OrgID: org.ID, DeviceID: dev("3"), Department: "IT"}); err != nil {
			t.Fatal(err)
		}
		if got := link("003"); !strings.HasPrefix(got, dev("3")+"|registered") {
			t.Errorf("a repeated assignment ended the link: %q", got)
		}
		if err := database.UnassignDeviceFromOrg(org.ID, dev("3")); err != nil {
			t.Fatal(err)
		}
		if got := link("003"); !strings.HasPrefix(got, "||") {
			t.Errorf("after leaving the organization: %q", got)
		}
	})
}

// The alerts imported from Wazuh belong to the device row too: a deleted
// device's alerts go (a new device with the id inherits none), a changed
// id is followed, and a device that changes organization loses the
// alerts of organizations' connections while those of server-wide
// connections take its new organization, or none when it leaves.
func TestDeviceLifecycleActsOnWazuhAlerts(t *testing.T) {
	panelGroupStores(t, func(t *testing.T, database Database) {
		suffix := strings.NewReplacer("/", "", "_", "").Replace(t.Name())
		if len(suffix) > 20 {
			suffix = suffix[len(suffix)-20:]
		}
		dev := func(n string) string { return "wa" + n + suffix }
		wazuhExec(t, database, `CREATE TABLE IF NOT EXISTS wazuh_agents (connection_id TEXT NOT NULL, agent_id TEXT NOT NULL, org_id TEXT,
			device_id TEXT NOT NULL DEFAULT '', link_kind TEXT NOT NULL DEFAULT '', linked_ms BIGINT NOT NULL DEFAULT 0,
			linked_by TEXT NOT NULL DEFAULT '', registered_device_id TEXT NOT NULL DEFAULT '', reported_device_id TEXT NOT NULL DEFAULT '',
			label_device_id TEXT NOT NULL DEFAULT '', rev BIGINT NOT NULL DEFAULT 1, first_seen_ms BIGINT NOT NULL DEFAULT 0,
			last_seen_ms BIGINT NOT NULL DEFAULT 0, PRIMARY KEY (connection_id, agent_id))`)
		wazuhExec(t, database, `CREATE TABLE IF NOT EXISTS wazuh_link_suggestions (connection_id TEXT NOT NULL, agent_id TEXT NOT NULL,
			device_id TEXT NOT NULL, state TEXT NOT NULL DEFAULT 'open', PRIMARY KEY (connection_id, agent_id, device_id))`)
		wazuhExec(t, database, `CREATE TABLE IF NOT EXISTS wazuh_alerts (connection_id TEXT NOT NULL, manager TEXT NOT NULL, alert_id TEXT NOT NULL,
			time_ms BIGINT NOT NULL, first_ms BIGINT NOT NULL, last_ms BIGINT NOT NULL, imported_ms BIGINT NOT NULL, level INTEGER NOT NULL,
			device_id TEXT NOT NULL DEFAULT '', org_id TEXT, org_scope INTEGER NOT NULL DEFAULT 0)`)
		conn := "wza" + suffix
		t.Cleanup(func() { wazuhExec(t, database, `DELETE FROM wazuh_alerts WHERE connection_id = $1`, conn) })
		org := &Organization{ID: "oa" + suffix, Name: "Org a " + suffix, Slug: "oa" + strings.ToLower(suffix), Settings: "{}",
			CreatedAt: httpx.TimeOf(time.Now().UTC())}
		if err := database.CreateOrganization(org); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = database.DeleteOrganization(org.ID)
			for _, n := range []string{"1", "2", "3", "9"} {
				_ = database.HardDeletePeer(dev(n))
			}
		})
		alert := func(id, device string, orgScope int, orgID any) {
			wazuhExec(t, database, `INSERT INTO wazuh_alerts (connection_id, manager, alert_id, time_ms, first_ms, last_ms, imported_ms, level,
				device_id, org_id, org_scope) VALUES ($1, 'm', $2, 1, 1, 1, 1, 10, $3, $4, $5)`, conn, id, device, orgID, orgScope)
		}
		rows := func(device string) string {
			return wazuhRow(t, database, `SELECT CAST(COUNT(*) AS TEXT) || '/' || COALESCE(MAX(org_id), '-') FROM wazuh_alerts
				WHERE connection_id = $1 AND device_id = $2`, conn, device)
		}
		for _, n := range []string{"1", "2", "3"} {
			if err := database.UpsertPeer(&Peer{ID: dev(n), UUID: "ua" + n + suffix}); err != nil {
				t.Fatal(err)
			}
		}
		alert("1.1", dev("1"), 0, nil)
		alert("2.1", dev("2"), 0, nil)
		alert("3.1", dev("3"), 1, "old-org")
		alert("3.2", dev("3"), 0, nil)
		// Deleted: its alerts go; a new device with the id inherits none
		if err := database.DeletePeer(dev("1")); err != nil {
			t.Fatal(err)
		}
		if got := rows(dev("1")); got != "0/-" {
			t.Errorf("after delete: %s", got)
		}
		// Changed id: its alerts follow
		if err := database.ChangePeerID(dev("2"), dev("9"), "test"); err != nil {
			t.Fatal(err)
		}
		if got := rows(dev("9")); got != "1/-" {
			t.Errorf("after the id changed: %s (old id %s)", got, rows(dev("2")))
		}
		// A first organization: the server-wide alert takes it (W98)
		if err := database.AssignDeviceToOrg(&OrgDevice{OrgID: org.ID, DeviceID: dev("3")}); err != nil {
			t.Fatal(err)
		}
		if got := wazuhRow(t, database, `SELECT COALESCE(org_id, '-') FROM wazuh_alerts WHERE connection_id = $1 AND device_id = $2 AND org_scope = 0`,
			conn, dev("3")); got != org.ID {
			t.Errorf("the server-wide alert after the first organization: %s", got)
		}
		if err := database.UnassignDeviceFromOrg(org.ID, dev("3")); err != nil {
			t.Fatal(err)
		}
		if got := rows(dev("3")); got != "1/-" {
			t.Errorf("after leaving the organization: %s", got)
		}
	})
}

// A Wazuh agent install that still waits or runs belongs to the device
// row, its id, its signing key and its organization: deleting the
// device, changing its id, its key or its organization ends it in the
// same transaction (W74). The sealed key goes, a command still waiting
// for the device is cancelled, the job fails with the reason, and the
// registration is noted for removal with its whole identity (without a
// registration time: for the admin); an install that ended is left as it
// is.
func TestDeviceLifecycleEndsWazuhInstalls(t *testing.T) {
	panelGroupStores(t, func(t *testing.T, database Database) {
		suffix := strings.NewReplacer("/", "", "_", "").Replace(t.Name())
		if len(suffix) > 20 {
			suffix = suffix[len(suffix)-20:]
		}
		dev := func(n string) string { return "wi" + n + suffix }
		conn := "wzc_i" + suffix
		for _, q := range []string{
			`CREATE TABLE IF NOT EXISTS wazuh_agent_jobs (connection_id TEXT NOT NULL, device_id TEXT NOT NULL, org_id TEXT, state TEXT NOT NULL,
				code TEXT NOT NULL DEFAULT '', message TEXT NOT NULL DEFAULT '', agent_id TEXT NOT NULL DEFAULT '', agent_name TEXT NOT NULL DEFAULT '',
				registered_ms BIGINT NOT NULL DEFAULT 0, conn_gen BIGINT NOT NULL DEFAULT 0, manager TEXT NOT NULL DEFAULT '', run_id BIGINT NOT NULL DEFAULT 0,
				fresh INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (connection_id, device_id))`,
			`CREATE TABLE IF NOT EXISTS wazuh_enrolments (connection_id TEXT NOT NULL, device_id TEXT NOT NULL, key_sealed TEXT NOT NULL,
				PRIMARY KEY (connection_id, device_id))`,
			`CREATE TABLE IF NOT EXISTS wazuh_registrations (connection_id TEXT NOT NULL, agent_id TEXT NOT NULL, device_id TEXT NOT NULL,
				PRIMARY KEY (connection_id, agent_id))`,
			`CREATE TABLE IF NOT EXISTS wazuh_removals (connection_id TEXT NOT NULL, agent_id TEXT NOT NULL, registered_ms BIGINT NOT NULL, org_id TEXT,
				agent_name TEXT NOT NULL DEFAULT '', conn_gen BIGINT NOT NULL DEFAULT 0, manager TEXT NOT NULL DEFAULT '', device_id TEXT NOT NULL DEFAULT '',
				reason TEXT NOT NULL DEFAULT '', manual INTEGER NOT NULL DEFAULT 0, created_ms BIGINT NOT NULL DEFAULT 0,
				PRIMARY KEY (connection_id, agent_id, registered_ms, agent_name))`,
		} {
			wazuhExec(t, database, q)
		}
		org := &Organization{ID: "wio" + suffix, Name: "WI", Slug: "wio" + suffix, Settings: "{}", CreatedAt: httpx.TimeOf(time.Now().UTC())}
		if err := database.CreateOrganization(org); err != nil {
			t.Fatal(err)
		}
		run := int64(7000)
		install := func(d, agent, state string, fresh int, at ...int64) {
			if err := database.UpsertPeer(&Peer{ID: d, UUID: "u" + d, PK: []byte("old key of " + d)}); err != nil {
				t.Fatal(err)
			}
			registered := int64(1700)
			if len(at) > 0 {
				registered = at[0]
			}
			run++
			wazuhExec(t, database, `INSERT INTO device_telemetry_commands (id, device_id, command, args, status, expires_at) VALUES ($1, $2, 'fleet.run', '{}', 'pending', CURRENT_TIMESTAMP)`, run+2000, d)
			wazuhExec(t, database, `INSERT INTO fleet_task_runs (id, task_id, device_id, command_id, status) VALUES ($1, 1, $2, $3, 'pending')`, run, d, run+2000)
			wazuhExec(t, database, `INSERT INTO wazuh_agent_jobs (connection_id, device_id, state, agent_id, agent_name, registered_ms, conn_gen, manager, run_id, fresh)
				VALUES ($1, $2, $3, $4, $5, $6, 3, 'cluster-a', $7, $8)`, conn, d, state, agent, "n"+agent, registered, run, fresh)
			wazuhExec(t, database, `INSERT INTO wazuh_enrolments (connection_id, device_id, key_sealed) VALUES ($1, $2, 's1:sealed')`, conn, d)
			wazuhExec(t, database, `INSERT INTO wazuh_registrations (connection_id, agent_id, device_id) VALUES ($1, $2, $3)`, conn, agent, d)
		}
		state := func(d string) string {
			return wazuhRow(t, database, `SELECT state || '|' || code FROM wazuh_agent_jobs WHERE connection_id = $1 AND device_id = $2`, conn, d)
		}
		count := func(q string, args ...any) string {
			return wazuhRow(t, database, `SELECT CAST(COUNT(*) AS TEXT) FROM `+q, args...)
		}
		removal := func(agent string) string {
			return count(`wazuh_removals WHERE connection_id = $1 AND agent_id = $2 AND registered_ms = 1700 AND agent_name = $3 AND conn_gen = 3
				AND manager = 'cluster-a' AND manual = 0`, conn, agent, "n"+agent)
		}
		command := func(d string) string {
			return wazuhRow(t, database, `SELECT c.status FROM device_telemetry_commands c JOIN fleet_task_runs r ON r.command_id = c.id WHERE r.device_id = $1`, d)
		}
		install(dev("1"), "101", "installing", 1)
		install(dev("2"), "102", "registered", 1)
		install(dev("3"), "103", "installing", 1)
		install(dev("4"), "104", "installed", 1)
		install(dev("5"), "105", "installing", 0)
		install(dev("6"), "106", "installing", 1)
		install(dev("7"), "107", "registered", 1, 0)

		// A replaced signing key: the key was sealed for the old one
		if err := database.SetPeerKey(dev("6"), []byte("new key")); err != nil {
			t.Fatal(err)
		}
		if p, err := database.GetPeer(dev("6")); err != nil || p == nil || string(p.PK) != "new key" {
			t.Fatalf("the key: %v", err)
		}
		if got := state(dev("6")); got != "failed|device_rekeyed" || removal("106") != "1" || count(`wazuh_enrolments WHERE device_id = $1`, dev("6")) != "0" ||
			command(dev("6")) != "cancelled" {
			t.Errorf("re-keyed: %q, command %s", got, command(dev("6")))
		}
		// A registration without its time is listed for the admin, never
		// queued for a delete
		if err := database.SetPeerKey(dev("7"), []byte("new key")); err != nil {
			t.Fatal(err)
		}
		if count(`wazuh_removals WHERE agent_id = '107' AND manual = 1`) != "1" || count(`wazuh_removals WHERE agent_id = '107' AND manual = 0`) != "0" {
			t.Error("a registration without its time was queued for a delete")
		}

		if err := database.DeletePeer(dev("1")); err != nil {
			t.Fatal(err)
		}
		if got := state(dev("1")); got != "failed|device_deleted" || command(dev("1")) != "cancelled" {
			t.Errorf("deleted: %q, command %s", got, command(dev("1")))
		}
		if count(`wazuh_enrolments WHERE device_id = $1`, dev("1")) != "0" || removal("101") != "1" ||
			count(`wazuh_registrations WHERE device_id = $1`, dev("1")) != "0" {
			t.Error("the deleted device's key, removal or registration")
		}
		if err := database.ChangePeerID(dev("2"), dev("8"), "test"); err != nil {
			t.Fatal(err)
		}
		if got := state(dev("8")); got != "failed|device_changed" || count(`wazuh_enrolments WHERE device_id IN ($1, $2)`, dev("2"), dev("8")) != "0" ||
			removal("102") != "1" || count(`wazuh_registrations WHERE device_id = $1`, dev("8")) != "1" {
			t.Errorf("renamed: %q", got)
		}
		if err := database.AssignDeviceToOrg(&OrgDevice{OrgID: org.ID, DeviceID: dev("3")}); err != nil {
			t.Fatal(err)
		}
		if err := database.UnassignDeviceFromOrg(org.ID, dev("3")); err != nil {
			t.Fatal(err)
		}
		if got := state(dev("3")); got != "failed|device_moved" || removal("103") != "1" || count(`wazuh_enrolments WHERE device_id = $1`, dev("3")) != "0" {
			t.Errorf("moved: %q", got)
		}
		// An install that reused an earlier registration ends, and leaves
		// that agent in Wazuh
		if err := database.DeletePeer(dev("5")); err != nil {
			t.Fatal(err)
		}
		if got := state(dev("5")); got != "failed|device_deleted" || removal("105") != "0" {
			t.Errorf("a reused registration: %q, removal %s", got, removal("105"))
		}
		// An install that ended stays as it is, also when the device moves
		if err := database.AssignDeviceToOrg(&OrgDevice{OrgID: org.ID, DeviceID: dev("4")}); err != nil {
			t.Fatal(err)
		}
		if got := state(dev("4")); got != "installed|" || removal("104") != "0" || command(dev("4")) != "pending" {
			t.Errorf("an ended install: %q", got)
		}
	})
}

// Deleting a device notes for removal from Wazuh the agents NeoDesk
// manages on it (registered for it, reported by it within 26 hours,
// adopted there), on the connections whose rollout isn't off, removes
// agents with their devices and had the device in scope. It never touches
// an agent of a rollout that is off, of a device outside the rollout's
// scope, or one NeoDesk doesn't manage (a person's link, a stale report).
// The adoptions of the device go, and follow a changed id.
func TestDeletingADeviceRemovesItsAgentsWhenTheRolloutSaysSo(t *testing.T) {
	panelGroupStores(t, func(t *testing.T, database Database) {
		suffix := strings.NewReplacer("/", "", "_", "").Replace(t.Name())
		if len(suffix) > 20 {
			suffix = suffix[len(suffix)-20:]
		}
		dev := func(n string) string { return "wr" + n + suffix }
		on, off, idle := "wzc_on"+suffix, "wzc_off"+suffix, "wzc_idle"+suffix
		_, pg := database.(*PostgresDB)
		for _, q := range []string{
			`CREATE TABLE IF NOT EXISTS wazuh_connections (id TEXT PRIMARY KEY, org_id TEXT)`,
			`CREATE TABLE IF NOT EXISTS wazuh_agents (connection_id TEXT NOT NULL, agent_id TEXT NOT NULL, org_id TEXT,
				device_id TEXT NOT NULL DEFAULT '', link_kind TEXT NOT NULL DEFAULT '', linked_ms BIGINT NOT NULL DEFAULT 0,
				linked_by TEXT NOT NULL DEFAULT '', registered_device_id TEXT NOT NULL DEFAULT '', reported_device_id TEXT NOT NULL DEFAULT '',
				label_device_id TEXT NOT NULL DEFAULT '', rev BIGINT NOT NULL DEFAULT 1, first_seen_ms BIGINT NOT NULL DEFAULT 0,
				last_seen_ms BIGINT NOT NULL DEFAULT 0, PRIMARY KEY (connection_id, agent_id))`,
			`CREATE TABLE IF NOT EXISTS wazuh_rollouts (connection_id TEXT PRIMARY KEY, remove_on_delete INTEGER NOT NULL DEFAULT 0)`,
			`CREATE TABLE IF NOT EXISTS wazuh_rollout_devices (connection_id TEXT NOT NULL, device_id TEXT NOT NULL, state TEXT NOT NULL DEFAULT '',
				PRIMARY KEY (connection_id, device_id))`,
			`CREATE TABLE IF NOT EXISTS wazuh_adoptions (connection_id TEXT NOT NULL, agent_id TEXT NOT NULL, device_id TEXT NOT NULL,
				PRIMARY KEY (connection_id, agent_id))`,
			`CREATE TABLE IF NOT EXISTS wazuh_removals (connection_id TEXT NOT NULL, agent_id TEXT NOT NULL, registered_ms BIGINT NOT NULL, org_id TEXT,
				agent_name TEXT NOT NULL DEFAULT '', conn_gen BIGINT NOT NULL DEFAULT 0, manager TEXT NOT NULL DEFAULT '', device_id TEXT NOT NULL DEFAULT '',
				reason TEXT NOT NULL DEFAULT '', manual INTEGER NOT NULL DEFAULT 0, created_ms BIGINT NOT NULL DEFAULT 0,
				PRIMARY KEY (connection_id, agent_id, registered_ms, agent_name))`,
		} {
			wazuhExec(t, database, q)
		}
		// The columns this statement reads, also on a test database
		// another test made the tables of
		for _, c := range [][2]string{{"wazuh_connections", "inventory_gen BIGINT NOT NULL DEFAULT 1"},
			{"wazuh_connections", "cluster_name TEXT NOT NULL DEFAULT ''"}, {"wazuh_agents", "name TEXT NOT NULL DEFAULT ''"},
			{"wazuh_agents", "registered_ms BIGINT NOT NULL DEFAULT 0"}, {"wazuh_agents", "gone_ms BIGINT NOT NULL DEFAULT 0"},
			{"wazuh_rollouts", "state TEXT NOT NULL DEFAULT 'running'"}, {"wazuh_adoptions", "registered_ms BIGINT NOT NULL DEFAULT 0"}, {"wazuh_adoptions", "pending INTEGER NOT NULL DEFAULT 0"},
			{"wazuh_adoptions", "device_key TEXT NOT NULL DEFAULT ''"}, {"wazuh_rollout_devices", "reason TEXT NOT NULL DEFAULT ''"}} {
			if pg {
				wazuhExec(t, database, `ALTER TABLE `+c[0]+` ADD COLUMN IF NOT EXISTS `+c[1])
			} else if _, err := database.(*SQLiteDB).db.Exec(`ALTER TABLE ` + c[0] + ` ADD COLUMN ` + c[1]); err != nil &&
				!strings.Contains(err.Error(), "duplicate column") {
				t.Fatal(err)
			}
		}
		wazuhExec(t, database, `INSERT INTO wazuh_connections (id, inventory_gen, cluster_name) VALUES ($1, 4, 'cluster-a'), ($2, 1, 'cluster-b'),
			($3, 1, 'cluster-c')`, on, off, idle)
		wazuhExec(t, database, `INSERT INTO wazuh_rollouts (connection_id, remove_on_delete, state) VALUES ($1, 1, 'running'), ($2, 0, 'running'),
			($3, 1, 'off')`, on, off, idle)
		agent := func(conn, id, d, registered, reported string) {
			wazuhExec(t, database, `INSERT INTO wazuh_agents (connection_id, agent_id, name, registered_ms, device_id, link_kind, registered_device_id,
				reported_device_id) VALUES ($1, $2, $3, 1700, $4, 'manual', $5, $6)`, conn, id, "n"+id, d, registered, reported)
		}
		inScope := func(conn, d, state string) {
			wazuhExec(t, database, `INSERT INTO wazuh_rollout_devices (connection_id, device_id, state) VALUES ($1, $2, $3)`, conn, d, state)
		}
		report := func(d string, hours int) {
			at := fmt.Sprintf("datetime('now', '-%d hours')", hours)
			if pg {
				at = fmt.Sprintf("NOW() - INTERVAL '%d hours'", hours)
			}
			wazuhExec(t, database, `INSERT INTO device_telemetry_snapshots (device_id, kind, payload, received_at) VALUES ($1, 'wazuh_agent', '{}', `+at+`)`, d)
		}
		for _, n := range []string{"1", "2", "3", "4", "5", "6", "7", "8", "a", "b"} {
			if err := database.UpsertPeer(&Peer{ID: dev(n), UUID: "u" + dev(n)}); err != nil {
				t.Fatal(err)
			}
		}
		// Noted: registered, adopted, reported an hour ago
		agent(on, "101", dev("1"), dev("1"), "")
		inScope(on, dev("1"), "connected")
		agent(on, "102", dev("2"), "", "")
		inScope(on, dev("2"), "connected")
		wazuhExec(t, database, `INSERT INTO wazuh_adoptions (connection_id, agent_id, device_id, registered_ms, device_key) VALUES ($1, '102', $2, 1700, $4),
			($1, '104', $3, 1700, '')`, on, dev("2"), dev("4"), "u"+dev("2")+"|2026-12-01")
		// Noted too: a device that never confirmed the agent's removal
		agent(on, "110", dev("a"), dev("a"), "")
		inScope(on, dev("a"), "not_in_scope")
		wazuhExec(t, database, `UPDATE wazuh_rollout_devices SET reason = 'removal_failed' WHERE device_id = $1`, dev("a"))
		agent(on, "107", dev("7"), "", dev("7"))
		inScope(on, dev("7"), "connected")
		report(dev("7"), 1)
		// Not noted: a rollout that doesn't remove agents, a rollout that
		// is off, a person's link to an agent NeoDesk doesn't manage, a
		// device outside the rollout's scope, a report of 30 hours ago, an
		// adoption by an earlier install of the device
		agent(off, "201", dev("1"), dev("1"), "")
		inScope(off, dev("1"), "connected")
		agent(idle, "301", dev("1"), dev("1"), "")
		inScope(idle, dev("1"), "connected")
		agent(on, "103", dev("3"), "", "")
		inScope(on, dev("3"), "unmanaged")
		agent(on, "105", dev("5"), dev("5"), "")
		inScope(on, dev("5"), "not_in_scope")
		agent(on, "106", dev("6"), dev("6"), "")
		agent(on, "108", dev("8"), "", dev("8"))
		inScope(on, dev("8"), "connected")
		report(dev("8"), 30)
		agent(on, "111", dev("b"), "", "")
		inScope(on, dev("b"), "connected")
		wazuhExec(t, database, `INSERT INTO wazuh_adoptions (connection_id, agent_id, device_id, registered_ms, device_key)
			VALUES ($1, '111', $2, 1700, $3)`, on, dev("b"), "earlier-u"+dev("b")+"|2026-12-01")
		// One of them for good: the adoption is read before the row goes
		if err := database.HardDeletePeer(dev("2")); err != nil {
			t.Fatal(err)
		}
		for _, n := range []string{"1", "3", "5", "6", "7", "8", "a", "b"} {
			if err := database.DeletePeer(dev(n)); err != nil {
				t.Fatal(err)
			}
		}
		noted := wazuhRow(t, database, `SELECT COALESCE(STRING_AGG(agent_id || ':' || conn_gen || ':' || manager || ':' || agent_name || ':' || manual, ','), '')
			FROM (SELECT * FROM wazuh_removals WHERE connection_id IN ($1, $2, $3) AND reason = 'device_deleted' ORDER BY agent_id) r`, on, off, idle)
		if noted != "101:4:cluster-a:n101:0,102:4:cluster-a:n102:0,107:4:cluster-a:n107:0,110:4:cluster-a:n110:0" {
			t.Errorf("noted for removal: %q", noted)
		}
		if got := wazuhRow(t, database, `SELECT CAST(COUNT(*) AS TEXT) FROM wazuh_adoptions WHERE device_id = $1`, dev("2")); got != "0" {
			t.Errorf("the deleted device's adoptions: %s", got)
		}
		if err := database.ChangePeerID(dev("4"), dev("9"), "test"); err != nil {
			t.Fatal(err)
		}
		if got := wazuhRow(t, database, `SELECT device_id FROM wazuh_adoptions WHERE agent_id = '104' AND connection_id = $1`, on); got != dev("9") {
			t.Errorf("the adoption after the id changed: %s", got)
		}
	})
}

// A device held by two organizations: joining the second ends nothing
// of the first's connection; leaving the second ends only the second's.
func TestADeviceOfTwoOrganizationsKeepsEachOnesLinks(t *testing.T) {
	panelGroupStores(t, func(t *testing.T, database Database) {
		suffix := strings.NewReplacer("/", "", "_", "").Replace(t.Name())
		if len(suffix) > 20 {
			suffix = suffix[len(suffix)-20:]
		}
		d, orgA, orgB := "wt1"+suffix, "wta"+suffix, "wtb"+suffix
		connA, connB := "wzc_ta"+suffix, "wzc_tb"+suffix
		for _, q := range []string{
			`CREATE TABLE IF NOT EXISTS wazuh_connections (id TEXT PRIMARY KEY, org_id TEXT)`,
			`CREATE TABLE IF NOT EXISTS wazuh_agents (connection_id TEXT NOT NULL, agent_id TEXT NOT NULL, org_id TEXT,
				device_id TEXT NOT NULL DEFAULT '', link_kind TEXT NOT NULL DEFAULT '', linked_ms BIGINT NOT NULL DEFAULT 0,
				linked_by TEXT NOT NULL DEFAULT '', registered_device_id TEXT NOT NULL DEFAULT '', reported_device_id TEXT NOT NULL DEFAULT '',
				label_device_id TEXT NOT NULL DEFAULT '', rev BIGINT NOT NULL DEFAULT 1, first_seen_ms BIGINT NOT NULL DEFAULT 0,
				last_seen_ms BIGINT NOT NULL DEFAULT 0, PRIMARY KEY (connection_id, agent_id))`,
		} {
			wazuhExec(t, database, q)
		}
		for _, o := range []string{orgA, orgB} {
			if err := database.CreateOrganization(&Organization{ID: o, Name: o, Slug: o, Settings: "{}", CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
				t.Fatal(err)
			}
		}
		if err := database.UpsertPeer(&Peer{ID: d, UUID: "u" + d}); err != nil {
			t.Fatal(err)
		}
		if err := database.AssignDeviceToOrg(&OrgDevice{OrgID: orgA, DeviceID: d}); err != nil {
			t.Fatal(err)
		}
		wazuhExec(t, database, `INSERT INTO wazuh_connections (id, org_id) VALUES ($1, $2), ($3, $4)`, connA, orgA, connB, orgB)
		wazuhExec(t, database, `INSERT INTO wazuh_agents (connection_id, agent_id, org_id, device_id, link_kind) VALUES
			($1, '001', $2, $3, 'registered'), ($4, '001', $5, $3, 'registered')`, connA, orgA, d, connB, orgB)
		t.Cleanup(func() {
			wazuhExec(t, database, `DELETE FROM wazuh_agents WHERE connection_id IN ($1, $2)`, connA, connB)
			wazuhExec(t, database, `DELETE FROM wazuh_connections WHERE id IN ($1, $2)`, connA, connB)
		})
		linked := func(conn string) string {
			return wazuhRow(t, database, `SELECT device_id FROM wazuh_agents WHERE connection_id = $1`, conn)
		}
		if err := database.AssignDeviceToOrg(&OrgDevice{OrgID: orgB, DeviceID: d}); err != nil {
			t.Fatal(err)
		}
		if linked(connA) != d || linked(connB) != d {
			t.Fatalf("joining a second organization ended links: %q %q", linked(connA), linked(connB))
		}
		if err := database.UnassignDeviceFromOrg(orgB, d); err != nil {
			t.Fatal(err)
		}
		if linked(connA) != d || linked(connB) != "" {
			t.Errorf("leaving the second organization: first %q, second %q", linked(connA), linked(connB))
		}
		if err := database.UnassignDeviceFromOrg(orgA, d); err != nil {
			t.Fatal(err)
		}
		if linked(connA) != "" {
			t.Errorf("leaving the last organization kept the link %q", linked(connA))
		}
	})
}

// A connection of the server fits every device: its link stays when the
// device gets its first organization, and takes that organization (W98).
func TestAServerLinkStaysWhenADeviceGetsItsFirstOrganization(t *testing.T) {
	panelGroupStores(t, func(t *testing.T, database Database) {
		suffix := strings.NewReplacer("/", "", "_", "").Replace(t.Name())
		if len(suffix) > 20 {
			suffix = suffix[len(suffix)-20:]
		}
		d, org, conn := "wf1"+suffix, "wfo"+suffix, "wzc_f"+suffix
		for _, q := range []string{
			`CREATE TABLE IF NOT EXISTS wazuh_connections (id TEXT PRIMARY KEY, org_id TEXT)`,
			`CREATE TABLE IF NOT EXISTS wazuh_agents (connection_id TEXT NOT NULL, agent_id TEXT NOT NULL, org_id TEXT,
				device_id TEXT NOT NULL DEFAULT '', link_kind TEXT NOT NULL DEFAULT '', linked_ms BIGINT NOT NULL DEFAULT 0,
				linked_by TEXT NOT NULL DEFAULT '', registered_device_id TEXT NOT NULL DEFAULT '', reported_device_id TEXT NOT NULL DEFAULT '',
				label_device_id TEXT NOT NULL DEFAULT '', rev BIGINT NOT NULL DEFAULT 1, first_seen_ms BIGINT NOT NULL DEFAULT 0,
				last_seen_ms BIGINT NOT NULL DEFAULT 0, PRIMARY KEY (connection_id, agent_id))`,
		} {
			wazuhExec(t, database, q)
		}
		if err := database.CreateOrganization(&Organization{ID: org, Name: org, Slug: org, Settings: "{}", CreatedAt: httpx.TimeOf(time.Now().UTC())}); err != nil {
			t.Fatal(err)
		}
		if err := database.UpsertPeer(&Peer{ID: d, UUID: "u" + d}); err != nil {
			t.Fatal(err)
		}
		wazuhExec(t, database, `INSERT INTO wazuh_connections (id, org_id) VALUES ($1, NULL)`, conn)
		wazuhExec(t, database, `INSERT INTO wazuh_agents (connection_id, agent_id, device_id, link_kind) VALUES ($1, '005', $2, 'confirmed')`, conn, d)
		t.Cleanup(func() {
			wazuhExec(t, database, `DELETE FROM wazuh_agents WHERE connection_id = $1`, conn)
			wazuhExec(t, database, `DELETE FROM wazuh_connections WHERE id = $1`, conn)
		})
		if err := database.AssignDeviceToOrg(&OrgDevice{OrgID: org, DeviceID: d}); err != nil {
			t.Fatal(err)
		}
		if got := wazuhRow(t, database, `SELECT device_id || '|' || COALESCE(org_id, '') FROM wazuh_agents WHERE connection_id = $1`, conn); got != d+"|"+org {
			t.Errorf("the server connection's link after the device's first organization: %q", got)
		}
	})
}

// A device that moves to another organization leaves the rows it had in
// the old one's rollouts and adoptions, and an upgrade under way no
// longer names it; a device that stays keeps them.
func TestDeviceMoveEndsWazuhRolloutRows(t *testing.T) {
	panelGroupStores(t, func(t *testing.T, database Database) {
		suffix := strings.NewReplacer("/", "", "_", "").Replace(t.Name())
		if len(suffix) > 20 {
			suffix = suffix[len(suffix)-20:]
		}
		moved, stays, conn := "wm1"+suffix, "wm2"+suffix, "wzc_m"+suffix
		for _, q := range []string{
			`CREATE TABLE IF NOT EXISTS wazuh_connections (id TEXT PRIMARY KEY, org_id TEXT)`,
			`CREATE TABLE IF NOT EXISTS wazuh_rollout_devices (connection_id TEXT NOT NULL, device_id TEXT NOT NULL, state TEXT NOT NULL DEFAULT '',
				PRIMARY KEY (connection_id, device_id))`,
			`CREATE TABLE IF NOT EXISTS wazuh_adoptions (connection_id TEXT NOT NULL, agent_id TEXT NOT NULL, device_id TEXT NOT NULL,
				PRIMARY KEY (connection_id, agent_id))`,
			`CREATE TABLE IF NOT EXISTS wazuh_upgrades (connection_id TEXT NOT NULL, agent_id TEXT NOT NULL, device_id TEXT NOT NULL DEFAULT '',
				org_id TEXT, state TEXT NOT NULL DEFAULT '', PRIMARY KEY (connection_id, agent_id))`,
		} {
			wazuhExec(t, database, q)
		}
		org := &Organization{ID: "wmo" + suffix, Name: "WM", Slug: "wmo" + suffix, Settings: "{}", CreatedAt: httpx.TimeOf(time.Now().UTC())}
		if err := database.CreateOrganization(org); err != nil {
			t.Fatal(err)
		}
		wazuhExec(t, database, `INSERT INTO wazuh_connections (id, org_id) VALUES ($1, NULL)`, conn)
		for i, d := range []string{moved, stays} {
			if err := database.UpsertPeer(&Peer{ID: d, UUID: "u" + d}); err != nil {
				t.Fatal(err)
			}
			if err := database.AssignDeviceToOrg(&OrgDevice{OrgID: org.ID, DeviceID: d}); err != nil {
				t.Fatal(err)
			}
			agent := fmt.Sprintf("00%d", i+1)
			wazuhExec(t, database, `INSERT INTO wazuh_rollout_devices (connection_id, device_id, state) VALUES ($1, $2, 'connected')`, conn, d)
			wazuhExec(t, database, `INSERT INTO wazuh_adoptions (connection_id, agent_id, device_id) VALUES ($1, $2, $3)`, conn, agent, d)
			wazuhExec(t, database, `INSERT INTO wazuh_upgrades (connection_id, agent_id, device_id, org_id, state) VALUES ($1, $2, $3, 'old', 'queued')`, conn, agent, d)
		}
		t.Cleanup(func() {
			for _, q := range []string{`DELETE FROM wazuh_rollout_devices WHERE connection_id = $1`, `DELETE FROM wazuh_adoptions WHERE connection_id = $1`,
				`DELETE FROM wazuh_upgrades WHERE connection_id = $1`, `DELETE FROM wazuh_connections WHERE id = $1`} {
				wazuhExec(t, database, q, conn)
			}
		})
		// Both devices are the organization's before their rows are made (a
		// first organization ends nothing, W98); the moved one then leaves
		// its last organization
		if err := database.UnassignDeviceFromOrg(org.ID, moved); err != nil {
			t.Fatal(err)
		}
		rows := func(d string) string {
			return wazuhRow(t, database, `SELECT CAST((SELECT COUNT(*) FROM wazuh_rollout_devices WHERE device_id = $1) AS TEXT) || '/' ||
				CAST((SELECT COUNT(*) FROM wazuh_adoptions WHERE device_id = $1) AS TEXT) || '/' ||
				CAST((SELECT COUNT(*) FROM wazuh_upgrades WHERE device_id = $1) AS TEXT)`, d)
		}
		if got := rows(moved); got != "0/0/0" {
			t.Errorf("rollout, adoption and upgrade rows of the moved device: %s", got)
		}
		if got := rows(stays); got != "1/1/1" {
			t.Errorf("rows of the device that stayed: %s", got)
		}
		if got := wazuhRow(t, database, `SELECT COALESCE(org_id, '') FROM wazuh_upgrades WHERE connection_id = $1 AND agent_id = '001'`, conn); got != "" {
			t.Errorf("the moved device's upgrade keeps the old organization: %q", got)
		}
	})
}

// A device that leaves one of its two organizations loses its place in the
// rollout, the adoptions and the upgrade device of that organization's
// connection; the other organization's connection keeps them.
func TestLeavingOneOrganizationEndsItsRolloutRows(t *testing.T) {
	panelGroupStores(t, func(t *testing.T, database Database) {
		suffix := strings.NewReplacer("/", "", "_", "").Replace(t.Name())
		if len(suffix) > 20 {
			suffix = suffix[len(suffix)-20:]
		}
		d := "wl1" + suffix
		for _, q := range []string{
			`CREATE TABLE IF NOT EXISTS wazuh_connections (id TEXT PRIMARY KEY, org_id TEXT)`,
			`CREATE TABLE IF NOT EXISTS wazuh_rollout_devices (connection_id TEXT NOT NULL, device_id TEXT NOT NULL, state TEXT NOT NULL DEFAULT '',
				PRIMARY KEY (connection_id, device_id))`,
			`CREATE TABLE IF NOT EXISTS wazuh_adoptions (connection_id TEXT NOT NULL, agent_id TEXT NOT NULL, device_id TEXT NOT NULL,
				PRIMARY KEY (connection_id, agent_id))`,
			`CREATE TABLE IF NOT EXISTS wazuh_upgrades (connection_id TEXT NOT NULL, agent_id TEXT NOT NULL, device_id TEXT NOT NULL DEFAULT '',
				org_id TEXT, state TEXT NOT NULL DEFAULT '', PRIMARY KEY (connection_id, agent_id))`,
		} {
			wazuhExec(t, database, q)
		}
		if err := database.UpsertPeer(&Peer{ID: d, UUID: "u" + d}); err != nil {
			t.Fatal(err)
		}
		conns := map[string]string{}
		for _, name := range []string{"a", "b"} {
			org := &Organization{ID: "wl" + name + suffix, Name: name, Slug: "wl" + name + suffix, Settings: "{}", CreatedAt: httpx.TimeOf(time.Now().UTC())}
			if err := database.CreateOrganization(org); err != nil {
				t.Fatal(err)
			}
			if err := database.AssignDeviceToOrg(&OrgDevice{OrgID: org.ID, DeviceID: d}); err != nil {
				t.Fatal(err)
			}
			conn := "wzc_l" + name + suffix
			conns[name] = conn
			wazuhExec(t, database, `INSERT INTO wazuh_connections (id, org_id) VALUES ($1, $2)`, conn, org.ID)
			wazuhExec(t, database, `INSERT INTO wazuh_rollout_devices (connection_id, device_id, state) VALUES ($1, $2, 'connected')`, conn, d)
			wazuhExec(t, database, `INSERT INTO wazuh_adoptions (connection_id, agent_id, device_id) VALUES ($1, '001', $2)`, conn, d)
			wazuhExec(t, database, `INSERT INTO wazuh_upgrades (connection_id, agent_id, device_id, org_id, state) VALUES ($1, '001', $2, $3, 'queued')`, conn, d, org.ID)
			t.Cleanup(func() {
				for _, q := range []string{`DELETE FROM wazuh_rollout_devices WHERE connection_id = $1`, `DELETE FROM wazuh_adoptions WHERE connection_id = $1`,
					`DELETE FROM wazuh_upgrades WHERE connection_id = $1`, `DELETE FROM wazuh_connections WHERE id = $1`} {
					wazuhExec(t, database, q, conn)
				}
			})
		}
		if err := database.UnassignDeviceFromOrg("wla"+suffix, d); err != nil {
			t.Fatal(err)
		}
		rows := func(conn string) string {
			return wazuhRow(t, database, `SELECT CAST((SELECT COUNT(*) FROM wazuh_rollout_devices WHERE connection_id = $1 AND device_id = $2) AS TEXT) || '/' ||
				CAST((SELECT COUNT(*) FROM wazuh_adoptions WHERE connection_id = $1 AND device_id = $2) AS TEXT) || '/' ||
				CAST((SELECT COUNT(*) FROM wazuh_upgrades WHERE connection_id = $1 AND device_id = $2) AS TEXT)`, conn, d)
		}
		if got := rows(conns["a"]); got != "0/0/0" {
			t.Errorf("rows of the organization the device left: %s", got)
		}
		if got := rows(conns["b"]); got != "1/1/1" {
			t.Errorf("rows of the organization the device stays in: %s", got)
		}
	})
}

// The lifecycle statements on the imported alerts go through the index on
// a device's alerts, on a server that holds 200,000 of them per
// connection: the index is partial, so a statement must name its
// condition.
func TestLifecycleOfImportedAlertsUsesTheirIndex(t *testing.T) {
	database := newTestDB(t)
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS wazuh_connections (id TEXT PRIMARY KEY, org_id TEXT)`,
		`CREATE TABLE IF NOT EXISTS wazuh_alerts (id INTEGER PRIMARY KEY, connection_id TEXT NOT NULL, last_ms INTEGER NOT NULL,
			device_id TEXT NOT NULL DEFAULT '', org_id TEXT, org_scope INTEGER NOT NULL DEFAULT 0)`,
		`CREATE INDEX IF NOT EXISTS idx_wazuh_alerts_device ON wazuh_alerts(device_id, last_ms) WHERE device_id <> ''`,
	} {
		if _, err := database.db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	checked := 0
	for _, list := range [][]string{wazuhDeviceDeleted, wazuhDeviceRenamed, wazuhDeviceMoved, wazuhOrgDevicesMoved, wazuhDeviceFirstOrg, wazuhDeviceLeftOrg} {
		for _, q := range list {
			if !strings.HasPrefix(q, "DELETE FROM wazuh_alerts") && !strings.HasPrefix(q, "UPDATE wazuh_alerts") {
				continue
			}
			checked++
			args := []any{"a", "b"}[:usedParams(q)]
			rows, err := database.db.Query(`EXPLAIN QUERY PLAN `+sqlitePlaceholders(q), args...)
			if err != nil {
				t.Fatal(err)
			}
			plan := ""
			for rows.Next() {
				var id, parent, unused int
				var detail string
				if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
					t.Fatal(err)
				}
				plan += detail + "; "
			}
			rows.Close()
			if !strings.Contains(plan, "idx_wazuh_alerts_device") {
				t.Errorf("%s\n  reads every alert: %s", q, plan)
			}
		}
	}
	if checked != 8 {
		t.Errorf("%d statements on wazuh_alerts, want 8", checked)
	}
}
