package chat

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/chatstore"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// hubRelay is a relay with the chat of version 2 on a test database with
// the scope accounts: anna sees dev1, ben dev2, cleo (a viewer) dev1,
// admin every device.
func hubRelay(t *testing.T, db *store.DB) (*testRelay, *chatstore.Store) {
	t.Helper()
	hub, st := scopedHub(t, db, nil)
	return startRelay(t, RelayOptions{Scope: hub.opts.Scope, Hub: hub}), st
}

// v3 opens a socket of version 3 and takes its welcome.
func (tr *testRelay) v3(t *testing.T, who string) *testSocket {
	t.Helper()
	path := "/ws/chat-operator/panel?v=3"
	if strings.HasPrefix(who, "dev") {
		path = "/ws/chat/" + who + "?token=tok-" + who + "&v=3"
	}
	account := who
	if strings.HasPrefix(who, "dev") {
		account = ""
	}
	s, status := tr.dial(t, account, path)
	if s == nil {
		t.Fatalf("%s: refused with %d", who, status)
	}
	got := s.takeAtLeast(1)
	if !strings.Contains(got[0], `"type":"welcome"`) || !strings.Contains(got[0], `"v":3`) {
		t.Fatalf("%s: first frames %q", who, got)
	}
	var welcome struct {
		ServerTime string `json:"server_time"`
	}
	if json.Unmarshal([]byte(got[0]), &welcome) != nil || !isWireTime(welcome.ServerTime) {
		t.Fatalf("%s: the welcome's server_time is not RFC 3339 with milliseconds: %s", who, got[0])
	}
	// What came after the welcome stays for the test to take
	s.mu.Lock()
	s.got = append(got[1:], s.got...)
	s.mu.Unlock()
	return s
}

// frames are the frames of the types given, as decoded JSON.
func frames(got []string, types ...string) []map[string]any {
	var out []map[string]any
	for _, g := range got {
		var f map[string]any
		if json.Unmarshal([]byte(g), &f) != nil {
			continue
		}
		for _, typ := range types {
			if f["type"] == typ {
				out = append(out, f)
			}
		}
	}
	return out
}

func textOf(f map[string]any) string {
	m, _ := f["message"].(map[string]any)
	s, _ := m["text"].(string)
	return s
}

// TestTheWelcomeSaysThatNoMessageIsMissed: a console and a device get their
// welcome together with their place among the members, so a message sent
// after it always reaches them.
func TestTheWelcomeSaysThatNoMessageIsMissed(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		hub, _ := scopedHub(t, db, nil)
		relay := startRelay(t, RelayOptions{Scope: hub.opts.Scope, Hub: hub})
		for account, path := range map[string]string{"admin": "/ws/chat-operator/panel?v=3", "": "/ws/chat/dev1?token=tok-dev1&v=3"} {
			hub.mu.Lock() // nobody can become a member now
			s, status := relay.dial(t, account, path)
			if s == nil {
				hub.mu.Unlock()
				t.Fatalf("%s: refused with %d", path, status)
			}
			early := s.take()
			hub.mu.Unlock()
			if len(early) != 0 {
				t.Errorf("%s: %q before it was a member", path, early)
				continue
			}
			if got := s.takeAtLeast(1); !strings.Contains(got[0], `"type":"welcome"`) {
				t.Errorf("%s: the first frame is %s", path, got[0])
			}
		}
	})
}

