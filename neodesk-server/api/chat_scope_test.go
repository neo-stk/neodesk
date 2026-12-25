package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// TestChatKeepsToTheDeviceScope: the history, the unread count, the
// contacts and the sending of messages follow the device scope of the
// device list, a removed device's conversation too; the console reaches
// every conversation.
func TestChatKeepsToTheDeviceScope(t *testing.T) {
	srv := scopedFixture(t)
	key := map[string]string{"X-API-Key": testOperatorKey}
	message := func(conversation, to string) string {
		b, _ := json.Marshal(map[string]string{"conversation_id": conversation, "to_id": to, "text": "hi"})
		return string(b)
	}
	check := func(when, id string, want int) {
		t.Helper()
		for _, call := range []struct{ method, path, body string }{
			{http.MethodGet, "/api/chat/history/" + id, ""},
			{http.MethodGet, "/api/chat/unread/" + id, ""},
			{http.MethodGet, "/api/chat/contacts/" + id, ""},
			{http.MethodPost, "/api/chat/messages", message(id, "")},
			{http.MethodPost, "/api/chat/messages", message("PEERBBB2", id)},
			{http.MethodPost, "/api/chat/read", `{"conversation_id":"` + id + `"}`},
		} {
			if status, body := listenerCall(t, srv, call.method, call.path, call.body, key); status != want {
				t.Errorf("%s: %s %s %s: %d %s, want %d", when, call.method, call.path, call.body, status, body, want)
			}
		}
	}
	check("in the scope", "PEERBBB2", http.StatusOK)
	check("outside the scope", "PEERAAA1", http.StatusForbidden)
	check("no device", "NOSUCH99", http.StatusForbidden)
	if status, body := listenerCall(t, srv, http.MethodPost, "/api/chat/messages", message("PEERBBB2", "operator:anna"), key); status != http.StatusOK {
		t.Errorf("a message to a person about a device in the scope: %d %s, want 200", status, body)
	}

	// PEERBBB2 shares a group with a device the caller doesn't see
	if err := srv.db.CreateChatGroup(&db.ChatGroup{ID: "group:ab", Name: "ab", Members: "PEERAAA1,PEERBBB2"}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{chatPanelID, "PEERBBB2"} {
		if status, body := listenerCall(t, srv, http.MethodGet, "/api/chat/contacts/"+id, "", key); status != http.StatusOK || strings.Contains(body, "PEERAAA1") {
			t.Errorf("contacts of %s: %d %s, want 200 without PEERAAA1", id, status, body)
		}
	}
	if ids := contactIDs(t, srv, chatPanelID); !slices.Contains(ids, "PEERAAA1") || !slices.Contains(ids, "PEERBBB2") {
		t.Errorf("the console's contacts: %v, want every device", ids)
	}

	if err := srv.db.DeletePeer("PEERAAA1"); err != nil {
		t.Fatal(err)
	}
	check("removed, outside the scope", "PEERAAA1", http.StatusForbidden)
	if status, body := asConsole(t, srv, http.MethodGet, "/api/chat/history/PEERAAA1", ""); status != http.StatusOK {
		t.Errorf("the console reads the removed device's history: %d %s", status, body)
	}
}

// TestChatGroupsAreTheirMembers: a group, a team and a direct conversation
// answer only the people in it, by the console's members when it keeps
// some; a failed check refuses.
func TestChatGroupsAreTheirMembers(t *testing.T) {
	srv, _, panel := auditFixture(t)
	call := func(name, role, method, path, body string) (int, string) {
		t.Helper()
		if u, _ := srv.db.GetUser(name); u == nil {
			if err := srv.db.CreateUser(&db.User{Username: name, PasswordHash: "hash", Role: role}); err != nil {
				t.Fatal(err)
			}
		}
		token, err := srv.jwtManager.Generate(name, role)
		if err != nil {
			t.Fatal(err)
		}
		return listenerCall(t, srv, method, path, body, bearer(token))
	}
	history := func(name, role, id string) int {
		t.Helper()
		status, _ := call(name, role, http.MethodGet, "/api/chat/history/"+url.PathEscape(id), "")
		return status
	}
	for name, id := range map[string]int64{"anna": 101, "bert": 102, "boss": 103} {
		panel.userIDs[name] = id
	}
	for _, g := range []*db.ChatGroup{
		{ID: "group:old", Name: "old", Members: "operator:anna", CreatedBy: "carl"},
		{ID: "group:new", Name: "new", Members: "operator:anna"},
	} {
		if err := srv.db.CreateChatGroup(g); err != nil {
			t.Fatal(err)
		}
	}
	var broken error
	srv.SetChatMembers(func(_ context.Context, id string) ([]int64, error) {
		return map[string][]int64{"group:new": {102}, "team:1": {101}, "dm:101:102": {101, 102}}[id], broken
	})
	for _, c := range []struct {
		name, role, id string
		want           int
	}{
		{"anna", auth.RoleOperator, "group:old", http.StatusOK},
		{"carl", auth.RoleOperator, "group:old", http.StatusOK},
		{"bert", auth.RoleOperator, "group:old", http.StatusForbidden},
		// Not in it any more
		{"anna", auth.RoleOperator, "group:new", http.StatusForbidden},
		{"bert", auth.RoleOperator, "group:new", http.StatusOK},
		{"anna", auth.RoleOperator, "team:1", http.StatusOK},
		{"bert", auth.RoleOperator, "team:1", http.StatusForbidden},
		{"anna", auth.RoleOperator, "dm:101:102", http.StatusOK},
		{"boss", auth.RoleAdmin, "dm:101:102", http.StatusForbidden},
		{"boss", auth.RoleAdmin, "old:operator", http.StatusOK},
		{"anna", auth.RoleOperator, "old:operator", http.StatusForbidden},
		{"anna", auth.RoleOperator, "operator:anna", http.StatusOK},
		{"bert", auth.RoleOperator, "operator:anna", http.StatusForbidden},
	} {
		if got := history(c.name, c.role, c.id); got != c.want {
			t.Errorf("%s reads %s: %d, want %d", c.name, c.id, got, c.want)
		}
	}
	if _, body := call("bert", auth.RoleOperator, http.MethodGet, "/api/chat/groups/operator:anna", ""); strings.Contains(body, "group:old") || !strings.Contains(body, "group:new") {
		t.Errorf("the groups bert sees of anna's: %s, want group:new alone", body)
	}
	broken = errors.New("database is gone")
	if got := history("anna", auth.RoleOperator, "team:1"); got != http.StatusInternalServerError {
		t.Errorf("the members can't be read: %d, want 500", got)
	}
}

// TestChatGroupTakesDevicesOfTheScope: a group takes no device outside the
// caller's scope as a new member, also not inside another member's text.
func TestChatGroupTakesDevicesOfTheScope(t *testing.T) {
	srv := scopedFixture(t)
	key := map[string]string{"X-API-Key": testOperatorKey}
	for _, members := range []string{`["PEERAAA1"]`, `["PEERBBB2,PEERAAA1"]`} {
		if status, body := listenerCall(t, srv, http.MethodPost, "/api/chat/groups", `{"name":"team","members":`+members+`}`, key); status != http.StatusForbidden {
			t.Errorf("create with %s: %d %s, want 403", members, status, body)
		}
	}
	if err := srv.db.CreateChatGroup(&db.ChatGroup{ID: "group:own", Name: "own", Members: "PEERBBB2", CreatedBy: "apikey:operator-key"}); err != nil {
		t.Fatal(err)
	}
	if status, body := listenerCall(t, srv, http.MethodPut, "/api/chat/groups/group:own", `{"name":"own","members":["PEERBBB2","PEERAAA1"]}`, key); status != http.StatusForbidden {
		t.Errorf("add it later: %d %s, want 403", status, body)
	}
	if status, body := listenerCall(t, srv, http.MethodPut, "/api/chat/groups/group:own", `{"name":"own","members":["PEERBBB2","anna"]}`, key); status != http.StatusOK {
		t.Errorf("add a person: %d %s, want 200", status, body)
	}
}

// TestChatAsksThePermissionOfTheConversation: a device's conversation needs
// chat.support, a group's, a team's and a direct one chat.team, and a role
// that holds one of the two gets nothing by the other.
func TestChatAsksThePermissionOfTheConversation(t *testing.T) {
	for _, missing := range []string{auth.PermChatSupport, auth.PermChatTeam} {
		srv := scopedFixture(t)
		srv.jwtManager = auth.NewJWTManager("test-jwt-secret-0123456789abcdef", time.Hour)
		if err := srv.db.SetRolePermission(auth.RoleOperator, missing, false); err != nil {
			t.Fatal(err)
		}
		if err := srv.db.CreateUser(&db.User{Username: "anna", PasswordHash: "hash", Role: auth.RoleOperator}); err != nil {
			t.Fatal(err)
		}
		srv.panelStore.(*mockPanelACLStore).userIDs["anna"] = 101
		srv.SetChatMembers(func(_ context.Context, id string) ([]int64, error) {
			if id == "PEERBBB2" {
				return nil, nil
			}
			return []int64{101}, nil
		})
		if err := srv.db.CreateChatGroup(&db.ChatGroup{ID: "group:own", Name: "own", Members: "operator:anna", CreatedBy: "anna"}); err != nil {
			t.Fatal(err)
		}
		token, err := srv.jwtManager.Generate("anna", auth.RoleOperator)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct{ needs, method, path, body string }{
			{auth.PermChatSupport, http.MethodGet, "/api/chat/history/PEERBBB2", ""},
			{auth.PermChatSupport, http.MethodGet, "/api/chat/unread/PEERBBB2", ""},
			{auth.PermChatSupport, http.MethodPost, "/api/chat/messages", `{"conversation_id":"PEERBBB2","text":"hi"}`},
			{auth.PermChatTeam, http.MethodGet, "/api/chat/history/group:own", ""},
			{auth.PermChatTeam, http.MethodGet, "/api/chat/history/dm:101:102", ""},
			{auth.PermChatTeam, http.MethodPost, "/api/chat/read", `{"conversation_id":"team:1"}`},
			{auth.PermChatTeam, http.MethodGet, "/api/chat/groups/operator:anna", ""},
			{auth.PermChatTeam, http.MethodPut, "/api/chat/groups/group:own", `{"name":"own","members":["operator:anna"]}`},
			{auth.PermChatTeam, http.MethodPost, "/api/chat/groups", `{"name":"new","members":["operator:anna"]}`},
			{auth.PermChatTeam, http.MethodDelete, "/api/chat/groups/group:own", ""},
		} {
			want := http.StatusOK
			if c.needs == missing {
				want = http.StatusForbidden
			}
			if status, body := listenerCall(t, srv, c.method, c.path, c.body, bearer(token)); status != want {
				t.Errorf("without %s: %s %s: %d %s, want %d", missing, c.method, c.path, status, body, want)
			}
		}
		status, body := listenerCall(t, srv, http.MethodGet, "/api/chat/contacts/"+chatPanelID, "", bearer(token))
		if status != http.StatusOK || !strings.Contains(body, "operator:anna") || strings.Contains(body, "PEERBBB2") != (missing != auth.PermChatSupport) {
			t.Errorf("contacts without %s: %d %s", missing, status, body)
		}
	}
}
