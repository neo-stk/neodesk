package meshcentral

import (
	"context"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// TestTunnelGuardChecks: the guard lets through only the messages the web
// client sends for a tunnel's kind, and in a view-only desktop drops the
// browser's input, reading a frame command by command (neodesk#1333).
func TestTunnelGuardChecks(t *testing.T) {
	text := websocket.MessageText
	bin := websocket.MessageBinary

	// forward, close for one frame of a guard
	outcome := func(g *tunnelGuard, typ websocket.MessageType, data string) (bool, bool) {
		fwd, reason := browserFrame(g, typ, []byte(data))
		return fwd, reason != ""
	}

	t.Run("an unknown relay is closed", func(t *testing.T) {
		if fwd, closed := outcome(nil, text, "1"); fwd || !closed {
			t.Fatalf("forward=%v closed=%v", fwd, closed)
		}
	})

	t.Run("a terminal tunnel", func(t *testing.T) {
		g := func() *tunnelGuard { return newTunnelGuard(&relayMeta{Protocol: relayProtocolTerminal}) }
		if fwd, closed := outcome(g(), bin, "keys"); fwd || !closed {
			t.Error("binary before the kind was not closed")
		}
		if fwd, closed := outcome(g(), text, "2"); fwd || !closed {
			t.Error("the desktop's kind on a terminal tunnel was not closed")
		}
		gt := g()
		if fwd, closed := outcome(gt, text, "1"); !fwd || closed {
			t.Error("its own kind was not forwarded")
		}
		if fwd, _ := outcome(gt, bin, "ls\n"); !fwd {
			t.Error("a keystroke was not forwarded")
		}
		if fwd, _ := outcome(gt, text, `{"ctrlChannel":"102938","type":"termsize","cols":80,"rows":25}`); !fwd {
			t.Error("the terminal size was not forwarded")
		}
		// A kind in the control JSON, however spelled, and a message of
		// another kind, are closed
		// Also a key in another case (the agent reads it its own way), and a
		// repeated key: our side must not see a termsize where the agent sees
		// an offer.
		for _, control := range []string{`{"protocol":2}`, `{"type":"\u0070rotocol"}`, `{"type":"offer","sdp":"x"}`, `{"ctrlChannel":"102938","type":"webrtc0"}`, `{"ctrlChannel":"102938","type":"offer","TYPE":"termsize"}`, `not json`} {
			if _, closed := outcome(gt, text, control); !closed {
				t.Errorf("%q was not closed", control)
			}
		}
	})

	t.Run("a files tunnel", func(t *testing.T) {
		g := newTunnelGuard(&relayMeta{Protocol: relayProtocolFiles})
		outcome(g, text, "5")
		if fwd, _ := outcome(g, text, `{"action":"ls","path":"/"}`); !fwd {
			t.Error("ls was not forwarded")
		}
		if _, closed := outcome(g, text, `{"action":"spawn","path":"/"}`); !closed {
			t.Error("an unknown action was not closed")
		}
		// A control field hidden in a file message, which the agent would
		// take as control, is closed
		if _, closed := outcome(g, text, `{"ctrlChannel":"102938","type":"offer","action":"ls"}`); !closed {
			t.Error("a file message carrying control fields was not closed")
		}
		if fwd, _ := outcome(g, bin, "\x00chunk"); !fwd {
			t.Error("a file chunk was not forwarded")
		}
	})

	t.Run("a view-only desktop reads a frame command by command", func(t *testing.T) {
		view := []byte{0, 5, 0, 10, 1, 50, 4, 0, 0, 100} // a picture-quality packet
		key := []byte{0, 1, 0, 6, 1, 65}                 // a key packet
		cases := []struct {
			name  string
			frame []byte
			pass  bool
		}{
			{"only a picture setting", view, true},
			{"a key", key, false},
			{"a key after a picture setting in one frame", append(append([]byte{}, view...), key...), false},
			{"a packet that runs past the frame", []byte{0, 5, 0, 20, 1}, false},
		}
		for _, c := range cases {
			g := newTunnelGuard(&relayMeta{Protocol: relayProtocolKVM, ViewOnly: true})
			outcome(g, text, "2")
			fwd, closed := browserFrame(g, bin, c.frame)
			if fwd != c.pass || closed != "" {
				t.Errorf("%s: forward=%v reason=%q", c.name, fwd, closed)
			}
		}
	})

	t.Run("a controlling desktop keeps its input", func(t *testing.T) {
		g := newTunnelGuard(&relayMeta{Protocol: relayProtocolKVM})
		outcome(g, text, "2")
		if fwd, _ := outcome(g, bin, "\x00\x01\x00\x06\x01A"); !fwd {
			t.Error("a controlling desktop dropped a key")
		}
	})
}

// pairedRelay dials an agent and a browser onto one relay, after the connect
// signal, with the cookies the two sides are given.
func pairedRelay(t *testing.T, w *relayWorld, ctx context.Context, protocol int, viewOnly bool) (agent, browser *websocket.Conn) {
	t.Helper()
	var opts *TunnelOpts
	if protocol == relayProtocolTCP {
		opts = &TunnelOpts{TCPAddr: "127.0.0.1", TCPPort: 9}
	}
	id, _, err := w.gw.createRelayTunnel("Mpeer0001", "anna", "/", protocol, "kind", false, viewOnly, opts)
	if err != nil {
		t.Fatal(err)
	}
	dial := func(q string) *websocket.Conn {
		c, _, err := websocket.Dial(ctx, w.url+"?"+q, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.CloseNow() })
		return c
	}
	p := "1"
	switch protocol {
	case relayProtocolKVM:
		p = "2"
	case relayProtocolFiles:
		p = "5"
	case relayProtocolTCP:
		p = "14"
	}
	agent = dial("p=" + p + "&id=" + id + "&rauth=" + w.cookie(t, id, "nodeA"))
	browser = dial("p=" + p + "&id=" + id + "&auth=" + w.browserCookie(t, id, "nodeA"))
	signal := RelayConnectSignal(false)
	for _, c := range []*websocket.Conn{browser, agent} {
		if _, data, err := c.Read(ctx); err != nil || string(data) != signal {
			t.Fatalf("connect signal: %q %v", data, err)
		}
	}
	return agent, browser
}