// TestSupportMessagesReachTheDeviceAndWhoSeesIt: a device's message
// reaches the console users who see the device and nobody else; an answer
// reaches the device; the device learns what the console read.
func TestSupportMessagesReachTheDeviceAndWhoSeesIt(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		relay, _ := hubRelay(t, db)
		anna, ben, admin := relay.v3(t, "anna"), relay.v3(t, "ben"), relay.v3(t, "admin")
		dev1 := relay.v3(t, "dev1")
		// dev1's empty history and its helper (nobody yet)
		if got := frames(dev1.takeAtLeast(2), "history", "helper"); len(got) != 2 || got[1]["name"] != nil {
			t.Fatalf("dev1 at the start: %v", got)
		}
		anna.take()
		ben.take()
		admin.take()

		dev1.send(t, `{"type":"send","text":"my printer stopped","client_id":"c1"}`)
		got := frames(anna.takeType("message.new"), "message.new")
		if len(got) != 1 || textOf(got[0]) != "my printer stopped" {
			t.Fatalf("anna got %v", got)
		}
		msg := got[0]["message"].(map[string]any)
		if msg["conversation_id"] != "dev1" || msg["from"].(map[string]any)["kind"] != "device" || msg["from"].(map[string]any)["name"] != "dev1" {
			t.Errorf("the message: %v", msg)
		}
		if got := frames(admin.takeAtLeast(1), "message.new"); len(got) != 1 {
			t.Errorf("admin got %v", got)
		}
		if got := frames(ben.take(), "message.new"); len(got) != 0 {
			t.Errorf("ben, who doesn't see dev1, got %v", got)
		}
		if got := frames(dev1.takeAtLeast(1), "message.new"); len(got) != 1 || msg["client_id"] != "c1" {
			t.Errorf("dev1's own message back: %v", got)
		}

		anna.send(t, `{"type":"send","conversation_id":"dev1","text":"looking at it","reply_to":"`+msg["id"].(string)+`"}`)
		got = frames(dev1.takeAtLeast(1), "message.new")
		if len(got) != 1 || textOf(got[0]) != "looking at it" {
			t.Fatalf("dev1 got %v", got)
		}
		reply := got[0]["message"].(map[string]any)["reply_to"].(map[string]any)
		if reply["preview"] != "my printer stopped" {
			t.Errorf("the reply's quote: %v", reply)
		}
		anna.send(t, `{"type":"read","conversation_id":"dev1"}`)
		if got := frames(dev1.takeAtLeast(1), "read"); len(got) != 1 {
			t.Errorf("dev1 didn't learn anna read: %v", got)
		}

		// Nobody writes into a device's conversation it doesn't see
		ben.take()
		ben.send(t, `{"type":"send","conversation_id":"dev1","text":"sneaky"}`)
		if got := frames(ben.takeAtLeast(1), "error"); len(got) != 1 || got[0]["code"] != "no_access" {
			t.Errorf("ben writing to dev1: %v", got)
		}
		// A device writes into its own conversation only, whatever it names
		dev1.take()
		dev1.send(t, `{"type":"send","conversation_id":"dev2","text":"to dev2?"}`)
		if got := frames(ben.take(), "message.new"); len(got) != 0 {
			t.Errorf("dev1 reached dev2's conversation: %v", got)
		}
	})
}

