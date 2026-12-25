package audit

import (
	"testing"

	"github.com/neodeskapp/neodesk/neodesk-server/db"
)

// TestWhoAnEventIsAbout: the action says whether a target or an actor is a
// device or an account, so an account named like a device's ID gives
// nothing away.
func TestWhoAnEventIsAbout(t *testing.T) {
	for _, c := range []struct {
		name                string
		event               Event
		device, account, by string
	}{
		{"a device that was banned", Event{Action: ActionPeerBanned, Actor: "anna", Target: "PC-1"}, "PC-1", "", "anna"},
		{"a device's new key", Event{Action: "device_key_replaced", Actor: "anna", Target: "PC-1"}, "PC-1", "", "anna"},
		{"a sign-in", Event{Action: ActionAuthLogin, Actor: "10.0.0.1", Target: "anna"}, "", "anna", ""},
		{"a setting", Event{Action: ActionConfigChanged, Actor: "anna", Target: "PC-1"}, "", "", "anna"},
		{"a device that reports", Event{Action: ActionSysinfoError, Actor: "PC-1", Target: "sysinfo"}, "PC-1", "", ""},
		{"a terminal", Event{Action: "cdap_terminal_started", Actor: "10.0.0.1", Target: "anna", Details: map[string]string{"device_id": "PC-1"}}, "PC-1", "anna", ""},
		{"a guest link to several devices", Event{Action: ActionPeerUpdated, Actor: "anna", Target: "PC-1", Details: map[string]string{"peer_count": "2"}}, "", "", "anna"},
		{"a new kind of event", Event{Action: "something_new", Actor: "system", Target: "PC-1"}, "", "", ""},
	} {
		if device, account, by := c.event.about(); device != c.device || account != c.account || by != c.by {
			t.Errorf("%s: device %q, account %q, by %q", c.name, device, account, by)
		}
	}
}

// TestPageForWithoutAStore: the events in memory are filtered as the stored
// ones, in the list and in the count.
func TestPageForWithoutAStore(t *testing.T) {
	l := NewLogger("")
	l.Log(ActionPeerBanned, "boss", "PC-1", nil)
	l.Log(ActionPeerBanned, "boss", "PC-2", nil)
	l.Log(ActionConfigChanged, "boss", "PC-1", nil)
	events, total, err := l.PageFor(&db.AuditView{Devices: []string{"PC-1"}}, "", 10, 0)
	if err != nil || total != 1 || len(events) != 1 || events[0].Target != "PC-1" {
		t.Errorf("%d of %v, %v", total, events, err)
	}
	if _, total, _ := l.PageFor(&db.AuditView{}, "", 0, 0); total != 0 {
		t.Errorf("a view of nothing counts %d", total)
	}
}
