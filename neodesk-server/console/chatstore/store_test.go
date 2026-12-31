package chatstore

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// clock is a test clock that moves when told.
type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }
func newClock() *clock               { return &clock{t: time.Date(2026, 11, 25, 9, 0, 0, 0, time.UTC)} }

// must is v, and a failed test (a panic) on an error.
func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

var (
	anna = User(5, "anna")
	ben  = User(6, "ben")
	cleo = User(8, "cleo")
	dev1 = Device("dev1", "reception-01")
)

// addAccounts adds the accounts of anna, ben and cleo.
func addAccounts(t *testing.T, s *Store) {
	t.Helper()
	for id, name := range map[int64]string{5: "anna", 6: "ben", 8: "cleo"} {
		if _, err := s.db.Exec(context.Background(), `INSERT INTO users (id, username, password_hash, role) VALUES (?, ?, 'x', 'operator')`, id, name); err != nil {
			t.Fatal(err)
		}
	}
}

// each runs fn on a fresh store on every database and every way the
// database came to be: made by the console, by the API server (which
// made chat_messages first) or by the old Node console.
func each(t *testing.T, fn func(t *testing.T, s *Store, c *clock)) {
	storetest.EachOrigin(t, func(t *testing.T, db *store.DB, _ storetest.Origin) {
		if err := Ensure(context.Background(), db); err != nil {
			t.Fatal(err)
		}
		if err := Ensure(context.Background(), db); err != nil {
			t.Fatalf("a second run: %v", err)
		}
		c := newClock()
		fn(t, New(db, c.now), c)
	})
}

func post(t *testing.T, s *Store, conv string, from Party, text string) Message {
	t.Helper()
	return must(s.Post(context.Background(), Message{ConversationID: conv, From: from, Text: text}, nil))
}

// TestReadStateIsPerAccount: what one account reads stays unread for
// every other account (L492: one read flag for everyone before), its own
// messages are never unread for it, and a mark only moves forward.
// A console whose chat messages can't be read still starts: only the first
// run looks at them.
func TestEnsureReadsTheMessagesOnlyOnce(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "chat.sqlite3")
	db := must(store.OpenSQLite(path))
	if err := Ensure(ctx, db); err != nil {
		t.Fatal(err)
	}
	var root, size int64
	if err := db.QueryRow(ctx, `SELECT rootpage, (SELECT page_size FROM pragma_page_size) FROM sqlite_master WHERE name = 'chat_messages'`).Scan(&root, &size); err != nil {
		t.Fatal(err)
	}
	db.Close()
	f := must(os.OpenFile(path, os.O_RDWR, 0))
	must(f.WriteAt(bytes.Repeat([]byte{0xff}, int(size)), (root-1)*size))
	f.Close()

	db = must(store.OpenSQLite(path))
	defer db.Close()
	if _, err := db.Exec(ctx, `SELECT MAX(id) FROM chat_messages`); err == nil {
		t.Fatal("the table isn't damaged")
	}
	if err := Ensure(ctx, db); err != nil {
		t.Errorf("the second start: %v", err)
	}
}

func TestReadStateIsPerAccount(t *testing.T) {
	each(t, func(t *testing.T, s *Store, _ *clock) {
		ctx := context.Background()
		post(t, s, "dev1", dev1, "my printer stopped")
		post(t, s, "dev1", dev1, "it blinks red")
		mine := post(t, s, "dev1", anna, "looking at it")

		count := func(who Party) int {
			return must(s.Unread(ctx, who, []string{"dev1"}))["dev1"]
		}
		if a, b := count(anna), count(ben); a != 2 || b != 3 {
			t.Fatalf("unread: anna %d, ben %d; want 2 (not her own) and 3", a, b)
		}
		if n := must(s.MarkRead(ctx, "dev1", ben, 0)); n != mine.ID {
			t.Errorf("ben's mark %d, want the newest %d", n, mine.ID)
		}
		if a, b := count(anna), count(ben); a != 2 || b != 0 {
			t.Errorf("after ben read: anna %d, ben %d; want 2 and 0", a, b)
		}
		// An older mark (another tab that was behind) doesn't move it back
		if n := must(s.MarkRead(ctx, "dev1", ben, 1)); n != mine.ID {
			t.Errorf("ben's mark went back to %d", n)
		}
		// The device reads the console's messages
		if d := count(dev1); d != 1 {
			t.Errorf("the device's unread: %d, want anna's one", d)
		}
	})
}

