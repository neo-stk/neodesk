package authn

import (
	"context"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// The sign-in housekeeping with no expired or revoked token and no old
// attempt leaves the console's write connection alone, so a lock another
// connection holds on the SQLite file doesn't park it (#1123). Old
// attempts and revoked tokens still go.
func TestHousekeepingWithNothingOldLeavesTheWriterAlone(t *testing.T) {
	db := storetest.Migrated(t)
	ctx := context.Background()
	s, _, logs := testService(t, db, nil)
	alice := addUser(t, s, "alice", "pw", "admin", "local")
	if err := s.RecordAttempt(ctx, "alice", "198.51.100.1", false); err != nil {
		t.Fatal(err)
	}

	release := storetest.HoldFile(t, db)
	storetest.AtOnce(t, "the sign-in housekeeping", func() error {
		s.CleanupHousekeeping(ctx)
		return nil
	})
	release()
	if lines := logs.take(); len(lines) != 0 {
		t.Fatalf("logged %v", lines)
	}

	if _, err := db.Exec(ctx, `INSERT INTO login_attempts (username, ip_address, success, created_at)
		VALUES ('bob', '198.51.100.2', 0, datetime('now', '-2 days'))`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO access_tokens (token, user_id, expires_at, revoked)
		VALUES ('old', ?, datetime('now', '+1 days'), 1)`, alice); err != nil {
		t.Fatal(err)
	}
	s.CleanupHousekeeping(ctx)
	var attempts, tokens int
	if err := db.QueryRow(ctx, `SELECT (SELECT COUNT(*) FROM login_attempts), (SELECT COUNT(*) FROM access_tokens)`).Scan(&attempts, &tokens); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || tokens != 0 {
		t.Fatalf("after the housekeeping: %d attempts, %d tokens; want alice's attempt alone", attempts, tokens)
	}
}
