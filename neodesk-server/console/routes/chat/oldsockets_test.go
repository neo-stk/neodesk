package chat

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// framesOn is one of every frame of version 1 that names a conversation.
func framesOn(conv string) []string {
	var out []string
	for _, f := range []string{
		`{"type":"get_history","conversation_id":"$"}`,
		`{"type":"message","text":"hello","conversation_id":"$"}`,
		`{"type":"typing","conversation_id":"$"}`,
		`{"type":"key_exchange","public_key":"k","conversation_id":"$"}`,
		`{"type":"read_receipt","message_ids":[1],"conversation_id":"$"}`,
		`{"type":"mark_read","conversation_id":"$"}`,
		`{"type":"reaction","message_id":"1","emoji":"x","conversation_id":"$"}`,
		`{"type":"file_share","file_id":"` + firstID + `","conversation_id":"$"}`,
		`{"type":"get_contacts","device_id":"$"}`,
		`{"type":"get_groups","device_id":"$"}`,
	} {
		out = append(out, strings.ReplaceAll(f, "$", conv))
	}
	return out
}

// TestOperatorSocketsOfVersion1KeepToTheirConversations: a socket of
// version 1 follows the rule of version 3 in every frame. A computer's chat
// needs Support chat and the computer in the account's scope, the
// conversations between people Team chat and being in them, old messages
// an admin, who only reads them.
func TestOperatorSocketsOfVersion1KeepToTheirConversations(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		ctx := context.Background()
		files := t.TempDir()
		if err := os.WriteFile(filepath.Join(files, firstID+".txt"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		// The viewer cleo has Team chat alone, everybody else both
		hub, st := scopedHub(t, db, func(_ context.Context, role, permission string) (bool, error) {
			return role != "viewer" || permission == permTeam, nil
		})
		anna, ben := scopeAccounts["anna"].ID, scopeAccounts["ben"].ID
		direct, err := st.Direct(ctx, anna, ben)
		if err != nil {
			t.Fatal(err)
		}
		group, err := st.NewGroup(ctx, "Shift", anna, []int64{ben})
		if err != nil {
			t.Fatal(err)
		}
		team, err := st.NewTeam(ctx, "Desk", anna, []int64{anna, ben}, nil)
		if err != nil {
			t.Fatal(err)
		}
		const old = "old:operator:ghost"
		relay := startRelay(t, RelayOptions{Scope: hub.opts.Scope, Hub: hub, FilesDir: files})
		for _, conv := range []string{direct.ID, group.ID, team.ID, old, "dev1", "dev2", "nobody", "operator", "operator:ben", "operator:anna", "panel"} {
			id := strings.ReplaceAll(conv, ":", "%3A")
			relay.api.answer("GET /chat/history/"+id+"?limit=100", `{"messages":[{"id":1,"from_id":"operator","text":"in `+conv+`"}]}`)
		}
		relay.api.answer("GET /chat/contacts/panel", `{"contacts":[{"id":"dev1"},{"id":"dev2"},{"id":"operator:admin"}]}`)
		relay.api.answer("GET /chat/groups/panel", `{"groups":[{"id":"`+group.ID+`"},{"id":"group:other"}]}`)
		relay.api.answer("POST /chat/messages", `{"id":77}`)
		relay.api.answer("POST /chat/read", `{"ok":true}`)

		sockets := map[string]*testSocket{}
		for _, who := range []string{"anna", "ben", "cleo", "admin"} {
			sockets[who] = relay.open(t, who, "panel")
			want := `{"type":"contacts","contacts":[{"id":"operator:admin"}]}`
			switch who {
			case "anna":
				want = `{"type":"contacts","contacts":[{"id":"dev1"},{"id":"operator:admin"}]}`
			case "ben":
				want = `{"type":"contacts","contacts":[{"id":"dev2"},{"id":"operator:admin"}]}`
			case "admin":
				want = `{"type":"contacts","contacts":[{"id":"dev1"},{"id":"dev2"},{"id":"operator:admin"}]}`
			}
			groups := `{"type":"groups","groups":[]}`
			if who == "anna" || who == "ben" {
				groups = `{"type":"groups","groups":[{"id":"` + group.ID + `"}]}`
			}
			got := sockets[who].takeAtLeast(3)
			if len(got) != 3 || got[1] != want || got[2] != groups {
				t.Errorf("%s's inbox:\n got %q\nwant %q and %q", who, got, want, groups)
			}
		}
		dev1 := relay.agent(t, "dev1")
		dev1.takeAtLeast(2)
		for _, s := range sockets {
			s.take()
		}
		quiet := func(what string) {
			t.Helper()
			for who, s := range sockets {
				if got := s.take(); len(got) != 0 {
					t.Errorf("%s: %s got %q", what, who, got)
				}
			}
			if got := dev1.take(); len(got) != 0 {
				t.Errorf("%s: dev1 got %q", what, got)
			}
			if calls := relay.api.taken(); len(calls) != 0 {
				t.Errorf("%s: the API server was asked %q", what, calls)
			}
			if links, err := readLinks(files, firstID); err != nil || len(links.conversations) != 0 {
				t.Errorf("%s: the file was linked to %q (%v)", what, links.conversations, err)
			}
		}
		relay.api.taken()

		// Conversations that aren't the account's
		for who, convs := range map[string][]string{
			"cleo":  {direct.ID, group.ID, team.ID, old, "dev1", "nobody", "operator", "operator:ben", "operator:cleo"},
			"admin": {direct.ID, group.ID, team.ID, "operator", "operator:ben", "operator:admin"},
			"anna":  {old, "dev2", "nobody", "operator", "operator:ben", "operator:anna"},
		} {
			for _, conv := range convs {
				for _, f := range framesOn(conv) {
					sockets[who].send(t, f)
				}
			}
			// The inbox is no conversation
			for _, f := range framesOn("panel")[:8] {
				sockets[who].send(t, f)
			}
			sockets[who].send(t, `{"type":"create_group","name":"G","member_ids":["dev2","operator:ben"]}`)
			sockets[who].sync(t)
			quiet(who)
		}

		// Its own ones it reads, and what it writes reaches who is in them
		for _, conv := range []string{direct.ID, group.ID, team.ID} {
			sockets["anna"].send(t, `{"type":"get_history","conversation_id":"`+conv+`"}`)
			if got := strings.Join(sockets["anna"].takeAtLeast(1), "\n"); !strings.Contains(got, `"text":"in `+conv+`"`) {
				t.Errorf("anna's history of %s: %s", conv, got)
			}
			sockets["anna"].send(t, `{"type":"message","text":"for us","conversation_id":"`+conv+`"}`)
			if got := strings.Join(sockets["ben"].takeAtLeast(1), "\n"); !strings.Contains(got, `"text":"for us"`) {
				t.Errorf("ben got %q of %s", got, conv)
			}
			posts := ""
			if !waitFor(func() bool {
				posts += strings.Join(relay.api.takenPosts(), "\n")
				return strings.Contains(posts, `"conversation_id":"`+conv+`"`)
			}) {
				t.Errorf("anna's message in %s was not stored: %s", conv, posts)
			}
			for _, who := range []string{"cleo", "admin"} {
				if got := sockets[who].take(); len(got) != 0 {
					t.Errorf("%s got %q of %s", who, got, conv)
				}
			}
			sockets["anna"].take()
		}

		// Old messages: an admin reads them, nobody writes there
		relay.api.taken()
		for _, f := range framesOn(old) {
			if !strings.Contains(f, `"get_`) && !strings.Contains(f, `read`) {
				sockets["admin"].send(t, f)
			}
		}
		sockets["admin"].sync(t)
		quiet("admin in the old messages")
		sockets["admin"].send(t, `{"type":"get_history","conversation_id":"`+old+`"}`)
		if got := strings.Join(sockets["admin"].takeAtLeast(1), "\n"); !strings.Contains(got, `"text":"in `+old+`"`) {
			t.Errorf("admin's old messages: %s", got)
		}

		// Who left a group is out of it at once
		if _, err := st.SetGroup(ctx, group.ID, "", []int64{ben}); err != nil {
			t.Fatal(err)
		}
		relay.api.taken()
		for _, f := range framesOn(group.ID) {
			sockets["anna"].send(t, f)
		}
		sockets["anna"].sync(t)
		quiet("anna after she left the group")

		// What a computer says reaches the inboxes of Support chat only
		dev1.send(t, `{"type":"typing"}`)
		if got := sockets["anna"].takeAtLeast(1); len(got) != 1 {
			t.Errorf("anna got %q of dev1's typing", got)
		}
		if got := sockets["cleo"].take(); len(got) != 0 {
			t.Errorf("cleo got %q of dev1", got)
		}
	})
}

