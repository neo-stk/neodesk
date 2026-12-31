package chat

import (
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// TestASessionLineNamesTheAccountThatBroughtIt: a line of a remote session's
// chat is the computer's message, and its client_id names the account whose
// viewer passed it on.
func TestASessionLineNamesTheAccountThatBroughtIt(t *testing.T) {
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		relay, _ := hubRelay(t, db)
		for who, want := range map[string]string{"anna": "session:5", "admin": "session:1"} {
			s := relay.v3(t, who)
			s.take()
			s.send(t, `{"type":"session_line","conversation_id":"dev1","text":"thanks from `+who+`"}`)
			got := frames(s.takeType("message.new"), "message.new")
			if len(got) != 1 || textOf(got[0]) != "thanks from "+who {
				t.Fatalf("%s got %v", who, got)
			}
			msg := got[0]["message"].(map[string]any)
			if msg["from"].(map[string]any)["kind"] != "device" || msg["client_id"] != want {
				t.Errorf("the line %s brought: from %v, client_id %v; want the device and %s", who, msg["from"], msg["client_id"], want)
			}
		}
	})
}