// TestDirectMessagesOfVersion2: a direct message reaches its two people,
// both of them in every tab; anybody else neither gets it nor writes into
// it; edits and deletions follow the sender and admins.
func TestDirectMessagesOfVersion2(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		relay, st := hubRelay(t, db)
		if _, err := st.Direct(context.Background(), 5, 6); err != nil {
			t.Fatal(err)
		}
		anna, annaTab, ben, cleo, admin := relay.v3(t, "anna"), relay.v3(t, "anna"), relay.v3(t, "ben"), relay.v3(t, "cleo"), relay.v3(t, "admin")
		for _, s := range []*testSocket{anna, annaTab, ben, cleo, admin} {
			s.take()
		}
		anna.send(t, `{"type":"send","conversation_id":"dm:5:6","text":"lunch?"}`)
		for name, s := range map[string]*testSocket{"anna": anna, "anna's other tab": annaTab, "ben": ben} {
			if got := frames(s.takeAtLeast(1), "message.new"); len(got) != 1 || textOf(got[0]) != "lunch?" {
				t.Errorf("%s: %v", name, got)
			}
		}
		for name, s := range map[string]*testSocket{"cleo": cleo, "admin": admin} {
			if got := frames(s.take(), "message.new"); len(got) != 0 {
				t.Errorf("%s got anna and ben's message: %v", name, got)
			}
		}
		cleo.send(t, `{"type":"history","conversation_id":"dm:5:6"}`)
		if got := frames(cleo.takeAtLeast(1), "error", "history"); len(got) != 1 || got[0]["code"] != "no_access" {
			t.Errorf("cleo reading the history: %v", got)
		}
		list, _ := st.History(context.Background(), "dm:5:6", 0, 10)
		id := list[0].ID
		idText := `"` + strings.TrimSpace(jsonNumber(id)) + `"`
		ben.send(t, `{"type":"edit","message_id":`+idText+`,"text":"hijack"}`)
		if got := frames(ben.takeAtLeast(1), "error"); len(got) != 1 || got[0]["code"] != "not_yours" {
			t.Errorf("ben editing anna's message: %v", got)
		}
		anna.send(t, `{"type":"edit","message_id":`+idText+`,"text":"lunch at 12?"}`)
		got := frames(ben.takeAtLeast(1), "message.updated")
		if len(got) != 1 || textOf(got[0]) != "lunch at 12?" || got[0]["message"].(map[string]any)["edited_at"] == nil {
			t.Errorf("the edit at ben's: %v", got)
		}
		ben.send(t, `{"type":"delete","message_id":`+idText+`}`)
		if got := frames(ben.takeAtLeast(1), "error"); len(got) != 1 || got[0]["code"] != "not_yours" {
			t.Errorf("ben deleting anna's message: %v", got)
		}
		anna.send(t, `{"type":"delete","message_id":`+idText+`}`)
		got = frames(ben.takeAtLeast(1), "message.updated")
		if len(got) != 1 || got[0]["message"].(map[string]any)["deleted"] != true || textOf(got[0]) != "" {
			t.Errorf("the deletion at ben's: %v", got)
		}
	})
}

// TestVersion1SocketsGetMessagesOfVersion2: an agent of version 1 and the
// old inbox still get what a console user of version 2 writes to the
// device, as frames of version 1.
func TestVersion1SocketsGetMessagesOfVersion2(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		relay, _ := hubRelay(t, db)
		relay.api.answer("GET /chat/contacts/panel", `{"contacts":[]}`)
		old := relay.agent(t, "dev1")
		oldInbox := relay.open(t, "admin", "panel")
		old.take()
		oldInbox.take()
		anna := relay.v3(t, "anna")
		anna.send(t, `{"type":"send","conversation_id":"dev1","text":"hello from version 2"}`)
		got := old.takeAtLeast(1)
		if len(got) != 1 || !strings.Contains(got[0], `"type":"message","id":`) || !strings.Contains(got[0], `"from":"operator","from_name":"anna"`) ||
			!strings.Contains(got[0], `"text":"hello from version 2"`) {
			t.Errorf("the agent of version 1 got %q", got)
		}
		if got := oldInbox.takeAtLeast(1); len(got) != 1 || !strings.Contains(got[0], `"text":"hello from version 2"`) {
			t.Errorf("the inbox of version 1 got %q", got)
		}
	})
}

