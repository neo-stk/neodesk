package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/console/goapi"
	"github.com/neo-stk/neodesk/neodesk-server/console/store"
	"github.com/neo-stk/neodesk/neodesk-server/console/store/storetest"
)

// slowInsertAPI stores a message as the API server does, tells the event
// bus at once and answers the relay only after delay, as a busy server
// does (the API server publishes the event before it answers).
type slowInsertAPI struct {
	db     *store.DB
	events chan *goapi.Object
	delay  time.Duration
}

func (a *slowInsertAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/chat/messages") {
		w.WriteHeader(500)
		return
	}
	var m map[string]string
	body, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(body, &m)
	id, err := a.db.Insert(r.Context(), `INSERT INTO chat_messages (conversation_id, from_id, from_name, to_id, text) VALUES (?, ?, ?, ?, ?)`,
		m["conversation_id"], m["from_id"], m["from_name"], m["to_id"], m["text"])
	if err != nil {
		w.WriteHeader(500)
		return
	}
	a.events <- goapi.NewObject("type", "chat_message", "data", goapi.NewObject("id", fmt.Sprint(id)))
	time.Sleep(a.delay)
	_, _ = fmt.Fprintf(w, `{"id":%d}`, id)
}

// TestAnAgentDoesNotGetItsOwnMessageBack: the event of the agent's own
// message, which the API server stores, is skipped also when the API
// server answers the relay later than the event comes (the contract case
// ws-chat/agent-message once got the agent's message back on a busy CI
// runner).
func TestAnAgentDoesNotGetItsOwnMessageBack(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		relay, _ := hubRelay(t, db)
		api := &slowInsertAPI{db: db, events: make(chan *goapi.Object, 4), delay: 1200 * time.Millisecond}
		relay.relay.opts.API = goapi.New(api, goapi.WithTimeout(5*time.Second))
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			relay.relay.opts.Hub.WatchEvents(ctx, func(context.Context, string) (<-chan *goapi.Object, error) { return api.events, nil })
		}()
		defer func() { cancel(); close(api.events); <-done }()

		agent := relay.agent(t, "dev1")
		agent.takeAtLeast(1)
		agent.send(t, `{"type":"message","text":"from the agent","conversation_id":"dev1"}`)
		time.Sleep(2500 * time.Millisecond)
		for _, f := range agent.take() {
			if strings.Contains(f, `"type":"message"`) {
				t.Errorf("the agent got its own message back: %s", f)
			}
		}
		var stored int
		if err := db.QueryRow(context.Background(), `SELECT COUNT(*) FROM chat_messages WHERE text = 'from the agent'`).Scan(&stored); err != nil || stored != 1 {
			t.Errorf("stored %d, %v", stored, err)
		}
	})
}

// TestADeviceDoesNotGetItsOwnMessageBack: a message the device stored
// through the API server itself (POST /api/nd/chat/send, CDAP) reaches the
// operators of version 1 in its room when its event comes, and not the
// device's own socket of version 1, also when that socket opened before
// the event was handed on (the contract case ws-chat/agent-message as
// signed-out got the device API's message, #579).
func TestADeviceDoesNotGetItsOwnMessageBack(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		relay, _ := hubRelay(t, db)
		events := make(chan *goapi.Object, 4)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			relay.relay.opts.Hub.WatchEvents(ctx, func(context.Context, string) (<-chan *goapi.Object, error) { return events, nil })
		}()
		defer func() { cancel(); close(events); <-done }()

		agent := relay.agent(t, "dev1")
		anna := relay.open(t, "anna", "dev1")
		anna.takeType("history")
		agent.sync(t)
		agent.take()

		// The API server stores the device's message and tells the bus
		id, err := db.Insert(ctx, `INSERT INTO chat_messages (conversation_id, from_id, from_name, to_id, text) VALUES (?, ?, ?, ?, ?)`,
			"dev1", "dev1", "Front desk", "", "from the device api")
		if err != nil {
			t.Fatal(err)
		}
		events <- goapi.NewObject("type", "chat_message", "data", goapi.NewObject("id", fmt.Sprint(id)))

		got := anna.takeType("message")
		if len(got) != 1 || !strings.Contains(got[0], `"from":"dev1","from_name":"Front desk"`) || !strings.Contains(got[0], `"text":"from the device api"`) {
			t.Fatalf("the operator in the room got %q", got)
		}
		// The room's sockets get the message in one go, the agent first:
		// whatever it got comes before the answer to its hello
		agent.sync(t)
		for _, f := range agent.take() {
			if strings.Contains(f, "from the device api") {
				t.Errorf("the device got its own message back: %s", f)
			}
		}
	})
}

// failChatUpdates makes every UPDATE of chat_messages fail from now on,
// as a busy database would after the row went in.
func failChatUpdates(t *testing.T, db *store.DB) {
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

// TestAMessageWhoseDetailsFailGoesOutOnce: the API server stored a console
// user's message and told the event bus, then storing its details failed.
// The sender gets the message as sent, not "failed" (which it would
// retry into a second copy), and every socket gets it once: the event
// that comes after is skipped (#599).
func TestAMessageWhoseDetailsFailGoesOutOnce(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		relay, _ := hubRelay(t, db)
		hub := relay.relay.opts.Hub
		events := make(chan *goapi.Object, 4)
		hub.opts.Insert = func(ctx context.Context, conv, fromID, fromName, toID, text string) (int64, error) {
			id, err := db.Insert(ctx, `INSERT INTO chat_messages (conversation_id, from_id, from_name, to_id, text) VALUES (?, ?, ?, ?, ?)`, conv, fromID, fromName, toID, text)
			if err != nil {
				return 0, err
			}
			events <- goapi.NewObject("type", "chat_message", "data", goapi.NewObject("id", fmt.Sprint(id)))
			failChatUpdates(t, db)
			return id, nil
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			defer close(done)
			hub.WatchEvents(ctx, func(context.Context, string) (<-chan *goapi.Object, error) { return events, nil })
		}()
		defer func() { cancel(); close(events); <-done }()

		anna, dev1 := relay.v3(t, "anna"), relay.v3(t, "dev1")
		dev1.takeAtLeast(2)
		anna.take()
		anna.send(t, `{"type":"send","conversation_id":"dev1","text":"looking at it","client_id":"c7"}`)
		// The event's hand-on waits 750 ms: give it time to come
		time.Sleep(2 * time.Second)
		annaGot := anna.take()
		if got := frames(annaGot, "error"); len(got) != 0 {
			t.Errorf("anna got an error for a message that is stored: %v", got)
		}
		got := frames(annaGot, "message.new")
		if len(got) != 1 || textOf(got[0]) != "looking at it" || got[0]["message"].(map[string]any)["client_id"] != "c7" {
			t.Errorf("anna got %v, want her message once with its client id", got)
		}
		if got := frames(dev1.take(), "message.new"); len(got) != 1 || textOf(got[0]) != "looking at it" {
			t.Errorf("dev1 got %v, want the message once", got)
		}
	})
}
