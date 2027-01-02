package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/neo-stk/neodesk/neodesk-server/auth"
	"github.com/neo-stk/neodesk/neodesk-server/cdap"
	"github.com/neo-stk/neodesk/neodesk-server/config"
	"github.com/neo-stk/neodesk/neodesk-server/db"
	eventsModule "github.com/neo-stk/neodesk/neodesk-server/events"
	"github.com/neo-stk/neodesk/neodesk-server/peer"
)

// shellSetter records who SetHeadlessShellUser was told set the user.
type shellSetter struct {
	db.Database
	by string
}

func (s *shellSetter) SetHeadlessShellUser(deviceID, user, by, at string) error {
	s.by = by
	return s.Database.SetHeadlessShellUser(deviceID, user, by, at)
}

// TestShellCDAPAndChatRecordThePerson: the account that set a device's
// shell user, the grantor of a CDAP delegation and the creator of a chat
// group the console makes without naming one are the person the console
// acts for, never the console's own API key (#408).
func TestShellCDAPAndChatRecordThePerson(t *testing.T) {
	bridge := Identity{Username: "apikey:console-bridge", Role: auth.RoleSuperAdmin, Actor: "alice"}

	t.Run("shell user", func(t *testing.T) {
		srv, deviceID, deviceUUID, devicePriv, responsePub, _ := newConnectionModeFixture(t)
		env := sealClientHeartbeat(t, srv, deviceID, devicePriv, 1, headlessIdentity(deviceID, deviceUUID, "ops", false), responsePub)
		postHeartbeat(t, srv, deviceID, deviceUUID, env)
		setter := &shellSetter{Database: srv.db}
		srv.db = setter
		if status, body := callAs(t, srv, bridge, http.MethodPut, "/api/peers/"+deviceID+"/shell", `{"shell_user":"deploy"}`); status != http.StatusOK {
			t.Fatalf("set the shell user: %d %s", status, body)
		}
		if setter.by != "alice" {
			t.Errorf("the shell user was set by %q, want alice", setter.by)
		}
	})

	t.Run("CDAP delegation", func(t *testing.T) {
		srv, database := newInternalServer(t, nil)
		srv.SetCDAPGateway(cdap.New(config.DefaultConfig(), database, peer.NewMap(), eventsModule.NewBus()))
		status, body := callAs(t, srv, bridge, http.MethodPost, "/api/cdap/delegate", `{"grantee":"bob","device_id":"CDAP-0A0B0C","role":"operator","duration_seconds":600}`)
		var d cdap.Delegation
		if err := json.Unmarshal([]byte(body), &d); status != http.StatusCreated || err != nil {
			t.Fatalf("delegate: %d %s", status, body)
		}
		if d.Grantor != "alice" {
			t.Errorf("the delegation's grantor is %q, want alice", d.Grantor)
		}
	})

	t.Run("chat group", func(t *testing.T) {
		srv, _ := newInternalServer(t, nil)
		for body, want := range map[string]string{
			`{"name":"team","members":["PEERAAA1"]}`:                           "alice",
			`{"name":"team","members":["PEERAAA1"],"created_by":"operator:7"}`: "operator:7",
		} {
			status, answer := callAs(t, srv, bridge, http.MethodPost, "/api/chat/groups", body)
			var group db.ChatGroup
			if err := json.Unmarshal([]byte(answer), &group); status != http.StatusOK || err != nil {
				t.Fatalf("create group %s: %d %s", body, status, answer)
			}
			if group.CreatedBy != want {
				t.Errorf("the group of %s was created by %q, want %q", body, group.CreatedBy, want)
			}
		}
	})
}