// TestHistoryBeforeTheUpgradeIsRead: messages stored before the chat of
// version 2 count as read for everyone and make closed conversations, so
// an update doesn't flood the inbox; what comes after counts.
func TestHistoryBeforeTheUpgradeIsRead(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		if err := Ensure(ctx, db); err != nil {
			t.Fatal(err)
		}
		// Ensure ran once on an empty table; this store's baseline is the
		// newest message of a database that had history
		for _, text := range []string{"old one", "old two"} {
			if _, err := db.Exec(ctx, `INSERT INTO chat_messages (conversation_id, from_id, from_name, text) VALUES ('dev1', 'dev1', 'reception-01', ?)`, text); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Exec(ctx, `UPDATE chat_settings SET value = (SELECT CAST(MAX(id) AS TEXT) FROM chat_messages) WHERE key = 'read_baseline'`); err != nil {
			t.Fatal(err)
		}
		s := New(db, newClock().now)
		if n := must(s.Unread(ctx, anna, nil))["dev1"]; n != 0 {
			t.Errorf("old history unread: %d", n)
		}
		c := must(s.Conversation(ctx, "dev1"))
		if c.State != StateClosed || c.WaitingSinceMs != 0 {
			t.Errorf("old conversation: %+v, want closed and not waiting", c)
		}
		post(t, s, "dev1", dev1, "new")
		if n := must(s.Unread(ctx, anna, nil))["dev1"]; n != 1 {
			t.Errorf("unread after a new message: %d, want 1", n)
		}
		if c := must(s.Conversation(ctx, "dev1")); c.State != StateOpen || c.WaitingSinceMs == 0 {
			t.Errorf("after a new message: %+v, want open and waiting", c)
		}
	})
}

// TestEditAndDelete: a sender edits within 24 hours, nobody else does;
// the sender or an admin deletes, which leaves a deleted mark without
// text for everyone; the trail keeps every old text.
func TestEditAndDelete(t *testing.T) {
	each(t, func(t *testing.T, s *Store, c *clock) {
		ctx := context.Background()
		m := post(t, s, DirectID(5, 6), anna, "helo")
		if _, err := s.Edit(ctx, m.ID, ben, "hijacked"); !errors.Is(err, ErrNotAllowed) {
			t.Errorf("ben edits anna's message: %v", err)
		}
		edited := must(s.Edit(ctx, m.ID, anna, "hello"))
		if edited.Text != "hello" || edited.EditedMs == 0 {
			t.Errorf("edited: %+v", edited)
		}
		c.add(25 * time.Hour)
		if _, err := s.Edit(ctx, m.ID, anna, "too late"); !errors.Is(err, ErrTooLate) {
			t.Errorf("an edit after 25 hours: %v", err)
		}
		if _, err := s.Delete(ctx, m.ID, ben, false); !errors.Is(err, ErrNotAllowed) {
			t.Errorf("ben deletes anna's message: %v", err)
		}
		gone := must(s.Delete(ctx, m.ID, anna, false))
		if !gone.Deleted() || gone.Text != "" {
			t.Errorf("deleted: %+v", gone)
		}
		if _, err := s.Delete(ctx, m.ID, anna, false); !errors.Is(err, ErrDeleted) {
			t.Errorf("a second delete: %v", err)
		}
		other := post(t, s, DirectID(5, 6), ben, "secret")
		if _, err := s.Delete(ctx, other.ID, cleo, true); err != nil {
			t.Errorf("an admin deletes: %v", err)
		}
		history := must(s.History(ctx, DirectID(5, 6), 0, 50))
		if len(history) != 2 || !history[0].Deleted() || history[0].Text != "" || !history[1].Deleted() {
			t.Errorf("history after deletes: %+v", history)
		}
		trail := must(s.Trail(ctx, m.ID))
		if len(trail) != 2 || trail[0].Action != "edit" || trail[0].OldText != "helo" || trail[1].Action != "delete" || trail[1].OldText != "hello" || trail[1].Actor != anna {
			t.Errorf("trail: %+v", trail)
		}
		if trail := must(s.Trail(ctx, other.ID)); len(trail) != 1 || trail[0].OldText != "secret" || trail[0].Actor.Name != "cleo" {
			t.Errorf("the admin's delete in the trail: %+v", trail)
		}
		// Deleted messages don't count as unread
		if n := must(s.Unread(ctx, cleo, nil))[DirectID(5, 6)]; n != 0 {
			t.Errorf("deleted messages unread: %d", n)
		}
	})
}

