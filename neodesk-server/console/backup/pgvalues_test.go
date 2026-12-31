package backup

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// TestValuesTakeTheirPostgresColumnsType: what a SQLite dump holds becomes
// what the PostgreSQL column takes, by the column's type; other values
// stay as they are.
func TestValuesTakeTheirPostgresColumnsType(t *testing.T) {
	ts := columnRule{kind: "timestamp"}
	for _, c := range []struct {
		name string
		rule columnRule
		in   any
		want any
		omit bool
	}{
		{"empty text in a timestamp", ts, "", nil, false},
		{"blank text in a timestamp", ts, "  ", nil, false},
		{"milliseconds in a timestamp", ts, float64(1796875806423), "2026-12-10T04:10:06.423Z", false},
		{"milliseconds as text in a timestamp", ts, "1796875806423", "2026-12-10T04:10:06.423Z", false},
		{"seconds in a timestamp", ts, float64(1796875806), "2026-12-10T04:10:06Z", false},
		{"an ISO time stays", ts, "2026-12-09T16:24:41.000Z", "2026-12-09T16:24:41.000Z", false},
		{"a SQLite time stays", ts, "2026-12-09 16:24:41", "2026-12-09 16:24:41", false},
		{"no time stays none", ts, nil, nil, false},
		{"empty text in a NOT NULL timestamp with a default", columnRule{kind: "timestamp", notNull: true, hasDefault: true}, "", nil, true},
		{"empty text in a NOT NULL timestamp without a default", columnRule{kind: "timestamp", notNull: true}, "", nil, false},
		{"milliseconds in a date", columnRule{kind: "date"}, float64(1796875806423), "2026-12-10", false},
		{"0 in a boolean", columnRule{kind: "boolean"}, float64(0), false, false},
		{"1 in a boolean", columnRule{kind: "boolean"}, float64(1), true, false},
		{"\"1\" in a boolean", columnRule{kind: "boolean"}, "1", true, false},
		{"empty text in a boolean", columnRule{kind: "boolean"}, "", nil, false},
		{"true in an integer", columnRule{kind: "integer"}, true, float64(1), false},
		{"empty text in an integer", columnRule{kind: "integer"}, "", nil, false},
		{"empty text in a number", columnRule{kind: "number"}, "", nil, false},
		{"text that is no JSON in a json column", columnRule{kind: "json"}, "not json", `"not json"`, false},
		{"JSON text stays", columnRule{kind: "json"}, `{"a":1}`, `{"a":1}`, false},
		{"empty text in a json column", columnRule{kind: "json"}, "", nil, false},
		{"text stays text", columnRule{}, "", "", false},
		{"a number in a text column stays", columnRule{}, float64(5), float64(5), false},
	} {
		got, omit := pgValue(c.rule, c.in)
		if got != c.want || omit != c.omit {
			t.Errorf("%s: %#v → %#v, left out %v; want %#v, %v", c.name, c.in, got, omit, c.want, c.omit)
		}
	}
}

// oldTimes makes a table with the times and flags the console's sessions
// have, which a restore leaves out themselves.
func oldTimes(t *testing.T, db *store.DB) {
	t.Helper()
	mustExec(t, db, db.Pick(`CREATE TABLE old_times (sid TEXT PRIMARY KEY, session_json TEXT NOT NULL, expires_at INTEGER NOT NULL,
			updated_at TEXT NOT NULL DEFAULT (datetime('now')), user_id INTEGER, username TEXT, created_at INTEGER, last_activity_at INTEGER,
			ended_at INTEGER, end_reason TEXT, is_active INTEGER NOT NULL DEFAULT 1, remembered INTEGER NOT NULL DEFAULT 0)`,
		`CREATE TABLE old_times (sid TEXT PRIMARY KEY, session_json TEXT NOT NULL, expires_at TIMESTAMPTZ NOT NULL,
			updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(), user_id INTEGER, username TEXT, created_at BIGINT, last_activity_at BIGINT,
			ended_at BIGINT, end_reason TEXT, is_active BOOLEAN NOT NULL DEFAULT TRUE, remembered BOOLEAN NOT NULL DEFAULT FALSE)`))
}

