package users

import (
	"context"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// A name is taken out whole, also where a full stop, a hyphen or another
// joint of the sentence touches it, and never out of a longer name.
func TestNamesAreFoundAtTheEdgeOfASentence(t *testing.T) {
	m := newNameMatcher("bob", "bob@example.test")
	for text, want := range map[string]string{
		"Asked bob.":                     "Asked " + erasedName + ".",
		"Asked bob...":                   "Asked " + erasedName + "...",
		"bob-":                           erasedName + "-",
		"-bob said":                      "-" + erasedName + " said",
		"see .bob, then @bob: yes":       "see ." + erasedName + ", then @" + erasedName + ": yes",
		"Mailed Bob@example.test.":       "Mailed " + erasedName + ".",
		"bob. bob. bob.":                 erasedName + ". " + erasedName + ". " + erasedName + ".",
		"bob.smith, jim-bob and bob_2":   "bob.smith, jim-bob and bob_2",
		"x@bob, bob@other.test, bobby.":  "x@bob, bob@other.test, bobby.",
		"nbob@example.test, a.bob@x.org": "nbob@example.test, a.bob@x.org",
	} {
		if got := m.replace(text); got != want {
			t.Errorf("replace(%q) = %q, want %q", text, got, want)
		}
	}
}

// A table that could not be looked at is an error, for this read and every
// later one, never a table that is missing.
func TestAFailedLookIsNoMissingTable(t *testing.T) {
	c := newColumns(storetest.Migrated(t))
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	if rows, err := tableRows(ended, c, "tickets", `created_by = ?`, []string{"created_by"}, "ada"); err == nil {
		t.Errorf("a failed look answered %d rows and no error", len(rows))
	}
	if _, err := c.exec(context.Background(), "tickets", []string{"assigned_to"}, `UPDATE tickets SET assigned_to = '' WHERE id = 0`); err == nil {
		t.Error("the next statement ran as if nothing had failed")
	}
}

// The person goes from the list of who was connected when a computer's server
// was allowed; the others in it, a longer name and the rest of the event stay.
func TestErasureTakesThePersonOutOfWhoWasConnected(t *testing.T) {
	ctx, db := context.Background(), storetest.Migrated(t)
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS server_events (id INTEGER PRIMARY KEY, action TEXT NOT NULL, details TEXT NOT NULL)`,
		`INSERT INTO server_events (id, action, details) VALUES (1, 'server_allowed', '{"admin":"bob","connected_accounts":"bobby, bob, ann","connected_claimed":"bob"}')`,
		`INSERT INTO server_events (id, action, details) VALUES (2, 'server_withdrawn', '{"connected_accounts":"bobby"}')`,
		`INSERT INTO server_events (id, action, details) VALUES (3, 'server_withdrawn', '{"connected_claimed":"carol, bob"}')`,
	} {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := anonymiseConnected(ctx, newColumns(db), person{ID: 7, Username: "bob"}); err != nil || n != 2 {
		t.Fatalf("%d events, %v", n, err)
	}
	for id, want := range map[int]string{
		1: `{"admin":"bob","connected_accounts":"bobby, ` + erasedName + `, ann","connected_claimed":"` + erasedName + `"}`,
		2: `{"connected_accounts":"bobby"}`,
		3: `{"connected_claimed":"carol, ` + erasedName + `"}`,
	} {
		var got string
		if err := db.QueryRow(ctx, `SELECT details FROM server_events WHERE id = ?`, id).Scan(&got); err != nil || got != want {
			t.Errorf("event %d: %s, %v; want %s", id, got, err, want)
		}
	}
}