// TestSupportConversation: a device's message opens the conversation and
// starts the wait, an answer ends it, a closed conversation opens again
// without its assignee when the person writes again, and the waits past a
// time are listed once until mailed.
func TestSupportConversation(t *testing.T) {
	each(t, func(t *testing.T, s *Store, c *clock) {
		ctx := context.Background()
		first := post(t, s, "dev1", dev1, "help")
		conv := must(s.Conversation(ctx, "dev1"))
		if conv.Kind != ConvSupport || conv.State != StateOpen || conv.WaitingSinceMs != first.CreatedMs || conv.LastMessageID != first.ID {
			t.Fatalf("after the device wrote: %+v", conv)
		}
		c.add(20 * time.Minute)
		due := must(s.Unanswered(ctx, c.now().Add(-15*time.Minute).UnixMilli()))
		if len(due) != 1 || due[0].ID != "dev1" {
			t.Errorf("unanswered: %+v", due)
		}
		if err := s.MarkMailed(ctx, "dev1", due[0].WaitingSinceMs); err != nil {
			t.Fatal(err)
		}
		if due := must(s.Unanswered(ctx, c.now().UnixMilli())); len(due) != 0 {
			t.Errorf("unanswered after the mail: %+v", due)
		}
		must(s.Assign(ctx, "dev1", 5))
		post(t, s, "dev1", anna, "on it")
		if conv := must(s.Conversation(ctx, "dev1")); conv.WaitingSinceMs != 0 || conv.AssigneeID != 5 {
			t.Errorf("after the answer: %+v", conv)
		}
		closed := must(s.Close(ctx, "dev1", "anna", "printer driver"))
		if closed.State != StateClosed || closed.CloseNote != "printer driver" {
			t.Errorf("closed: %+v", closed)
		}
		if open := must(s.List(ctx, Filter{Kinds: []string{ConvSupport}, State: StateOpen})); len(open) != 0 {
			t.Errorf("open after closing: %+v", open)
		}
		post(t, s, "dev1", dev1, "again")
		conv = must(s.Conversation(ctx, "dev1"))
		if conv.State != StateOpen || conv.AssigneeID != 0 || conv.CloseNote != "" || conv.WaitingSinceMs == 0 {
			t.Errorf("after the person wrote again: %+v", conv)
		}
		mine := must(s.List(ctx, Filter{Kinds: []string{ConvSupport}, Assignee: 5}))
		unassigned := must(s.List(ctx, Filter{Kinds: []string{ConvSupport}, Assignee: -1, State: StateOpen}))
		if len(mine) != 0 || len(unassigned) != 1 {
			t.Errorf("mine %d, unassigned %d; want 0 and 1", len(mine), len(unassigned))
		}
		if _, err := s.Assign(ctx, DirectID(5, 6), 5); !errors.Is(err, ErrNotFound) {
			t.Errorf("assigning a direct conversation: %v", err)
		}
	})
}

// TestAnActionKeepsAMessageThatComesInMeanwhile: a device writes between
// the moment an action read the conversation and the moment it saves it.
// The message still counts as the last one, and as waiting for an answer.
func TestAnActionKeepsAMessageThatComesInMeanwhile(t *testing.T) {
	each(t, func(t *testing.T, s *Store, c *clock) {
		ctx := context.Background()
		post(t, s, "dev1", dev1, "help")
		must(s.Close(ctx, "dev1", "anna", ""))
		// Reopen asks for the time twice: to read the conversation, then to save it
		var again Message
		asked := 0
		s.now = func() time.Time {
			if asked++; asked == 2 {
				again = post(t, s, "dev1", dev1, "it is back")
			}
			return c.now()
		}
		conv := must(s.Reopen(ctx, "dev1"))
		if again.ID == 0 {
			t.Fatal("no message came in between")
		}
		if conv.State != StateOpen || conv.WaitingSinceMs != again.CreatedMs || conv.LastMessageID != again.ID {
			t.Errorf("after the message and the reopening: %+v", conv)
		}
	})
}

