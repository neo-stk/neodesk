package meshcentral

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/coder/websocket"
)

// relayCtrlChannel marks the control messages (the terminal's size) the web
// client sends, the same number the agent's core answers on.
const relayCtrlChannel = "102938"

// fileActions are the file-session messages the web client sends. Anything
// else closes the tunnel, so a message of another session or a direct
// browser-to-agent channel cannot slip through.
var fileActions = map[string]bool{
	"ls": true, "mkdir": true, "rm": true,
	"download": true, "downloadack": true, "downloadcancel": true,
	"upload": true, "uploaddone": true, "uploadcancel": true,
}

// The exact keys each kind's control messages may carry. A message with any
// other key closes the tunnel, so a control field smuggled into a file
// message, or a key in another spelling, does not get through.
var terminalKeys = map[string]bool{"ctrlChannel": true, "type": true, "cols": true, "rows": true}
var fileKeys = map[string]bool{"action": true, "path": true, "reqid": true, "delfiles": true, "rec": true}

// kvmViewCommands are the MNG_KVM commands a view-only desktop may send: the
// picture quality, a pause or refresh, and which display to show. Keyboard,
// mouse and Ctrl+Alt+Del are not among them.
var kvmViewCommands = map[byte]bool{5: true, 6: true, 8: true, 11: true, 12: true, 13: true, 87: true}

// A browser names the kind of session it wants once, as the protocol number,
// right after the relay's connect signal, and after that sends only the data
// of that kind. tunnelGuard holds a relay to the kind its route opened and
// lets through only the messages the web client sends for it; a view-only
// desktop drops the browser's keyboard and mouse. One guard watches one
// browser socket.
type tunnelGuard struct {
	// want is the protocol the route opened the tunnel for.
	want int
	// viewOnly drops the browser's input on a desktop tunnel.
	viewOnly bool
	// raw is a TCP or UDP relay: a byte pipe with no kind named in it.
	raw bool
	// gotProtocol is set once the browser named the kind.
	gotProtocol bool
}

// newTunnelGuard guards a browser socket of the relay, or nothing when the
// relay is unknown (then browserFrame closes the socket).
func newTunnelGuard(meta *relayMeta) *tunnelGuard {
	if meta == nil {
		return nil
	}
	return &tunnelGuard{
		want:     meta.Protocol,
		viewOnly: meta.ViewOnly,
		raw:      meta.Protocol == relayProtocolTCP,
	}
}

// browserFrame decides what to do with one frame a browser sends toward the
// device: forward it, drop it (no reason), or close the tunnel (a reason). A
// browser socket without a guard (an unknown relay) is closed.
func browserFrame(g *tunnelGuard, typ websocket.MessageType, data []byte) (forward bool, closeReason string) {
	if g == nil {
		return false, "a tunnel keeps to the kind it was opened for"
	}
	return g.check(typ, data)
}

func (g *tunnelGuard) check(typ websocket.MessageType, data []byte) (forward bool, closeReason string) {
	const wrongKind = "a tunnel keeps to the kind it was opened for"
	// A TCP or UDP relay carries raw bytes with no kind named in them.
	if g.raw {
		return true, ""
	}
	if typ == websocket.MessageText {
		if !g.gotProtocol {
			if strings.TrimSpace(string(data)) != strconv.Itoa(g.want) {
				return false, wrongKind
			}
			g.gotProtocol = true
			return true, ""
		}
		if g.allowedControl(data) {
			return true, ""
		}
		return false, wrongKind
	}
	// A binary frame before the browser named the kind would be data of a
	// kind the tunnel never opened.
	if !g.gotProtocol {
		return false, wrongKind
	}
	switch g.want {
	case relayProtocolKVM:
		if g.viewOnly && !kvmViewOnlyFrame(data) {
			return false, ""
		}
		return true, ""
	case relayProtocolTerminal:
		return true, ""
	case relayProtocolFiles:
		// A file's pieces come with a zero byte in front
		if len(data) > 0 && data[0] == 0 {
			return true, ""
		}
		return false, wrongKind
	default:
		return false, wrongKind
	}
}

// allowedControl reports whether a browser's control message is one the web
// client sends for this kind. The message is read key by key into a map, by
// the exact names the agent reads, so a repeated or differently cased key
// (which the agent's JSON reads its own way) cannot show one thing to the
// server and another to the agent, and a message that does not parse, or
// carries any key the kind does not use, is not allowed.
func (g *tunnelGuard) allowedControl(data []byte) bool {
	var msg map[string]json.RawMessage
	if json.Unmarshal(data, &msg) != nil {
		return false
	}
	var keys map[string]bool
	switch g.want {
	case relayProtocolTerminal:
		keys = terminalKeys
	case relayProtocolFiles:
		keys = fileKeys
	default:
		return false
	}
	for k := range msg {
		if !keys[k] {
			return false
		}
	}
	switch g.want {
	case relayProtocolTerminal:
		return jsonString(msg["ctrlChannel"]) == relayCtrlChannel && jsonString(msg["type"]) == "termsize"
	case relayProtocolFiles:
		return fileActions[jsonString(msg["action"])]
	default:
		return false
	}
}

// jsonString is the string a JSON value holds, or "" when it is not a string.
func jsonString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return ""
}

// kvmViewOnlyFrame reports whether a desktop frame only looks at the screen.
// It reads the frame command by command: every MNG_KVM packet
// ([0, command, high, low, ...]) must be a view command and whole, so a key
// hidden after a picture setting, or a packet split across frames, drops the
// whole frame.
func kvmViewOnlyFrame(data []byte) bool {
	for off := 0; off < len(data); {
		if off+4 > len(data) || data[off] != 0 {
			return false
		}
		size := int(data[off+2])<<8 | int(data[off+3])
		if size < 4 || off+size > len(data) {
			return false
		}
		if !kvmViewCommands[data[off+1]] {
			return false
		}
		off += size
	}
	return true
}
