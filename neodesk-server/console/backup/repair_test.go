package backup

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/auditlog"
	"github.com/neodeskapp/neodesk/neodesk-server/console/schema"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

func plenty(string) (int64, error) { return 1 << 50, nil }

// repair stops the install, asks for the repair, lets the start carry it out
// and opens the database again.
func (in *install) repair(t *testing.T, free func(string) (int64, error), tables ...string) (*RepairState, error) {
	t.Helper()
	if err := in.db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := RequestRepair(in.dbPath, RepairRequest{Tables: tables, UserID: 50, IP: "192.0.2.1"}); err != nil {
		t.Fatal(err)
	}
	state, repairErr := RepairDatabase(t.Context(), in.dbPath, time.Now(), free)
	if again, err := RepairDatabase(t.Context(), in.dbPath, time.Now(), free); again != nil || err != nil {
		t.Errorf("the next start repairs again: %v, %v", again, err)
	}
	for _, suffix := range []string{repairWorkSuffix, repairNewSuffix, repairRequestSuffix} {
		if _, err := os.Stat(in.dbPath + suffix); err == nil {
			t.Errorf("%s is left behind", suffix)
		}
	}
	var err error
	if in.db, err = store.OpenSQLite(in.dbPath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.db.Close() })
	return state, repairErr
}

func (in *install) text(t *testing.T, query string, args ...any) string {
	t.Helper()
	out, err := store.ReadStrings(t.Context(), in.db, query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return strings.Join(out, ",")
}

// repairable is an install with every table of the console and an identity.
func repairable(t *testing.T) *install {
	t.Helper()
	in := newInstall(t, "sqlite")
	if err := schema.Ensure(t.Context(), in.db); err != nil {
		t.Fatal(err)
	}
	in.seed(t)
	mustExec(t, in.db, `INSERT INTO server_config (key, value) VALUES ('jwt_secret', 'made-up') ON CONFLICT (key) DO UPDATE SET value = excluded.value`)
	return in
}

// A new ticket never gets the number of a lost one, whose comments are still
// there. A restore brings the lost tickets back beside the new ones, and
// says how many it left out.
func TestARepairedTableGoesOnCountingAndIsFilledFromABackup(t *testing.T) {
	in := repairable(t)
	mustExec(t, in.db, `INSERT INTO tickets (id, title, created_by) VALUES (7, 'old seven', 'a'), (8, 'old eight', 'a')`)
	mustExec(t, in.db, `INSERT INTO ticket_comments (ticket_id, author, body) VALUES (7, 'a', 'secret of seven'), (8, 'a', 'secret of eight')`)
	archive, _, err := in.service(t, "x").CreateFullBackup(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, in.db, `INSERT INTO tickets (id, title, created_by) VALUES (9, 'after the backup', 'a')`)
	in.damageTable(t, "tickets")

	state, err := in.repair(t, plenty, "tickets")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(state.Emptied, []string{"tickets"}) || !slices.Equal(state.Unfilled, []string{"tickets"}) || state.UserID != 50 {
		t.Errorf("state %+v", state)
	}
	if info, err := os.Stat(state.Kept); err != nil || info.Mode().Perm() != 0o600 && os.PathSeparator == '/' {
		t.Errorf("the damaged file: %v, %v", info, err)
	}
	mustExec(t, in.db, `INSERT INTO tickets (title, created_by) VALUES ('new', 'b')`)
	if got := in.text(t, `SELECT id || ' ' || title FROM tickets`); got != "10 new" {
		t.Fatalf("the new ticket is %q, want number 10", got)
	}
	if got := in.text(t, `SELECT body FROM ticket_comments WHERE ticket_id = 10`); got != "" {
		t.Errorf("the new ticket has comments of an old one: %q", got)
	}
	if got := in.text(t, `SELECT username FROM users WHERE id IN (50, 51) ORDER BY id`); got != "seed_admin,second" {
		t.Errorf("the accounts are %q", got)
	}

	// somebody entered ticket 8 again by hand
	mustExec(t, in.db, `INSERT INTO tickets (id, title, created_by) VALUES (8, 'newer eight', 'b')`)
	s := in.service(t, "x")
	res, err := s.FillEmptied(t.Context(), archive)
	if err != nil || len(res.Warnings) > 0 {
		t.Fatal(err, res.Warnings)
	}
	if want := []FilledTable{{Table: "tickets", Added: 1, Kept: 1}}; !slices.Equal(res.Tables, want) {
		t.Errorf("filled %+v, want %+v", res.Tables, want)
	}
	if got := in.text(t, `SELECT id || ' ' || title FROM tickets ORDER BY id`); got != "7 old seven,8 newer eight,10 new" {
		t.Errorf("the tickets are %q", got)
	}
	if got := in.text(t, `SELECT COUNT(*) FROM ticket_comments`); got != "2" {
		t.Errorf("%s comments, want 2", got)
	}
	mustExec(t, in.db, `UPDATE server_config SET value = 'another' WHERE key = 'jwt_secret'`)
	mustExec(t, in.db, `UPDATE users SET password_hash = 'x'`)
	state.Unfilled = []string{"tickets"}
	if err := SaveRepairState(in.dbPath, *state); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FillEmptied(t.Context(), archive); !errors.Is(err, ErrOtherServer) {
		t.Errorf("a backup of another server: %v", err)
	}
	state.Unfilled = nil
	if err := SaveRepairState(in.dbPath, *state); err != nil {
		t.Fatal(err)
	}
	if _, err := s.FillEmptied(t.Context(), archive); !errors.Is(err, ErrNothingEmptied) {
		t.Errorf("a second time: %v", err)
	}

	if err := DeleteDamagedFile(in.dbPath); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(state.Kept); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the damaged file is still there: %v", err)
	}
}

