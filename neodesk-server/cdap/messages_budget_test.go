package cdap

import (
	"strings"
	"testing"
	"time"

	"github.com/neo-stk/neodesk/neodesk-server/auth"
	"github.com/neo-stk/neodesk/neodesk-server/db"
)

// count reads the answers until none comes for a moment and counts them by
// type.
func (c *cdapClient) count() map[string]int {
	c.t.Helper()
	out := map[string]int{}
	for {
		m, err := c.tryRead(300 * time.Millisecond)
		if err != nil {
			return out
		}
		out[m.Type]++
	}
}

// What a device sends to the operators is stored and shown at once, so it
// has a limit a minute, which connecting again doesn't start anew. What
// bridges send all the time has none.
func TestStoredMessagesHaveALimitForEachDevice(t *testing.T) {
	w := newCDAPWorld(t)
	createAPIKey(t, w.db, "apikey-global-0123456789abcdef", "ga", auth.RoleGlobalAdmin, "")
	help := func() int {
		t.Helper()
		requests, err := w.db.ListHelpRequests(db.HelpRequestFilter{Limit: 1000})
		if err != nil {
			t.Fatal(err)
		}
		return len(requests)
	}
	for range 2 {
		c := w.connect(t, "apikey-global-0123456789abcdef", "plc-1")
		for range 20 {
			c.send("help_request", map[string]any{"message": "help"})
		}
		for range 100 {
			c.send("state_update", map[string]any{"widget_id": "temp", "value": 1})
		}
		c.send("chat_message", map[string]any{"text": "hello", "to_id": "somebody"})
		c.count()
		w.settle(t, 0)
	}
	if got := help(); got != MaxHelpRequests {
		t.Errorf("%d help requests of one device, want %d", got, MaxHelpRequests)
	}
	messages, err := w.db.GetChatHistory("plc-1", 100)
	if err != nil || len(messages) != 2 || messages[0].ToID != "" {
		t.Errorf("the chat of the device: %+v %v, want two messages to the console", messages, err)
	}
	other := w.connect(t, "apikey-global-0123456789abcdef", "plc-2")
	other.send("help_request", map[string]any{"message": "help"})
	for range maxChatMessages + 5 {
		other.send("chat_message", map[string]any{"text": "hello"})
	}
	if answers := other.count(); answers["error"] != 5 {
		t.Errorf("answers %v, want 5 errors", answers)
	}
	if got := help(); got != MaxHelpRequests+1 {
		t.Errorf("%d help requests after another device's, want %d", got, MaxHelpRequests+1)
	}
	if messages, _ := w.db.GetChatHistory("plc-2", 1000); len(messages) != maxChatMessages {
		t.Errorf("%d chat messages of one device, want %d", len(messages), maxChatMessages)
	}
}

// A text that is too long ends with a whole letter: PostgreSQL refuses half a
// one, and with it the message.
func TestLongMessagesEndWithAWholeLetter(t *testing.T) {
	w := newCDAPWorld(t)
	createAPIKey(t, w.db, "apikey-global-0123456789abcdef", "ga", auth.RoleGlobalAdmin, "")
	c := w.connect(t, "apikey-global-0123456789abcdef", "plc-1")
	// Two bytes each, and one letter in front shifts them over the limit
	long := "x" + strings.Repeat("ж", 3000)
	c.send("help_request", map[string]any{"message": long})
	c.send("chat_message", map[string]any{"text": long})
	c.count()
	if requests, err := w.db.ListHelpRequests(db.HelpRequestFilter{}); err != nil || len(requests) != 1 || requests[0].Message != long[:2047] {
		t.Errorf("help requests: %d %v, want one with whole letters up to 2048 bytes", len(requests), err)
	}
	if messages, err := w.db.GetChatHistory("plc-1", 10); err != nil || len(messages) != 1 || messages[0].Text != long[:4095] {
		t.Errorf("chat messages: %d %v, want one with whole letters up to 4096 bytes", len(messages), err)
	}
}