// Times a SQLite archive keeps as milliseconds restore into PostgreSQL's
// timestamp columns (#1083).
func TestTimesOfASQLiteArchiveRestoreIntoPostgres(t *testing.T) {
	dialects(t, func(t *testing.T, dialect string) {
		ctx := context.Background()
		in := newInstall(t, dialect)
		oldTimes(t, in.db)
		dump, err := branding.ParseJSON([]byte(`{"tables":{"old_times":[{"sid":"s1","session_json":"{}",` +
			`"expires_at":1796875806423,"updated_at":"","user_id":41,"username":"old-admin","created_at":1796875000000,` +
			`"last_activity_at":1796875800000,"ended_at":null,"end_reason":null,"is_active":1,"remembered":0}]}}`))
		if err != nil {
			t.Fatal(err)
		}
		res, err := importAllTables(ctx, in.db, dump, time.Now, nil, 0)
		if err != nil || len(res.Warnings) != 0 || !containsAll(res.Restored, "old_times") {
			t.Fatalf("restore: %+v %v", res, err)
		}
		expires := in.db.Pick(`SELECT expires_at FROM old_times WHERE sid = 's1'`,
			`SELECT CAST(EXTRACT(EPOCH FROM expires_at) * 1000 AS BIGINT) FROM old_times WHERE sid = 's1'`)
		var ms int64
		if err := in.db.QueryRow(ctx, expires).Scan(&ms); err != nil {
			t.Fatal(err)
		}
		if ms != 1796875806423 {
			t.Errorf("expires_at %d, want 1796875806423", ms)
		}
		var updated string
		if err := in.db.QueryRow(ctx, `SELECT CAST(updated_at AS TEXT) FROM old_times WHERE sid = 's1'`).Scan(&updated); err != nil {
			t.Fatal(err)
		}
		if dialect == "postgres" && updated == "" {
			t.Errorf("updated_at has no time; the column's default should have filled it")
		}
	})
}

// A PostgreSQL install's tables restore into SQLite: its booleans come as
// true and false, which SQLite's binding refused, so every table with a
// boolean column was lost.
func TestAPostgresDumpRestoresIntoSQLite(t *testing.T) {
	if os.Getenv(storetest.PostgresEnv) == "" {
		t.Skipf("%s is not set", storetest.PostgresEnv)
	}
	ctx := context.Background()
	from := newInstall(t, "postgres")
	from.seed(t)
	oldTimes(t, from.db)
	mustExec(t, from.db, `INSERT INTO old_times (sid, session_json, expires_at, user_id, is_active, remembered)
		VALUES ('s1', '{}', to_timestamp(1796875806.423), 50, TRUE, FALSE)`)
	raw, err := DumpAllTables(ctx, from.db)
	if err != nil {
		t.Fatal(err)
	}
	dump, err := branding.ParseJSON(raw.JSON)
	if err != nil {
		t.Fatal(err)
	}
	to := newInstall(t, "sqlite")
	oldTimes(t, to.db)
	res, err := importAllTables(ctx, to.db, dump, time.Now, nil, 0)
	if err != nil || len(res.Warnings) != 0 {
		t.Fatalf("restore: %+v %v", res, err)
	}
	var totp, active int
	var created string
	if err := to.db.QueryRow(ctx, `SELECT totp_enabled, created_at FROM users WHERE username = 'seed_admin'`).Scan(&totp, &created); err != nil {
		t.Fatalf("the account: %v", err)
	}
	if totp != 1 || !strings.HasPrefix(created, "2026-11-10") {
		t.Errorf("the account: totp_enabled %d, created_at %q", totp, created)
	}
	var expires int64
	if err := to.db.QueryRow(ctx, `SELECT expires_at, is_active FROM old_times WHERE sid = 's1'`).Scan(&expires, &active); err != nil {
		t.Fatalf("the session: %v", err)
	}
	if expires != 1796875806423 || active != 1 {
		t.Errorf("the session: expires_at %d, is_active %d", expires, active)
	}
}

// A row whose dump has an empty text for a NOT NULL column without a
// default (an expiry no time stands in for) is left out with a warning;
// the table's other rows restore.
func TestARowWithoutARequiredTimeIsLeftOutOnPostgres(t *testing.T) {
	needPostgres(t)
	ctx := context.Background()
	in := newInstall(t, "postgres")
	oldTimes(t, in.db)
	dump, err := branding.ParseJSON([]byte(`{"tables":{"old_times":[` +
		`{"sid":"kept","session_json":"{}","expires_at":1796875806423},` +
		`{"sid":"no-expiry","session_json":"{}","expires_at":""}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	res, err := importAllTables(ctx, in.db, dump, time.Now, nil, 0)
	if err != nil || !containsAll(res.Restored, "old_times") || len(res.Warnings) != 1 ||
		res.Warnings[0] != "Table old_times: 1 rows without a value for expires_at left out" {
		t.Fatalf("restore: %+v %v", res, err)
	}
	var sids string
	if err := in.db.QueryRow(ctx, `SELECT string_agg(sid, ',') FROM old_times`).Scan(&sids); err != nil {
		t.Fatal(err)
	}
	if sids != "kept" {
		t.Errorf("sessions %q, want kept", sids)
	}
}