func jsonNumber(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// TestOldMessagesAreForAdminsToRead: history of version 1 that belongs to
// no two accounts is kept as old messages (chatstore.ImportLegacy), which
// admins read and nobody writes in, edits or reacts to.
func TestOldMessagesAreForAdminsToRead(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		relay, st := hubRelay(t, db)
		id, err := db.Insert(ctx, `INSERT INTO chat_messages (conversation_id, from_id, from_name, text) VALUES ('operator:ghost', 'operator', 'anna', 'to someone gone')`)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.ImportLegacy(ctx); err != nil {
			t.Fatal(err)
		}
		anna, admin := relay.v3(t, "anna"), relay.v3(t, "admin")
		anna.take()
		admin.take()

		admin.send(t, `{"type":"history","conversation_id":"old:operator:ghost"}`)
		got := frames(admin.takeAtLeast(1), "history", "error")
		if len(got) != 1 || got[0]["type"] != "history" || !strings.Contains(asJSON(got[0]), `"text":"to someone gone"`) {
			t.Errorf("admin reading the old messages: %v", got)
		}
		anna.send(t, `{"type":"history","conversation_id":"old:operator:ghost"}`)
		if got := frames(anna.takeAtLeast(1), "history", "error"); len(got) != 1 || got[0]["code"] != "no_access" {
			t.Errorf("anna reading the old messages: %v", got)
		}
		idText := `"` + strings.TrimSpace(jsonNumber(id)) + `"`
		for _, f := range []string{
			`{"type":"send","conversation_id":"old:operator:ghost","text":"hello?"}`,
			`{"type":"edit","message_id":` + idText + `,"text":"changed"}`,
			`{"type":"delete","message_id":` + idText + `}`,
			`{"type":"react","message_id":` + idText + `,"emoji":"👍"}`,
		} {
			admin.send(t, f)
			if got := frames(admin.takeAtLeast(1), "error", "message.new", "message.updated"); len(got) != 1 || got[0]["code"] != "read_only" {
				t.Errorf("%s: %v", f, got)
			}
		}
	})
}

func asJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// TestALongTextFitsAFrame: a text of the most characters a message keeps
// fits in one frame of version 2, also when every character takes two
// bytes (the desktop client found 8192 bytes too few for 4096
// characters).
func TestALongTextFitsAFrame(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		relay, _ := hubRelay(t, db)
		dev1 := relay.v3(t, "dev1")
		dev1.take()
		text := strings.Repeat("ü", chatstore.MaxText)
		dev1.send(t, `{"type":"send","text":"`+text+`","client_id":"long"}`)
		got := frames(dev1.takeAtLeast(1), "message.new", "error")
		if len(got) != 1 || textOf(got[0]) != text {
			t.Errorf("a text of %d characters: %d frames", chatstore.MaxText, len(got))
		}
	})
}

// TestErrorsNameTheirMessage: an error about a message names it, so a
// client knows which edit came too late or which reaction failed.
func TestErrorsNameTheirMessage(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		relay, st := hubRelay(t, db)
		m, err := st.Post(context.Background(), chatstore.Message{ConversationID: "dev1", From: chatstore.User(5, "anna"), Text: "hello"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		dev1 := relay.v3(t, "dev1")
		dev1.take()
		id := strings.TrimSpace(jsonNumber(m.ID))
		dev1.send(t, `{"type":"edit","message_id":"`+id+`","text":"changed"}`)
		got := frames(dev1.takeAtLeast(1), "error")
		if len(got) != 1 || got[0]["code"] != "not_yours" || got[0]["message_id"] != id {
			t.Errorf("editing the console's message: %v", got)
		}
	})
}

// TestAReplyToFilesShowsTheFirstName: a reply to a message of files only
// quotes the first file's name.
func TestAReplyToFilesShowsTheFirstName(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		relay, st := hubRelay(t, db)
		files, err := st.Post(context.Background(), chatstore.Message{ConversationID: "dev1", From: chatstore.User(5, "anna"),
			Attachments: []chatstore.Attachment{{ID: firstID, Name: "invoice.pdf", Type: "application/pdf", Size: 3}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		dev1 := relay.v3(t, "dev1")
		dev1.take()
		dev1.send(t, `{"type":"send","text":"thanks","reply_to":"`+strings.TrimSpace(jsonNumber(files.ID))+`"}`)
		got := frames(dev1.takeAtLeast(1), "message.new")
		reply, _ := got[0]["message"].(map[string]any)["reply_to"].(map[string]any)
		if len(got) != 1 || reply["preview"] != "invoice.pdf" {
			t.Errorf("the reply's quote: %v", reply)
		}
	})
}

// takeType waits until a frame of the type arrived and takes everything
// that came: a late presence or device frame doesn't stand in for it.
func (s *testSocket) takeType(typ string) []string {
	waitFor(func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, g := range s.got {
			if strings.Contains(g, `"type":"`+typ+`"`) {
				return true
			}
		}
		return false
	})
	return s.take()
}

