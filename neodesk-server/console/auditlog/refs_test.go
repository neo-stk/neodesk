package auditlog

import (
	"context"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// TestRefsStayOutsideTheChain: an entry about a device keeps the device
// and its organization in audit_refs by its chain number, from
// ForDevice, from the context or from the entry itself; Verify passes,
// changing a reference later doesn't break the chain, and retention takes
// the references of the entries it deletes. The device in the entry itself
// is covered by its hash (TestTheChainCoversTheDevice).
func TestRefsStayOutsideTheChain(t *testing.T) {
	eachChained(t, func(t *testing.T, db *store.DB, l *Log) {
		ctx := context.Background()
		mustExec(t, db, `CREATE TABLE IF NOT EXISTS org_devices (org_id TEXT NOT NULL, device_id TEXT NOT NULL)`)
		mustExec(t, db, `INSERT INTO org_devices (org_id, device_id) VALUES ('org-a', '111111111')`)

		if err := l.Write(ctx, 0, "plain_action", "nothing about a device", "10.0.0.1"); err != nil {
			t.Fatal(err)
		}
		if err := l.ForDevice("111111111").Write(ctx, 0, "recording_started", "Recording r1 of device 111111111 started", "10.0.0.1"); err != nil {
			t.Fatal(err)
		}
		if err := l.Write(WithRefs(ctx, "222222222", "org-b"), 0, "help_request", "Help requested by 222222222", ""); err != nil {
			t.Fatal(err)
		}
		details := "organization settings changed"
		if err := l.WriteEntry(WithRefs(ctx, "", "org-c"), Entry{Action: "org_changed", Details: &details}); err != nil {
			t.Fatal(err)
		}
		want := map[int64]Refs{1: {}, 2: {DeviceID: "111111111", OrgID: "org-a"}, 3: {DeviceID: "222222222", OrgID: "org-b"}, 4: {OrgID: "org-c"}}
		for seq, w := range want {
			got, err := RefsOf(ctx, db, seq)
			if err != nil || got != w {
				t.Errorf("refs of %d: %+v %v, want %+v", seq, got, err, w)
			}
		}
		var rows int
		_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM audit_refs`).Scan(&rows)
		if rows != 3 {
			t.Errorf("%d rows in audit_refs, want 3 (none for the plain entry)", rows)
		}

		// each entry's hash is the hash of its own fields; without a device
		// it is the one every entry had before there were devices
		entries, err := Entries(ctx, db, 0, 10)
		if err != nil || len(entries) != 4 {
			t.Fatalf("entries %d %v", len(entries), err)
		}
		for _, e := range entries {
			if want := EntryHash(e.Seq, e.ID, e.CreatedAt, e.UserID, e.Action, e.Details, e.IP, e.TargetUserID, e.PrevHash); (e.Hash == want) == (e.Device != nil) {
				t.Errorf("entry %d (device %v): hash %s, without a device %s", e.Seq, e.Device, e.Hash, want)
			}
		}
		if rep := mustVerify(t, db); !rep.OK || rep.Checked != 4 {
			t.Fatalf("verify: %+v %+v", rep, rep.Problem)
		}
		mustExec(t, db, `UPDATE audit_refs SET device_id = '333333333', org_id = 'org-x' WHERE seq = 2`)
		if rep := mustVerify(t, db); !rep.OK || rep.Checked != 4 {
			t.Fatalf("verify after a reference changed: %+v %+v", rep, rep.Problem)
		}

		old := db.Pick("datetime('now', '-40 days')", "NOW() - INTERVAL '40 days'")
		mustExec(t, db, `UPDATE audit_log SET created_at = `+old+` WHERE chain_seq <= 2`)
		reseal(t, db)
		if n, err := Prune(ctx, db, 30); err != nil || n != 2 {
			t.Fatalf("prune: %d %v", n, err)
		}
		_ = db.QueryRow(ctx, `SELECT COUNT(*) FROM audit_refs`).Scan(&rows)
		if got, _ := RefsOf(ctx, db, 3); rows != 2 || got.DeviceID != "222222222" {
			t.Errorf("after retention: %d rows, entry 3 %+v", rows, got)
		}
	})
}

// TestRefsOfAnEmptiedLog: the numbers start again after someone emptied
// the log. An entry is written nevertheless, and what was kept under its
// number for the entry before is gone.
func TestRefsOfAnEmptiedLog(t *testing.T) {
	eachChained(t, func(t *testing.T, db *store.DB, log *Log) {
		ctx := context.Background()
		write := func(device string) {
			t.Helper()
			if err := log.Write(ForDevice(ctx, device), 0, "test", "", ""); err != nil {
				t.Fatal(err)
			}
		}
		write("PC-1")
		write("PC-2")
		if _, err := db.Exec(ctx, `DELETE FROM audit_log`); err != nil {
			t.Fatal(err)
		}
		write("PC-3")
		write("")
		for seq, want := range map[int64]string{1: "PC-3", 2: ""} {
			if refs, err := RefsOf(ctx, db, seq); err != nil || refs.DeviceID != want {
				t.Errorf("entry %d is about %q, %v, want %q", seq, refs.DeviceID, err, want)
			}
		}
	})
}
