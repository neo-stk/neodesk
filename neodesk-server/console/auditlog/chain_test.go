package auditlog

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// eachChained runs fn on SQLite and PostgreSQL with the console's schema,
// the chain's columns and a server_config table, as the server has it.
func eachChained(t *testing.T, fn func(t *testing.T, db *store.DB, l *Log)) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		if _, err := db.Exec(ctx, `CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT DEFAULT '')`); err != nil {
			t.Fatal(err)
		}
		if err := Ensure(ctx, db); err != nil {
			t.Fatal(err)
		}
		if err := Ensure(ctx, db); err != nil {
			t.Fatalf("second Ensure: %v", err)
		}
		fn(t, db, New(db))
	})
}

func mustWrite(t *testing.T, l *Log, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if err := l.Write(context.Background(), 0, "test_action", fmt.Sprintf("entry %d token=hunter2", i), "10.0.0.1"); err != nil {
			t.Fatal(err)
		}
	}
}

func mustExec(t *testing.T, db *store.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(context.Background(), q, args...); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
}

func idOfSeq(t *testing.T, db *store.DB, seq int64) int64 {
	t.Helper()
	var id int64
	if err := db.QueryRow(context.Background(), `SELECT id FROM audit_log WHERE chain_seq = ?`, seq).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func mustVerify(t *testing.T, db *store.DB) Report {
	t.Helper()
	rep, err := Verify(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestEveryEntryIsSealedAndTheChainVerifies(t *testing.T) {
	eachChained(t, func(t *testing.T, db *store.DB, l *Log) {
		mustWrite(t, l, 5)
		got, err := Entries(context.Background(), db, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 5 {
			t.Fatalf("%d sealed entries, want 5", len(got))
		}
		prev := ""
		for i, e := range got {
			if e.Seq != int64(i+1) || e.PrevHash != prev || len(e.Hash) != 64 {
				t.Fatalf("entry %d: seq %d prev %q hash %q, want seq %d after %q", i, e.Seq, e.PrevHash, e.Hash, i+1, prev)
			}
			if e.Hash != e.expectedHash() {
				t.Fatalf("entry %d: stored hash isn't the hash of its content", i)
			}
			// the stored text is the masked one, and so is what's hashed
			if e.Details == nil || strings.Contains(*e.Details, "hunter2") {
				t.Fatalf("entry %d details %v", i, e.Details)
			}
			prev = e.Hash
		}
		rep := mustVerify(t, db)
		if !rep.OK || rep.Checked != 5 || rep.First != 1 || rep.Last != 5 || rep.Head.Hash != prev {
			t.Fatalf("report %+v", rep)
		}
	})
}

func TestVerifyNamesAChangedEntry(t *testing.T) {
	eachChained(t, func(t *testing.T, db *store.DB, l *Log) {
		mustWrite(t, l, 5)
		id := idOfSeq(t, db, 3)
		for _, change := range []string{
			`UPDATE audit_log SET details = 'nothing happened' WHERE id = ?`,
			`UPDATE audit_log SET action = 'other' WHERE id = ?`,
			`UPDATE audit_log SET ip_address = NULL WHERE id = ?`,
		} {
			mustExec(t, db, `UPDATE audit_log SET details = 'entry 2 token=***', action = 'test_action', ip_address = '10.0.0.1' WHERE id = ?`, id)
			if rep := mustVerify(t, db); !rep.OK {
				t.Fatalf("before %q: %+v", change, rep.Problem)
			}
			mustExec(t, db, change, id)
			rep := mustVerify(t, db)
			if rep.OK || rep.Problem == nil || rep.Problem.ID != id || rep.Problem.Seq != 3 || rep.Problem.Reason != "changed" {
				t.Fatalf("after %q: %+v %+v", change, rep, rep.Problem)
			}
			if rep.Checked != 2 {
				t.Fatalf("checked %d before the problem, want 2", rep.Checked)
			}
		}
	})
}

func TestVerifyNamesTheEntryAfterARemovedOne(t *testing.T) {
	eachChained(t, func(t *testing.T, db *store.DB, l *Log) {
		mustWrite(t, l, 5)
		next := idOfSeq(t, db, 4)
		mustExec(t, db, `DELETE FROM audit_log WHERE chain_seq = 3`)
		rep := mustVerify(t, db)
		if rep.OK || rep.Problem == nil || rep.Problem.ID != next || rep.Problem.Reason != "missing_before" {
			t.Fatalf("report %+v %+v", rep, rep.Problem)
		}
	})
}

func TestVerifyNamesTheFirstEntryWhenTheOldestWereRemovedByHand(t *testing.T) {
	eachChained(t, func(t *testing.T, db *store.DB, l *Log) {
		mustWrite(t, l, 4)
		first := idOfSeq(t, db, 2)
		mustExec(t, db, `DELETE FROM audit_log WHERE chain_seq = 1`)
		rep := mustVerify(t, db)
		if rep.OK || rep.Problem == nil || rep.Problem.ID != first || rep.Problem.Reason != "missing_before" {
			t.Fatalf("report %+v %+v", rep, rep.Problem)
		}
	})
}

func TestRetentionDeletesOldEntriesAndVerifyStillPasses(t *testing.T) {
	eachChained(t, func(t *testing.T, db *store.DB, l *Log) {
		ctx := context.Background()
		mustWrite(t, l, 6)
		old := db.Pick("datetime('now', '-40 days')", "NOW() - INTERVAL '40 days'")
		mustExec(t, db, `UPDATE audit_log SET created_at = `+old+` WHERE chain_seq <= 3`)
		// the dates were changed by hand: seal again what the test changed
		reseal(t, db)
		if rep := mustVerify(t, db); !rep.OK {
			t.Fatalf("before retention: %+v", rep.Problem)
		}
		if err := SetRetentionDays(ctx, db, 30); err != nil {
			t.Fatal(err)
		}
		if days := RetentionDays(ctx, db); days != 30 {
			t.Fatalf("retention %d", days)
		}
		n, err := Prune(ctx, db, RetentionDays(ctx, db))
		if err != nil {
			t.Fatal(err)
		}
		if n != 3 {
			t.Fatalf("deleted %d, want 3", n)
		}
		rep := mustVerify(t, db)
		if !rep.OK || rep.Checked != 3 || rep.First != 4 || rep.Anchor.Seq != 3 {
			t.Fatalf("after retention: %+v %+v", rep, rep.Problem)
		}
		// new entries go on from the last one
		mustWrite(t, l, 1)
		if rep := mustVerify(t, db); !rep.OK || rep.Last != 7 {
			t.Fatalf("after another entry: %+v %+v", rep, rep.Problem)
		}
		// everything old: the chain goes on from the anchor
		mustExec(t, db, `UPDATE audit_log SET created_at = `+old)
		reseal(t, db)
		if _, err := Prune(ctx, db, 30); err != nil {
			t.Fatal(err)
		}
		mustWrite(t, l, 1)
		if rep := mustVerify(t, db); !rep.OK || rep.First != 8 || rep.Anchor.Seq != 7 {
			t.Fatalf("after deleting all: %+v %+v", rep, rep.Problem)
		}
		// 0 keeps everything
		mustExec(t, db, `UPDATE audit_log SET created_at = `+old)
		if n, err := Prune(ctx, db, 0); err != nil || n != 0 {
			t.Fatalf("retention 0 deleted %d (%v)", n, err)
		}
	})
}

// A young entry between old ones keeps the old ones after it: only the
// oldest entries go, so the chain stays whole.
func TestRetentionDeletesOnlyFromTheStart(t *testing.T) {
	eachChained(t, func(t *testing.T, db *store.DB, l *Log) {
		ctx := context.Background()
		mustWrite(t, l, 5)
		old := db.Pick("datetime('now', '-40 days')", "NOW() - INTERVAL '40 days'")
		mustExec(t, db, `UPDATE audit_log SET created_at = `+old+` WHERE chain_seq IN (1, 2, 4)`)
		reseal(t, db)
		if n, err := Prune(ctx, db, 30); err != nil || n != 2 {
			t.Fatalf("deleted %d (%v), want 2", n, err)
		}
		if rep := mustVerify(t, db); !rep.OK || rep.First != 3 {
			t.Fatalf("%+v %+v", rep, rep.Problem)
		}
		// a second run moves the anchor on: entry 5 must follow it
		mustExec(t, db, `UPDATE audit_log SET created_at = `+old+` WHERE chain_seq = 3`)
		reseal(t, db)
		if n, err := Prune(ctx, db, 30); err != nil || n != 2 {
			t.Fatalf("second run deleted %d (%v), want 2", n, err)
		}
		if rep := mustVerify(t, db); !rep.OK || rep.First != 5 || rep.Anchor.Seq != 4 {
			t.Fatalf("after the second run: %+v %+v", rep, rep.Problem)
		}
	})
}

// reseal gives the entries a test changed the hashes of their new content,
// as if they had been written that way.
func reseal(t *testing.T, db *store.DB) {
	t.Helper()
	ctx := context.Background()
	all, err := Entries(ctx, db, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	a, err := anchor(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	prev := a.Hash
	for _, e := range all {
		e.PrevHash = prev
		e.Hash = e.expectedHash()
		mustExec(t, db, `UPDATE audit_log SET prev_hash = ?, entry_hash = ? WHERE id = ?`, e.PrevHash, e.Hash, e.ID)
		prev = e.Hash
	}
}

func TestRowsWrittenWithoutTheChainAreSealedInOrder(t *testing.T) {
	eachChained(t, func(t *testing.T, db *store.DB, l *Log) {
		mustWrite(t, l, 2)
		// a command that writes the table itself, an old backup
		mustExec(t, db, `INSERT INTO audit_log (action, details) VALUES ('raw_one', 'a'), ('raw_two', 'b')`)
		mustWrite(t, l, 1)
		got, err := Entries(context.Background(), db, 0, 10)
		if err != nil {
			t.Fatal(err)
		}
		var actions []string
		for _, e := range got {
			actions = append(actions, e.Action)
		}
		if strings.Join(actions, ",") != "test_action,test_action,raw_one,raw_two,test_action" {
			t.Fatalf("chain order %v", actions)
		}
		if rep := mustVerify(t, db); !rep.OK || rep.Checked != 5 {
			t.Fatalf("%+v %+v", rep, rep.Problem)
		}
	})
}

func TestDeletingAnAccountKeepsTheChainButAnotherAccountBreaksIt(t *testing.T) {
	eachChained(t, func(t *testing.T, db *store.DB, l *Log) {
		ctx := context.Background()
		for _, name := range []string{"alice", "bob"} {
			mustExec(t, db, `INSERT INTO users (username, password_hash, role) VALUES (?, 'x', 'admin')`, name)
		}
		var alice, bob int64
		_ = db.QueryRow(ctx, `SELECT id FROM users WHERE username = 'alice'`).Scan(&alice)
		_ = db.QueryRow(ctx, `SELECT id FROM users WHERE username = 'bob'`).Scan(&bob)
		if err := l.Write(ctx, alice, "login", "User logged in", "10.0.0.2"); err != nil {
			t.Fatal(err)
		}
		if err := l.Write(ctx, bob, "login", "User logged in", "10.0.0.3"); err != nil {
			t.Fatal(err)
		}
		// PostgreSQL empties user_id, SQLite keeps it: both verify
		mustExec(t, db, `DELETE FROM users WHERE id = ?`, alice)
		if rep := mustVerify(t, db); !rep.OK {
			t.Fatalf("after deleting the account: %+v", rep.Problem)
		}
		var bobEntry int64
		_ = db.QueryRow(ctx, `SELECT id FROM audit_log WHERE chain_user_id = ?`, bob).Scan(&bobEntry)
		mustExec(t, db, `UPDATE audit_log SET user_id = NULL WHERE id = ?`, bobEntry)
		rep := mustVerify(t, db)
		if rep.OK || rep.Problem.ID != bobEntry || rep.Problem.Reason != "account_changed" {
			t.Fatalf("an entry of an account that still exists lost its account: %+v %+v", rep, rep.Problem)
		}
	})
}

// Entries the retention deletes while a check runs are no gap: the check
// read where the chain starts before they went.
func TestVerifyDuringRetentionFindsNoGap(t *testing.T) {
	eachChained(t, func(t *testing.T, db *store.DB, l *Log) {
		ctx := context.Background()
		mustWrite(t, l, 6)
		start, err := anchor(ctx, db)
		if err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, `UPDATE audit_log SET created_at = `+db.Pick("datetime('now', '-40 days')", "NOW() - INTERVAL '40 days'")+` WHERE chain_seq <= 3`)
		reseal(t, db)
		if n, err := Prune(ctx, db, 30); err != nil || n != 3 {
			t.Fatalf("deleted %d entries (%v), want 3", n, err)
		}
		rep, err := verifyFrom(ctx, db, start)
		if err != nil || !rep.OK || rep.First != 4 || rep.Checked != 3 {
			t.Fatalf("a check that began before the retention: %+v %+v %v", rep, rep.Problem, err)
		}
	})
}

// An account that can't be looked up is a check that didn't finish, not an
// entry that was changed.
func TestVerifyTellsAFailedLookupFromAChange(t *testing.T) {
	eachChained(t, func(t *testing.T, db *store.DB, l *Log) {
		ctx := context.Background()
		mustExec(t, db, `INSERT INTO users (id, username, password_hash, role) VALUES (7, 'alice', 'x', 'admin')`)
		if err := l.Write(ctx, 7, "login", "User logged in", "10.0.0.2"); err != nil {
			t.Fatal(err)
		}
		mustExec(t, db, `DELETE FROM users WHERE id = 7`)
		mustExec(t, db, `UPDATE audit_log SET user_id = NULL`)
		mustExec(t, db, `ALTER TABLE users RENAME TO users_gone`)
		if rep, err := Verify(ctx, db); err == nil || rep.OK || rep.Problem != nil {
			t.Fatalf("a check whose account lookup fails: %+v %+v %v, want an error", rep, rep.Problem, err)
		}
	})
}

// Many writers at once, as several requests and cluster instances write:
// every entry gets its own place and the chain verifies.
func TestConcurrentWritersMakeOneChain(t *testing.T) {
	eachChained(t, func(t *testing.T, db *store.DB, l *Log) {
		var wg sync.WaitGroup
		errs := make(chan error, 8)
		for w := 0; w < 8; w++ {
			wg.Add(1)
			go func(w int) {
				defer wg.Done()
				// a second Log on the same database, like another instance
				lw := New(db)
				for i := 0; i < 10; i++ {
					if err := lw.Write(context.Background(), 0, "concurrent", fmt.Sprintf("w%d-%d", w, i), ""); err != nil {
						errs <- err
						return
					}
				}
			}(w)
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
		rep := mustVerify(t, db)
		if !rep.OK || rep.Checked != 80 || rep.Last != 80 {
			t.Fatalf("%+v %+v", rep, rep.Problem)
		}
	})
}

func TestRetentionSettingRange(t *testing.T) {
	eachChained(t, func(t *testing.T, db *store.DB, l *Log) {
		ctx := context.Background()
		if d := RetentionDays(ctx, db); d != audit.RetentionDays {
			t.Fatalf("default %d", d)
		}
		for _, bad := range []int{-1, audit.MaxRetentionDays + 1} {
			if err := SetRetentionDays(ctx, db, bad); err == nil {
				t.Fatalf("%d taken", bad)
			}
		}
		if err := SetRetentionDays(ctx, db, 0); err != nil {
			t.Fatal(err)
		}
		if d := RetentionDays(ctx, db); d != 0 {
			t.Fatalf("0 read back as %d", d)
		}
		mustExec(t, db, `UPDATE server_config SET value = 'lots' WHERE key = ?`, audit.RetentionKey)
		if d := RetentionDays(ctx, db); d != audit.RetentionDays {
			t.Fatalf("a damaged value read as %d", d)
		}
	})
}
