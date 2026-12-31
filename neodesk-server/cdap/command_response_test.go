package cdap

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/auth"
)

// A command is answered by the device it was sent to. Another device's
// answer leaves it waiting and is told to nobody.
func TestOnlyTheDeviceAnswersItsCommand(t *testing.T) {
	w := newCDAPWorld(t)
	createAPIKey(t, w.db, "apikey-global-0123456789abcdef", "ga", auth.RoleGlobalAdmin, "")
	bus := w.g.eventBus.Subscribe("cdap_command_response")
	defer w.g.eventBus.Unsubscribe(bus)
	a, b := w.connect(t, "apikey-global-0123456789abcdef", "plc-a"), w.connect(t, "apikey-global-0123456789abcdef", "plc-b")
	if err := w.g.SendCommandJSON(context.Background(), "plc-a", "cmd-1", "temp", "set", nil, "admin", ""); err != nil {
		t.Fatal(err)
	}
	answer := map[string]any{"command_id": "cmd-1", "status": "ok"}
	b.send("command_response", answer)
	b.send("help_request", map[string]any{"message": "done"}) // answered once the one before was read
	if m := b.read(); m.Type != "help_request_ack" {
		t.Fatalf("plc-b: %s", m.Type)
	}
	if _, waits := w.g.pendingCommands.Load("cmd-1"); !waits {
		t.Error("another device's answer took the command off the list")
	}
	select {
	case e := <-bus.Ch:
		t.Errorf("another device's answer was told: %v", e.Data)
	default:
	}
	a.send("command_response", answer)
	select {
	case e := <-bus.Ch:
		if e.Data["peer_id"] != "plc-a" || !strings.Contains(e.Data["result"], "cmd-1") {
			t.Errorf("the device's own answer: %v", e.Data)
		}
	case <-time.After(15 * time.Second):
		t.Error("the device's own answer was told to nobody")
	}
	if _, waits := w.g.pendingCommands.Load("cmd-1"); waits {
		t.Error("the answered command still waits")
	}
}