// TestAWaitAfterAnAnswerGetsItsOwnMail: somebody answers while the mail
// about the wait goes out, and the person writes again.
func TestAWaitAfterAnAnswerGetsItsOwnMail(t *testing.T) {
	each(t, func(t *testing.T, s *Store, c *clock) {
		ctx := context.Background()
		first := post(t, s, "dev1", dev1, "help")
		post(t, s, "dev1", anna, "on it")
		must(s.Conversation(ctx, "dev1"))
		if err := s.MarkMailed(ctx, "dev1", first.CreatedMs); err != nil {
			t.Fatal(err)
		}
		c.add(time.Minute)
		post(t, s, "dev1", dev1, "still broken")
		if due := must(s.Unanswered(ctx, c.now().UnixMilli())); len(due) != 1 {
			t.Errorf("unanswered after the second message: %+v", due)
		}
	})
}

// TestAFailedGroupChangeKeepsTheGroup: when a new member can't be saved,
// the group keeps its title and everyone who was in it.
func TestAFailedGroupChangeKeepsTheGroup(t *testing.T) {
	each(t, func(t *testing.T, s *Store, _ *clock) {
		ctx := context.Background()
		g := must(s.NewGroup(ctx, "Night shift", 5, []int64{6}))
		must(s.db.Exec(ctx, s.db.Pick(
			`CREATE TRIGGER no_cleo BEFORE INSERT ON chat_members WHEN NEW.account_id = 8 BEGIN SELECT RAISE(ABORT, 'disk I/O error'); END`,
			`ALTER TABLE chat_members ADD CONSTRAINT no_cleo CHECK (account_id <> 8)`)))
		if _, err := s.SetGroup(ctx, g.ID, "Day shift", []int64{5, 8}); err == nil {
			t.Fatal("the change went through")
		}
		if m := must(s.Members(ctx, g.ID)); !slices.Equal(m, []int64{5, 6}) {
			t.Errorf("members after the failure: %v, want 5 and 6", m)
		}
		if after := must(s.Conversation(ctx, g.ID)); after.Title != "Night shift" {
			t.Errorf("title after the failure: %q", after.Title)
		}
	})
}

// TestDirectAndGroups: a direct conversation has one id for both people
// whichever writes first, and only they are its members; a group's
// members are listed for them only.
func TestDirectAndGroups(t *testing.T) {
	each(t, func(t *testing.T, s *Store, _ *clock) {
		ctx := context.Background()
		a := must(s.Direct(ctx, 6, 5))
		if a.ID != "dm:5:6" || a.Kind != ConvDirect {
			t.Errorf("direct: %+v", a)
		}
		if ok := must(s.IsMember(ctx, "dm:5:6", 8)); ok {
			t.Error("cleo is a member of anna and ben's conversation")
		}
		if ok := must(s.IsMember(ctx, "dm:5:6", 6)); !ok {
			t.Error("ben is no member of his own conversation")
		}
		g := must(s.NewGroup(ctx, " Night shift ", 5, []int64{6}))
		if g.Title != "Night shift" || g.Kind != ConvGroup {
			t.Errorf("group: %+v", g)
		}
		if m := must(s.Members(ctx, g.ID)); !slices.Equal(m, []int64{5, 6}) {
			t.Errorf("members: %v", m)
		}
		post(t, s, g.ID, anna, "hi")
		post(t, s, "dm:5:6", ben, "yo")
		forCleo := must(s.List(ctx, Filter{Kinds: []string{ConvDirect, ConvGroup}, Member: 8}))
		forBen := must(s.List(ctx, Filter{Kinds: []string{ConvDirect, ConvGroup}, Member: 6}))
		if len(forCleo) != 0 || len(forBen) != 2 {
			t.Errorf("cleo sees %d, ben %d; want 0 and 2", len(forCleo), len(forBen))
		}
		if _, err := s.Direct(ctx, 5, 5); err == nil {
			t.Error("a direct conversation with oneself")
		}
	})
}

