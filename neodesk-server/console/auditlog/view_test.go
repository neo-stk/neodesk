package auditlog

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
)

// TestTheChainCoversTheDevice: the device decides who sees an entry, so
// giving an entry another device, taking it away or adding one breaks the
// chain at that entry. An entry sealed before entries had a device still
// verifies.
func TestTheChainCoversTheDevice(t *testing.T) {
	for name, change := range map[string]string{
		"another device": `UPDATE audit_log SET chain_device = '222222222' WHERE chain_seq = 2`,
		"taken away":     `UPDATE audit_log SET chain_device = NULL WHERE chain_seq = 2`,
		"emptied":        `UPDATE audit_log SET chain_device = '' WHERE chain_seq = 2`,
		"added":          `UPDATE audit_log SET chain_device = '111111111' WHERE chain_seq = 1`,
	} {
		eachChained(t, func(t *testing.T, db *store.DB, l *Log) {
			ctx := context.Background()
			// Written another way and sealed later, like the old entries
			mustExec(t, db, `INSERT INTO audit_log (action, details) VALUES ('old_action', 'Device 111111111 updated')`)
			if err := l.ForDevice("111111111").Write(ctx, 0, "device_updated", "Device 111111111 updated", ""); err != nil {
				t.Fatal(err)
			}
			if rep := mustVerify(t, db); !rep.OK || rep.Checked != 2 {
				t.Fatalf("verify: %+v %+v", rep, rep.Problem)
			}
			mustExec(t, db, change)
			if rep := mustVerify(t, db); rep.OK || rep.Problem.Reason != "changed" {
				t.Errorf("%s: %+v %+v", name, rep, rep.Problem)
			}
		})
	}
}

// TestView: what an account that is limited to some devices sees.
func TestView(t *testing.T) {
	eachChained(t, func(t *testing.T, db *store.DB, l *Log) {
		ctx := context.Background()
		mustExec(t, db, `DELETE FROM users WHERE id IN (901, 902)`)
		mustExec(t, db, `INSERT INTO users (id, username, password_hash) VALUES (901, 'view_me', 'x'), (902, 'view_other', 'x')`)
		const me, other = 901, 902
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		must(l.Write(ctx, me, "mine", "Changed 222222222", ""))
		must(l.WriteAbout(ctx, other, me, "about_me", "Role changed", ""))
		must(l.ForDevice("111111111").Write(ctx, other, "my_device", "", ""))
		must(l.ForDevice("222222222").Write(ctx, other, "other_device", "", ""))
		must(l.ForDevice("222222222").Write(ctx, me, "mine_on_other_device", "", ""))
		must(l.WriteAbout(ctx, other, other, "about_another", "", ""))
		must(l.Write(ctx, 0, "server", "Device 111111111 named in the text", ""))
		must(l.Write(ctx, other, "several", "devices 111111111, 222222222", ""))

		seen := func(v View) []string {
			t.Helper()
			where, args := v.Where(ctx, db, "a")
			if where != "" {
				where = " WHERE " + where
			}
			rows, err := db.Query(ctx, `SELECT a.action FROM audit_log a`+where+` ORDER BY a.id`, args...)
			must(err)
			defer rows.Close()
			var out []string
			for rows.Next() {
				var action string
				must(rows.Scan(&action))
				out = append(out, action)
			}
			must(rows.Err())
			return out
		}
		for _, c := range []struct {
			name string
			view View
			want []string
		}{
			{"every device", View{All: true, UserID: me}, []string{"mine", "about_me", "my_device", "other_device", "mine_on_other_device", "about_another", "server", "several"}},
			{"one device", View{UserID: me, Devices: []string{"111111111", "999999999"}}, []string{"mine", "about_me", "my_device", "mine_on_other_device"}},
			{"no device", View{UserID: me}, []string{"mine", "about_me", "mine_on_other_device"}},
			{"no account", View{Devices: []string{"111111111"}}, []string{"my_device"}},
			{"nothing known", View{}, nil},
		} {
			if got := seen(c.view); !slices.Equal(got, c.want) {
				t.Errorf("%s: sees %v, want %v", c.name, got, c.want)
			}
		}
		if and, args := (View{UserID: me}).And(ctx, db, "a"); len(args) != 2 || and != " AND (a.user_id = ? OR a.target_user_id = ?)" {
			t.Error(fmt.Sprint(and, args))
		}
	})
}