// TestAMessageThatReopensTellsEveryone: when the computer writes into its
// closed conversation, the conversation opens again, and the console's
// sockets get conversation.updated and the computer a helper frame at
// once, not after a reload or a reconnect (L538).
func TestAMessageThatReopensTellsEveryone(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		relay, st := hubRelay(t, db)
		if _, err := st.Post(ctx, chatstore.Message{ConversationID: "dev1", From: chatstore.Device("dev1", "reception-01"), Text: "hello"}, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Close(ctx, "dev1", "admin", "fixed"); err != nil {
			t.Fatal(err)
		}
		admin, dev1 := relay.v3(t, "admin"), relay.v3(t, "dev1")
		admin.take()
		dev1.takeAtLeast(2)
		dev1.take()

		dev1.send(t, `{"type":"send","text":"it broke again","client_id":"c2"}`)
		got := frames(admin.takeType("conversation.updated"), "conversation.updated")
		if len(got) != 1 || got[0]["conversation"].(map[string]any)["state"] != "open" {
			t.Errorf("the console after the reopening message: %v", got)
		}
		helper := frames(dev1.takeType("helper"), "helper")
		if len(helper) != 1 || helper[0]["state"] != "open" {
			t.Errorf("the computer after its reopening message: %v", helper)
		}
	})
}

// isWireTime reports whether s is a time as the chat writes it: RFC 3339
// in UTC with milliseconds, "2026-12-02T14:03:05.123Z".
func isWireTime(s string) bool {
	t, err := time.Parse(time.RFC3339, s)
	return err == nil && len(s) == 24 && strings.HasSuffix(s, "Z") && s[19] == '.' && !t.IsZero()
}

// A socket of version 2 is refused before the upgrade, in the way its
// clients take as chat being off for an hour, with a body that says to
// update the app; a device socket and the console's alike.
func TestVersion2IsRefused(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		relay, _ := hubRelay(t, db)
		if s, status := relay.dial(t, "anna", "/ws/chat-operator/panel?v=2"); s != nil || status != http.StatusServiceUnavailable {
			t.Errorf("the console's socket of version 2: %d, want 503", status)
		}
		conn, resp := dialRaw(t, relay.addr, "/ws/chat/dev1?token=tok-dev1&v=2")
		if conn != nil || resp == nil || resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("a device socket of version 2 was not refused with 503")
		}
		body, _ := io.ReadAll(resp.Body)
		if resp.Header.Get("X-NeoDesk-Chat") != "chat_off" || resp.Header.Get("Retry-After") != "3600" ||
			!strings.Contains(string(body), `"code":"update_required"`) || !strings.Contains(string(body), "Update the app") {
			t.Errorf("the refusal: %d %v %s", resp.StatusCode, resp.Header, body)
		}
	})
}

// Messages carry their times as RFC 3339 and their files' sizes as
// size_bytes; an unedited message has edited_at null.
func TestMessagesOfVersion3NameTheirUnits(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		relay, _ := hubRelay(t, db)
		anna := relay.v3(t, "anna")
		anna.take()
		dev1 := relay.v3(t, "dev1")
		dev1.take()
		dev1.send(t, `{"type":"send","text":"my printer stopped","client_id":"c1"}`)
		got := frames(anna.takeType("message.new"), "message.new")
		if len(got) != 1 {
			t.Fatalf("anna got %v", got)
		}
		m := got[0]["message"].(map[string]any)
		if at, _ := m["created_at"].(string); !isWireTime(at) {
			t.Errorf("created_at = %#v, want RFC 3339 with milliseconds", m["created_at"])
		}
		if m["edited_at"] != nil {
			t.Errorf("edited_at of an unedited message = %#v, want null", m["edited_at"])
		}
	})
}
