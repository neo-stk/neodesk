package db

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/httpx"
)

// execEither runs the statement of the database's engine.
func execEither(t *testing.T, database Database, sqlite, postgres string, args ...any) {
	t.Helper()
	var err error
	switch d := database.(type) {
	case *SQLiteDB:
		_, err = d.db.Exec(sqlite, args...)
	case *PostgresDB:
		_, err = d.pool.Exec(context.Background(), postgres, args...)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// TestCleanupExpiredClientSessions: a session of a desktop app goes seven
// days after it expired or after the last use of a revoked one; a session
// in use stays, however old it is.
func TestCleanupExpiredClientSessions(t *testing.T) {
	freshStores(t, func(t *testing.T, database Database) {
		user := &User{Username: "ann", PasswordHash: "x", Role: "viewer"}
		if err := database.CreateUser(user); err != nil {
			t.Fatal(err)
		}
		stamp := func(n int) string { return time.Now().UTC().AddDate(0, 0, n).Format("2006-01-02 15:04:05") }
		for _, s := range []struct {
			hash             string
			expires, used    int
			revoked, deleted bool
		}{
			{"in use", 1, -400, false, false},
			{"expired", -6, -30, false, false},
			{"expired long ago", -8, -30, false, true},
			{"revoked", 30, -6, true, false},
			{"revoked long ago", 30, -8, true, true},
		} {
			session := &ClientSession{TokenHash: s.hash, UserID: user.ID, ClientID: "D1", ClientUUID: "u1", ExpiresAt: httpx.TimeOf(time.Now().AddDate(0, 0, 1))}
			if err := database.CreateClientSession(session); err != nil {
				t.Fatal(err)
			}
			if err := database.TouchClientSession(session.ID, stamp(s.expires), stamp(s.used)); err != nil {
				t.Fatal(err)
			}
			if s.revoked {
				if err := database.RevokeClientSessionByTokenHash(s.hash); err != nil {
					t.Fatal(err)
				}
			}
			n, err := database.CleanupExpiredClientSessions()
			if err != nil || (n == 1) != s.deleted {
				t.Errorf("%s: %d sessions deleted (%v), want it gone: %v", s.hash, n, err, s.deleted)
			}
		}
	})
}

// TestCleanupOldTelemetryCommands: commands older than the limit go when
// they are finished or expired, and stay while a device can still answer.
func TestCleanupOldTelemetryCommands(t *testing.T) {
	freshStores(t, func(t *testing.T, database Database) {
		days := func(n int) time.Time { return time.Now().UTC().AddDate(0, 0, n) }
		for _, c := range []struct {
			name             string
			created, expires int
			finished         bool
			deleted          bool
		}{
			{"young and finished", -89, -88, true, false},
			{"old and finished", -91, 30, true, true},
			{"old and expired", -100, -91, false, true},
			{"old and still open", -91, 30, false, false},
		} {
			id, err := database.QueueTelemetryCommand(&TelemetryCommand{DeviceID: "D1", Command: "collect.metrics", Args: `{}`, ExpiresAt: httpx.TimeOf(days(c.expires))})
			if err != nil {
				t.Fatal(err)
			}
			if c.finished {
				if err := database.CompleteTelemetryCommand("D1", id, "completed", `{}`); err != nil {
					t.Fatal(err)
				}
			}
			var created any = days(c.created)
			if _, ok := database.(*SQLiteDB); ok {
				created = days(c.created).Format("2006-01-02 15:04:05")
			}
			execEither(t, database, `UPDATE device_telemetry_commands SET created_at = ? WHERE id = ?`,
				`UPDATE device_telemetry_commands SET created_at = $1 WHERE id = $2`, created, id)
			n, err := database.CleanupOldTelemetryCommands(TelemetryCommandRetentionDays * 24 * time.Hour)
			if err != nil || (n == 1) != c.deleted {
				t.Errorf("%s: %d commands deleted (%v), want it gone: %v", c.name, n, err, c.deleted)
			}
		}
	})
}

// TestCleanupGoesOnUntilNoOldRowIsLeft: more old rows than one portion takes
// go in the same run, and the younger ones stay.
func TestCleanupGoesOnUntilNoOldRowIsLeft(t *testing.T) {
	before := cleanupPortion
	cleanupPortion = 2
	t.Cleanup(func() { cleanupPortion = before })
	freshStores(t, func(t *testing.T, database Database) {
		user := &User{Username: "ann", PasswordHash: "x", Role: "viewer"}
		if err := database.CreateUser(user); err != nil {
			t.Fatal(err)
		}
		for i := range 7 {
			expires := time.Now().UTC().AddDate(0, 0, -30)
			if i >= 5 {
				expires = time.Now().UTC().AddDate(0, 0, 30)
			}
			if err := database.CreateClientSession(&ClientSession{TokenHash: fmt.Sprint(i), UserID: user.ID, ExpiresAt: httpx.TimeOf(expires)}); err != nil {
				t.Fatal(err)
			}
		}
		for _, want := range []int64{5, 0} {
			if n, err := database.CleanupExpiredClientSessions(); err != nil || n != want {
				t.Errorf("%d sessions deleted (%v), want %d", n, err, want)
			}
		}
	})
}
