package settings

import (
	"context"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/kit"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// The password sign-in notice runs every 30 seconds on every instance.
// Without a note it leaves the console's write connection alone, so a lock
// another connection holds on the SQLite file doesn't park it (#1123). A
// note is still taken and mailed about once.
func TestPasswordSignInNoticeWithoutANoteLeavesTheWriterAlone(t *testing.T) {
	db := storetest.Migrated(t)
	ctx := context.Background()
	if _, err := db.Exec(ctx, `CREATE TABLE IF NOT EXISTS server_config (key TEXT PRIMARY KEY, value TEXT)`); err != nil {
		t.Fatal(err)
	}
	mailed := 0
	g := &general{d: &kit.Deps{Store: db}, passwordNotices: func(context.Context, bool, string) { mailed++ }}

	release := storetest.HoldFile(t, db)
	storetest.AtOnce(t, "the password sign-in notice", func() error {
		g.passwordSignInNotice(ctx)
		return nil
	})
	release()

	if _, err := db.Exec(ctx, `INSERT INTO server_config (key, value) VALUES ('password_signin_notice', '1')`); err != nil {
		t.Fatal(err)
	}
	g.passwordSignInNotice(ctx)
	g.passwordSignInNotice(ctx)
	var left int
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM server_config WHERE key = 'password_signin_notice'`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if mailed != 1 || left != 0 {
		t.Fatalf("with a note: %d mails, %d notes left; want 1 and 0", mailed, left)
	}
}