// TestReactionsAndReplies: reactions are kept per person and emoji, come
// back with the history and go with a second "off"; a reply names a
// message of its own conversation only.
func TestReactionsAndReplies(t *testing.T) {
	each(t, func(t *testing.T, s *Store, _ *clock) {
		ctx := context.Background()
		m := post(t, s, "dev1", dev1, "thanks")
		must(s.React(ctx, m.ID, anna, "👍", true))
		must(s.React(ctx, m.ID, anna, "👍", true))
		got := must(s.React(ctx, m.ID, ben, "👍", true))
		if who := got.Reactions["👍"]; len(who) != 2 || who[0].Name != "anna" {
			t.Errorf("reactions: %+v", got.Reactions)
		}
		got = must(s.React(ctx, m.ID, anna, "👍", false))
		if who := got.Reactions["👍"]; len(who) != 1 || who[0] != ben {
			t.Errorf("after anna took hers back: %+v", got.Reactions)
		}
		reply := must(s.Post(ctx, Message{ConversationID: "dev1", From: anna, Text: "you're welcome", ReplyTo: m.ID}, nil))
		elsewhere := must(s.Post(ctx, Message{ConversationID: "dev2", From: anna, Text: "x", ReplyTo: m.ID}, nil))
		if reply.ReplyTo != m.ID || elsewhere.ReplyTo != 0 {
			t.Errorf("reply to %d, from another conversation %d", reply.ReplyTo, elsewhere.ReplyTo)
		}
		history := must(s.History(ctx, "dev1", 0, 10))
		if len(history) != 2 || history[0].Reactions["👍"][0] != ben || history[1].ReplyTo != m.ID {
			t.Errorf("history: %+v", history)
		}
		if _, err := s.Post(ctx, Message{ConversationID: "dev1", From: anna, Text: "  "}, nil); !errors.Is(err, ErrEmpty) {
			t.Errorf("an empty message: %v", err)
		}
		file := must(s.Post(ctx, Message{ConversationID: "dev1", From: anna, Attachments: []Attachment{{ID: "ab", Name: "shot.png", Type: "image/png", Size: 3}}}, nil))
		if got := must(s.Get(ctx, file.ID)); got.Text != "" || len(got.Attachments) != 1 || got.Attachments[0].Name != "shot.png" {
			t.Errorf("a file without text: %+v", got)
		}
	})
}

// TestPostThroughTheAPIServer: a message posted through an InsertFunc (the
// relay's, which reaches CDAP agents) is stored with the API server's
// columns of version 1 and the details of version 2.
func TestPostThroughTheAPIServer(t *testing.T) {
	each(t, func(t *testing.T, s *Store, _ *clock) {
		ctx := context.Background()
		var calls []string
		insert := func(ctx context.Context, conv, fromID, fromName, toID, text string) (int64, error) {
			calls = append(calls, conv+"|"+fromID+"|"+fromName+"|"+toID+"|"+text)
			return s.db.Insert(ctx, `INSERT INTO chat_messages (conversation_id, from_id, from_name, to_id, text) VALUES (?, ?, ?, ?, ?)`, conv, fromID, fromName, toID, text)
		}
		m := must(s.Post(ctx, Message{ConversationID: "dev1", From: anna, Text: "hi", ClientID: "c1"}, insert))
		if !slices.Equal(calls, []string{"dev1|operator|anna|dev1|hi"}) {
			t.Errorf("API calls: %q", calls)
		}
		got := must(s.Get(ctx, m.ID))
		if got.From != anna || got.ClientID != "c1" || got.CreatedMs == 0 {
			t.Errorf("stored: %+v", got)
		}
	})
}