// An emptied audit log goes on after the numbers of the lost entries, and
// verifies, also with the old entries back from a backup.
func TestARepairedAuditLogVerifies(t *testing.T) {
	in := repairable(t)
	write := func(n int) {
		t.Helper()
		for range n {
			if err := auditlog.New(in.db).Write(t.Context(), 50, "test_action", "x", "192.0.2.1"); err != nil {
				t.Fatal(err)
			}
		}
	}
	verify := func(gaps int) auditlog.Report {
		t.Helper()
		rep, err := auditlog.Verify(t.Context(), in.db)
		if err != nil || rep.Problem != nil || len(rep.Gaps) != gaps {
			t.Fatalf("verify: %+v, %v; want %d gaps", rep, err, gaps)
		}
		return rep
	}
	write(3)
	if _, err := auditlog.Seal(t.Context(), in.db); err != nil {
		t.Fatal(err)
	}
	archive, _, err := in.service(t, "x").CreateFullBackup(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	write(2)
	last := verify(0).Head.Seq
	in.damageTable(t, "audit_log")
	if _, err := in.repair(t, plenty, "audit_log"); err != nil {
		t.Fatal(err)
	}
	write(2)
	if first := in.text(t, `SELECT MIN(chain_seq) > ? FROM audit_log`, last); first != "1" {
		t.Error("the new entries use the numbers of lost ones")
	}
	verify(1)
	res, err := in.service(t, "x").FillEmptied(t.Context(), archive)
	if err != nil || len(res.Tables) != 1 || res.Tables[0].Added < 4 || res.Tables[0].Kept != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
	verify(1)
	mustExec(t, in.db, `UPDATE audit_log SET details = 'changed' WHERE id = (SELECT MIN(id) FROM audit_log WHERE action = 'test_action')`)
	if rep, err := auditlog.Verify(t.Context(), in.db); err != nil || rep.Problem == nil {
		t.Errorf("a changed entry before the gap isn't found: %+v, %v", rep, err)
	}
}

// Sessions are emptied and never come back from a backup.
func TestSessionsDoNotComeBackAfterARepair(t *testing.T) {
	in := repairable(t)
	mustExec(t, in.db, `INSERT INTO panel_sessions (sid, session_json, expires_at) VALUES ('s1', '{}', 99999999999999)`)
	archive, _, err := in.service(t, "x").CreateFullBackup(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	in.damageTable(t, "panel_sessions")
	state, err := in.repair(t, plenty, "panel_sessions")
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Unfilled) != 0 || !slices.Equal(state.Emptied, []string{"panel_sessions"}) {
		t.Errorf("state %+v", state)
	}
	// also not when the state's file says otherwise
	state.Unfilled = []string{"panel_sessions", "users"}
	if err := SaveRepairState(in.dbPath, *state); err != nil {
		t.Fatal(err)
	}
	mustExec(t, in.db, `DELETE FROM users WHERE id = 51`)
	if _, err := in.service(t, "x").FillEmptied(t.Context(), archive); err != nil {
		t.Fatal(err)
	}
	if got := in.text(t, `SELECT (SELECT COUNT(*) FROM panel_sessions) || ' ' || (SELECT COUNT(*) FROM users WHERE id = 51)`); got != "0 0" {
		t.Errorf("sessions and accounts back: %s", got)
	}
}

// A repair that must not or can't be done leaves the file as it is and says
// why.
func TestARepairThatFailsChangesNothing(t *testing.T) {
	for name, c := range map[string]struct {
		damage []string
		agreed []string
		free   func(string) (int64, error)
		want   string
	}{
		"a table that protects something": {[]string{"tickets", "peers"}, []string{"tickets"}, plenty, "doesn't empty peers"},
		"a table nobody agreed to":        {[]string{"tickets", "chat_messages"}, []string{"tickets"}, plenty, "chat_messages is damaged too"},
		"no room":                         {[]string{"tickets"}, []string{"tickets"}, func(string) (int64, error) { return 1 << 20, nil }, "are missing"},
		"nothing damaged":                 {nil, []string{"tickets"}, plenty, "no table is damaged"},
	} {
		t.Run(name, func(t *testing.T) {
			in := repairable(t)
			for _, table := range c.damage {
				in.damageTable(t, table)
			}
			mustExec(t, in.db, `PRAGMA wal_checkpoint(TRUNCATE)`)
			before, err := os.ReadFile(in.dbPath)
			if err != nil {
				t.Fatal(err)
			}
			state, err := in.repair(t, c.free, c.agreed...)
			if err == nil || !strings.Contains(err.Error(), c.want) || state == nil || !strings.Contains(state.Error, c.want) {
				t.Errorf("state %+v, error %v; want %q", state, err, c.want)
			}
			if after, err := os.ReadFile(in.dbPath); err != nil || !bytes.Equal(before, after) {
				t.Errorf("the database changed (%v)", err)
			}
			if saved, err := ReadRepairState(in.dbPath); err != nil || saved == nil || saved.Error == "" || saved.Kept != "" {
				t.Errorf("saved %+v, %v", saved, err)
			}
		})
	}
	in := newInstall(t, "sqlite")
	var refused *ErrRepairRefused
	if err := RequestRepair(in.dbPath, RepairRequest{Tables: []string{"tickets", "users", "no_such_table"}}); !errors.As(err, &refused) || !slices.Equal(refused.Tables, []string{"users", "no_such_table"}) {
		t.Errorf("asked to empty the accounts: %v", err)
	}
}

// A table of which only an index is damaged keeps its rows, also one a
// repair would not empty.
func TestARepairRebuildsAnIndexWithoutALoss(t *testing.T) {
	in := repairable(t)
	mustExec(t, in.db, `CREATE INDEX test_index ON users (username)`)
	before := in.text(t, `SELECT id || username FROM users NOT INDEXED ORDER BY id`)
	in.damageTable(t, "test_index")
	damage, err := FindDamage(t.Context(), in.dbPath)
	if err != nil || len(damage.Unreadable) != 0 || !slices.Equal(damage.Index, []string{"users"}) {
		t.Fatalf("damage %+v, %v", damage, err)
	}
	state, err := in.repair(t, plenty)
	if err != nil || len(state.Emptied) != 0 || !slices.Equal(state.Rebuilt, []string{"users"}) {
		t.Fatalf("state %+v, %v", state, err)
	}
	if after := in.text(t, `SELECT id || username FROM users INDEXED BY test_index ORDER BY id`); after != before {
		t.Errorf("the accounts are %q, were %q", after, before)
	}
}

// A table that protects something may not be sorted among those a repair
// empties: accessRules are the tables a restore treats as access.
func TestNoTableWithAccessIsEmptied(t *testing.T) {
	for table := range accessRules {
		if repairTables[table] == repairFill {
			t.Errorf("a repair empties %s and a restore fills it", table)
		}
	}
}

// The number to keep doesn't take the last backup with the rows of an
// emptied table. A backup from after the repair fills nothing. A restore of
// the whole database does, and then the old backup may go.
func TestTheLastBackupWithLostRowsStays(t *testing.T) {
	in := repairable(t)
	mustExec(t, in.db, `INSERT INTO tickets (id, title, created_by) VALUES (7, 'old', 'a')`)
	dir := t.TempDir()
	day := time.Now().Add(-240 * time.Hour)
	save := func(name string) []byte {
		t.Helper()
		day = day.Add(time.Hour)
		opts := in.service(t, "x").o
		opts.Now = func() time.Time { return day }
		archive, _, err := New(opts).CreateFullBackup(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, "neodesk-backup-"+name+".tar.gz")
		if err := errors.Join(os.WriteFile(path, archive, 0o600), os.Chtimes(path, day, day)); err != nil {
			t.Fatal(err)
		}
		return archive
	}
	prune := func(want string) {
		t.Helper()
		lost, err := in.service(t, "x").LostRows()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Prune(t.Context(), in.db, dir, 1, nil, lost); err != nil {
			t.Fatal(err)
		}
		var left []string
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			left = append(left, strings.TrimSuffix(strings.TrimPrefix(e.Name(), "neodesk-backup-"), ".tar.gz"))
		}
		if got := strings.Join(left, " "); got != want {
			t.Errorf("%q stay, want %q", got, want)
		}
	}
	save("1")
	old := save("2")
	in.damageTable(t, "tickets")
	if err := in.db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := RequestRepair(in.dbPath, RepairRequest{Tables: []string{"tickets"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := RepairDatabase(t.Context(), in.dbPath, day.Add(time.Minute), plenty); err != nil {
		t.Fatal(err)
	}
	var err error
	if in.db, err = store.OpenSQLite(in.dbPath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.db.Close() })
	save("3")
	newer := save("4")
	prune("2 4")
	held, err := in.service(t, "x").HoldersIn(t.Context(), dir)
	if err != nil || len(held) != 1 || !slices.Equal(held[filepath.Join(dir, "neodesk-backup-2.tar.gz")], []string{"tickets"}) {
		t.Errorf("held %q, %v", held, err)
	}

	if _, err := in.service(t, "x").FillEmptied(t.Context(), newer); !errors.Is(err, ErrMadeAfterRepair) {
		t.Errorf("filled from a backup made after the repair: %v", err)
	}
	restore := func(archive []byte) {
		t.Helper()
		if res, err := in.service(t, "x").RestoreFullBackup(t.Context(), archive, RestoreOptions{Database: true}); err != nil {
			t.Fatal(err, res.Warnings)
		}
	}
	restore(newer)
	prune("2 4")
	restore(old)
	if got := in.text(t, `SELECT title FROM tickets`); got != "old" {
		t.Errorf("tickets %q", got)
	}
	prune("4")
}