// TestRelayClosesCrossKind: a browser that names another kind has the tunnel
// closed, for a paired session and for a desktop hub, and the role comes
// from the cookie, so leaving out browser=1 does not slip past the guard.
func TestRelayClosesCrossKind(t *testing.T) {
	for _, tc := range []struct {
		name     string
		protocol int
		wrong    string
	}{
		{"a terminal asked for a desktop", relayProtocolTerminal, "2"},
		{"a desktop asked for a terminal", relayProtocolKVM, "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newRelayWorld(t, time.Minute)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, browser := pairedRelay(t, w, ctx, tc.protocol, false)
			if err := browser.Write(ctx, websocket.MessageText, []byte(tc.wrong)); err != nil {
				t.Fatal(err)
			}
			read, stop := context.WithTimeout(ctx, 3*time.Second)
			defer stop()
			_, _, err := browser.Read(read)
			if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
				t.Fatalf("the tunnel was not closed for the wrong kind: %v", err)
			}
		})
	}
}

// TestRelayViewOnlyDropsInput: on a view-only desktop the browser's input
// never reaches the device, a picture-quality packet does, and a key hidden
// behind a picture setting in one frame is dropped with the frame.
func TestRelayViewOnlyDropsInput(t *testing.T) {
	w := newRelayWorld(t, time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	agent, browser := pairedRelay(t, w, ctx, relayProtocolKVM, true)
	if err := browser.Write(ctx, websocket.MessageText, []byte("2")); err != nil {
		t.Fatal(err)
	}
	quality := []byte{0, 5, 0, 10, 1, 50, 4, 0, 0, 100}
	key := []byte{0, 1, 0, 6, 1, 65}
	// A lone key, then a key hidden after a picture setting, then a lone
	// picture setting: only the last reaches the agent.
	for _, m := range [][]byte{key, append(append([]byte{}, quality...), key...), quality} {
		if err := browser.Write(ctx, websocket.MessageBinary, m); err != nil {
			t.Fatal(err)
		}
	}
	var got []byte
	for {
		var err error
		if _, got, err = agent.Read(ctx); err != nil {
			t.Fatal(err)
		}
		if len(got) > 0 && got[0] == 0 {
			break
		}
	}
	if len(got) != len(quality) {
		t.Fatalf("the agent got %v, want only the lone picture-quality packet", got)
	}
}

// TestRelayTCPStaysRaw: a TCP relay is a raw byte pipe; the browser sends
// data that names no kind and it reaches the device both ways.
func TestRelayTCPStaysRaw(t *testing.T) {
	w := newRelayWorld(t, time.Minute)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	agent, browser := pairedRelay(t, w, ctx, relayProtocolTCP, false)
	raw := []byte{0x16, 0x03, 0x01, 0x00, 0x05} // looks like a TLS record, not a protocol number
	if err := browser.Write(ctx, websocket.MessageBinary, raw); err != nil {
		t.Fatal(err)
	}
	if _, got, err := agent.Read(ctx); err != nil || string(got) != string(raw) {
		t.Fatalf("the agent got %v %v, want the raw bytes", got, err)
	}
	back := []byte{1, 2, 3}
	if err := agent.Write(ctx, websocket.MessageBinary, back); err != nil {
		t.Fatal(err)
	}
	if _, got, err := browser.Read(ctx); err != nil || string(got) != string(back) {
		t.Fatalf("the browser got %v %v, want the raw bytes back", got, err)
	}
}