// failUpdates makes every UPDATE of chat_messages fail from now on, as a
// busy database would after the row went in.
func failUpdates(t *testing.T, db *store.DB) {
	t.Helper()
	ctx := context.Background()
	queries := []string{`CREATE TRIGGER chat_updates_fail BEFORE UPDATE ON chat_messages BEGIN SELECT RAISE(ABORT, 'database is locked'); END`}
	if db.IsPostgres() {
		queries = []string{
			`CREATE FUNCTION chat_updates_fail() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'database is busy'; END $$ LANGUAGE plpgsql`,
			`CREATE TRIGGER chat_updates_fail BEFORE UPDATE ON chat_messages FOR EACH ROW EXECUTE FUNCTION chat_updates_fail()`,
		}
	}
	for _, q := range queries {
		if _, err := db.Exec(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// TestAPostWhoseDetailsFailKeepsItsID: when the API server took the row
// and storing the details fails after that, Post says so with
// ErrPartlyStored and gives the message with the row's id, so the hub can
// hand it on once instead of failing a send that is already stored (#599).
func TestAPostWhoseDetailsFailKeepsItsID(t *testing.T) {
	each(t, func(t *testing.T, s *Store, _ *clock) {
		ctx := context.Background()
		insert := func(ctx context.Context, conv, fromID, fromName, toID, text string) (int64, error) {
			id, err := s.db.Insert(ctx, `INSERT INTO chat_messages (conversation_id, from_id, from_name, to_id, text) VALUES (?, ?, ?, ?, ?)`, conv, fromID, fromName, toID, text)
			failUpdates(t, s.db)
			return id, err
		}
		m, err := s.Post(ctx, Message{ConversationID: "dev1", From: anna, Text: "hi", ClientID: "c1"}, insert)
		if !errors.Is(err, ErrPartlyStored) {
			t.Fatalf("error %v, want ErrPartlyStored", err)
		}
		var rowID int64
		if err := s.db.QueryRow(ctx, `SELECT id FROM chat_messages WHERE text = 'hi'`).Scan(&rowID); err != nil {
			t.Fatal(err)
		}
		if m.ID != rowID || m.Text != "hi" || m.ClientID != "c1" || m.From != anna {
			t.Errorf("message %+v, want the row's id %d with what was posted", m, rowID)
		}
	})
}

// TestCanned: an account sees the shared replies and its own, not other
// accounts' own.
func TestCanned(t *testing.T) {
	each(t, func(t *testing.T, s *Store, _ *clock) {
		ctx := context.Background()
		must(s.AddCanned(ctx, 0, 1, "Restart", "Please restart the computer."))
		must(s.AddCanned(ctx, 5, 5, "anna's", "Hi, Anna here."))
		must(s.AddCanned(ctx, 6, 6, "ben's", "Hi, Ben here."))
		list := must(s.CannedFor(ctx, 5))
		var titles []string
		for _, c := range list {
			titles = append(titles, c.Title)
		}
		if !slices.Equal(titles, []string{"anna's", "Restart"}) {
			t.Errorf("anna's replies: %q", titles)
		}
		if _, err := s.AddCanned(ctx, 0, 1, "", "x"); !errors.Is(err, ErrEmpty) {
			t.Errorf("a reply without a title: %v", err)
		}
	})
}

// TestAMessageCommittedLateIsApplied: PostgreSQL can show a message after
// one with a higher id. Its conversation still waits for an answer, and it
// is applied once: a conversation closed after that stays closed.
func TestAMessageCommittedLateIsApplied(t *testing.T) {
	each(t, func(t *testing.T, s *Store, _ *clock) {
		ctx := context.Background()
		arrive := func(id int64, device string) {
			t.Helper()
			if _, err := s.db.Exec(ctx, `INSERT INTO chat_messages (id, conversation_id, from_id, from_name, to_id, text) VALUES (?, ?, ?, '', '', 'help')`, id, device, device); err != nil {
				t.Fatal(err)
			}
			if err := s.CatchUp(ctx); err != nil {
				t.Fatal(err)
			}
		}
		arrive(1002, "dev2")
		arrive(1001, "dev1")
		for _, id := range []string{"dev1", "dev2"} {
			if c := must(s.Conversation(ctx, id)); c.WaitingSinceMs == 0 {
				t.Errorf("%s is not waiting: %+v", id, c)
			}
		}
		arrive(1004, "dev2")
		if _, err := s.Close(ctx, "dev1", "anna", ""); err != nil {
			t.Fatal(err)
		}
		if c := must(s.Conversation(ctx, "dev1")); c.State != StateClosed || c.WaitingSinceMs != 0 {
			t.Errorf("a message applied before was applied again: %+v", c)
		}
	})
}