// TestTheViewersChatWithItsComputer: the viewer of a computer connected
// over CDAP opens the room of its computer and names no conversation: it
// gets the history and what the computer writes, and its messages reach
// the computer.
func TestTheViewersChatWithItsComputer(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		hub, _ := scopedHub(t, db, func(_ context.Context, role, permission string) (bool, error) {
			return role != "viewer" || permission == permTeam, nil
		})
		relay := startRelay(t, RelayOptions{Scope: hub.opts.Scope, Hub: hub})
		relay.api.answer("GET /chat/history/dev1?limit=100", `{"messages":[{"id":1,"from_id":"dev1","text":"before"}]}`)
		relay.api.answer("POST /chat/messages", `{"id":77}`)
		if s, status := relay.dial(t, "cleo", "/ws/chat-operator/dev1"); s != nil || status != 403 {
			t.Errorf("an account without Support chat in dev1's room: %d, want 403", status)
		}
		dev1 := relay.agent(t, "dev1")
		dev1.takeAtLeast(2)
		viewer := relay.open(t, "anna", "dev1")
		viewer.takeAtLeast(2)

		viewer.send(t, `{"type":"get_history"}`)
		if got := strings.Join(viewer.takeAtLeast(1), "\n"); !strings.Contains(got, `"text":"before"`) {
			t.Errorf("the viewer's history: %s", got)
		}
		viewer.send(t, `{"type":"message","text":"hello"}`)
		if got := strings.Join(dev1.takeAtLeast(1), "\n"); !strings.Contains(got, `"text":"hello"`) {
			t.Errorf("dev1 got %q", got)
		}
		viewer.takeAtLeast(1)
		dev1.send(t, `{"type":"message","text":"hi there"}`)
		if got := strings.Join(viewer.takeAtLeast(1), "\n"); !strings.Contains(got, `"text":"hi there"`) {
			t.Errorf("the viewer got %q", got)
		}
	})
}
