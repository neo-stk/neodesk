package audit

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

func storeForTest(t *testing.T) db.Database {
	t.Helper()
	database, err := db.OpenSQLite(filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Migrate(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	return database
}

// TestEventsOutliveTheLogger: with a store, what was logged is read back
// at once, paged and counted by action, and a logger made at the next
// start reads the same events (L91, L126).
func TestEventsOutliveTheLogger(t *testing.T) {
	database := storeForTest(t)
	first := NewLogger("")
	first.UseStore(database)
	first.Log(ActionAuthLoginFailed, "203.0.113.7", "alice", map[string]string{"reason": "wrong password"})
	first.Log(ActionPeerBanned, "alice", "123456789", map[string]string{"reason": "spam"})
	first.Log(ActionAuthLoginFailed, "203.0.113.8", "bob", nil)

	events, total, err := first.Page(ActionAuthLoginFailed, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(events) != 1 || events[0].Target != "alice" || events[0].Details["reason"] != "wrong password" {
		t.Fatalf("page 2 of the failed sign-ins: %+v of %d", events, total)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	restarted := NewLogger("")
	restarted.UseStore(database)
	defer restarted.Close()
	if _, got, err := restarted.Page("", 0, 0); err != nil || got != 3 {
		t.Fatalf("after a restart: %d events, want 3 (%v)", got, err)
	}
	recent := restarted.Recent(10)
	if len(recent) != 3 || recent[0].Target != "bob" || recent[1].Actor != "alice" || recent[2].Action != ActionAuthLoginFailed {
		t.Fatalf("after a restart: %+v", recent)
	}
	if time.Since(recent[0].Timestamp.Time) > time.Minute {
		t.Errorf("timestamp %v", recent[0].Timestamp)
	}
}

// TestWriterPrunesOldEvents: the writer deletes events older than
// RetentionDays when it starts.
func TestWriterPrunesOldEvents(t *testing.T) {
	database := storeForTest(t)
	old := time.Now().AddDate(0, 0, -RetentionDays-1)
	young := time.Now().AddDate(0, 0, -RetentionDays+1)
	if err := database.AddServerEvents([]*db.ServerEvent{
		{Time: old, Action: string(ActionConfigChanged), Actor: "alice", Target: "old"},
		{Time: young, Action: string(ActionConfigChanged), Actor: "alice", Target: "young"},
	}); err != nil {
		t.Fatal(err)
	}
	l := NewLogger("")
	l.UseStore(database)
	defer l.Close()
	events := l.Recent(10)
	if len(events) != 1 || events[0].Target != "young" {
		t.Fatalf("after the start: %+v", events)
	}
}

// TestOnlyTheLeaseHolderPrunes: with several instances on one database,
// the writer of an instance without the prune lease keeps old events and
// still stores its own; the lease holder deletes them.
func TestOnlyTheLeaseHolderPrunes(t *testing.T) {
	database := storeForTest(t)
	old := time.Now().AddDate(0, 0, -RetentionDays-1)
	if err := database.AddServerEvents([]*db.ServerEvent{
		{Time: old, Action: string(ActionConfigChanged), Actor: "alice", Target: "old"},
	}); err != nil {
		t.Fatal(err)
	}
	other := NewLogger("")
	other.UseStoreLeased(database, func() bool { return false })
	other.Log(ActionConfigChanged, "bob", "new", nil)
	if events := other.Recent(10); len(events) != 2 {
		t.Fatalf("without the lease: %+v, want the old event kept and the new one stored", events)
	}
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}

	holder := NewLogger("")
	holder.UseStoreLeased(database, func() bool { return true })
	defer holder.Close()
	if events := holder.Recent(10); len(events) != 1 || events[0].Target != "new" {
		t.Fatalf("with the lease: %+v, want only the new event", events)
	}
}

// TestWriterKeepsEventsForTheSetRetention: the writer reads the days from
// the server's settings; 0 keeps every event, 5 deletes what is older.
func TestWriterKeepsEventsForTheSetRetention(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  []string
	}{
		{"0", []string{"young", "old", "older"}},
		{"5", []string{"young"}},
		{"200", []string{"young", "old"}},
		{"nonsense", []string{"young", "old"}},
	} {
		t.Run(tc.value, func(t *testing.T) {
			database := storeForTest(t)
			if err := database.SetConfig(RetentionKey, tc.value); err != nil {
				t.Fatal(err)
			}
			if err := database.AddServerEvents([]*db.ServerEvent{
				{Time: time.Now().AddDate(0, 0, -400), Action: string(ActionConfigChanged), Actor: "alice", Target: "older"},
				{Time: time.Now().AddDate(0, 0, -60), Action: string(ActionConfigChanged), Actor: "alice", Target: "old"},
				{Time: time.Now().AddDate(0, 0, -1), Action: string(ActionConfigChanged), Actor: "alice", Target: "young"},
			}); err != nil {
				t.Fatal(err)
			}
			l := NewLogger("")
			l.UseStore(database)
			defer l.Close()
			var got []string
			for _, e := range l.Recent(10) {
				got = append(got, e.Target)
			}
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("kept %v, want %v", got, tc.want)
			}
		})
	}
}

// TestMissingRecordsAreCountedPerHour: the lost records of a device within
// an hour of the first are one entry, the next one makes a new entry, and
// another device has its own.
func TestMissingRecordsAreCountedPerHour(t *testing.T) {
	database := storeForTest(t)
	l := NewLogger("")
	l.UseStore(database)
	defer l.Close()
	for _, ago := range []time.Duration{61 * time.Minute, 59 * time.Minute} {
		device := map[bool]string{true: "a", false: "b"}[ago > time.Hour]
		if err := database.AddServerEvents([]*db.ServerEvent{{Time: time.Now().Add(-ago), Action: string(ActionAuditRecordsMissing),
			Actor: device, Target: device, Device: device, Details: map[string]string{"count": "4", "alarms": "4"}}}); err != nil {
			t.Fatal(err)
		}
	}
	for _, device := range []string{"a", "a", "b"} {
		if err := l.LogMissingRecord(device, "alarm", 0, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	for _, e := range l.RecentByAction(ActionAuditRecordsMissing, 10) {
		got = append(got, e.Target+e.Details["count"])
	}
	if want := "a2 b5 a4"; strings.Join(got, " ") != want {
		t.Errorf("entries %v, want %s", got, want)
	}
}
