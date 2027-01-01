package meshcentral

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode"

	"github.com/coder/websocket"
	"github.com/neodeskapp/neodesk/neodesk-server/audit"
	"github.com/neodeskapp/neodesk/neodesk-server/console/static"
)

// Asking the person at the computer before a session. A mesh group says for
// desktop, terminal and files whether its devices ask. The server decides it
// for every tunnel (createRelayTunnel), the agent's core shows the question
// (neocore.js, consentAsk) and says what came of it, and until the person
// said yes the relay passes nothing of the computer on (askGate).

// The consent bits of a tunnel, MeshCentral's numbers.
const (
	askDesktopBit  = 8
	askTerminalBit = 16
	askFilesBit    = 32
)

// askSeconds is how long the question stays; no answer counts as a refusal.
const askSeconds = 30

// ErrCannotAsk refuses a session that needs a question to an agent whose core
// can't ask it as it should: one this server hasn't renewed yet, or one that
// isn't NeoDesk's. Without the question the session would just open.
var ErrCannotAsk = errors.New("the agent on this computer can't ask the person there: connect the agent again, or turn the question off for its mesh group")

// Asks says for what the devices of a mesh group ask the person at the
// computer.
type Asks struct {
	Desktop  bool `json:"ask_desktop"`
	Terminal bool `json:"ask_terminal"`
	Files    bool `json:"ask_files"`
}

// Names is what is asked for, for the audit log: "desktop, files".
func (a Asks) Names() string {
	var out []string
	for _, one := range []struct {
		on   bool
		name string
	}{{a.Desktop, "desktop"}, {a.Terminal, "terminal"}, {a.Files, "files"}} {
		if one.on {
			out = append(out, one.name)
		}
	}
	if out == nil {
		return "nothing"
	}
	return strings.Join(out, ", ")
}

// bits are the consent bits for a tunnel of a protocol. Through a port tunnel
// a desktop, a terminal or files can be reached as well (RDP, SSH, a file
// share), so it asks as soon as one of them does.
func (a Asks) bits(protocol int) uint32 {
	var all uint32
	if a.Desktop {
		all |= askDesktopBit
	}
	if a.Terminal {
		all |= askTerminalBit
	}
	if a.Files {
		all |= askFilesBit
	}
	switch protocol {
	case relayProtocolKVM:
		return all & askDesktopBit
	case relayProtocolTerminal:
		return all & askTerminalBit
	case relayProtocolFiles:
		return all & askFilesBit
	default:
		return all
	}
}

// DeviceAsks is what the mesh group of a device asks for: the group somebody
// moved it to, else the one of its .msh file.
func (g *Gateway) DeviceAsks(peerID string) (Asks, error) {
	groups, err := g.ListGroups()
	if err != nil {
		return Asks{}, err
	}
	stored, err := g.db.GetConfig("mesh_group_id_" + peerID)
	if err != nil {
		return Asks{}, fmt.Errorf("read the mesh group of %s: %w", peerID, err)
	}
	for _, gr := range groups {
		if gr.ID == stored {
			return gr.Asks, nil
		}
	}
	if v, ok := g.agents.Load(peerID); ok {
		if ac, _ := v.(*AgentConn); ac != nil && len(ac.meshRaw) > 0 {
			for _, gr := range groups {
				if gr.isMesh(ac.meshRaw) {
					return gr.Asks, nil
				}
			}
			return Asks{}, nil
		}
	}
	// The agent isn't here, so its stored mesh id has to tell
	for _, gr := range groups {
		if raw, err := hex.DecodeString(NormalizeMeshIDHex(gr.MeshID)); err == nil && storedMeshID(raw) == stored {
			return gr.Asks, nil
		}
	}
	return Asks{}, nil
}

// question is what the agent asks before it opens a tunnel; bits is 0 when it
// doesn't ask.
type question struct {
	bits uint32
	text string
	// who is the account, or that it is somebody with a guest link
	who string
}

// questionFor decides whether a tunnel asks and what. account is who opened
// the tunnel, as the server knows it.
func (g *Gateway) questionFor(ac *AgentConn, account string, protocol int, opts *TunnelOpts) (question, error) {
	texts := g.askTexts()
	q := question{who: askName(account)}
	if opts.Guest {
		q.who = askText(texts["ask_guest"])
	}
	asks, err := g.DeviceAsks(ac.peerID)
	if err != nil {
		return q, err
	}
	q.bits = asks.bits(protocol)
	if q.bits == 0 {
		return q, nil
	}
	if !ac.canAsk.Load() {
		return q, ErrCannotAsk
	}
	key, target := "ask_port_question", ""
	switch {
	case opts.TCPPort > 0:
		target = askTarget(opts.TCPAddr, opts.TCPPort)
	case opts.UDPPort > 0:
		target = askTarget(opts.UDPAddr, opts.UDPPort)
	case protocol == relayProtocolKVM:
		key = "ask_desktop_question"
	case protocol == relayProtocolTerminal:
		key = "ask_terminal_question"
	case protocol == relayProtocolFiles:
		key = "ask_files_question"
	}
	q.text = strings.NewReplacer("{name}", q.who, "{target}", target).Replace(askText(texts[key]))
	return q, nil
}

// askName is an account's name as the question shows it. The agent builds a
// script (macOS) or markup (Linux) from the text, so only letters, digits and
// the signs a name is made of stay.
func askName(account string) string {
	if key, ok := strings.CutPrefix(account, "apikey:"); ok {
		account = key + " (API)"
	}
	return askClean(account, 64)
}

func askTarget(host string, port int) string {
	return askClean(net.JoinHostPort(host, strconv.Itoa(port)), 80)
}

func askClean(text string, limit int) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) || strings.ContainsRune(" .-_@+():[]", r) {
			return r
		}
		return -1
	}, text)
	text = strings.Join(strings.Fields(text), " ")
	if r := []rune(text); len(r) > limit {
		text = string(r[:limit])
	}
	return text
}

// askText is one of our own texts without the signs that mean something to
// the scripts and the markup the agent builds.
func askText(text string) string {
	return strings.NewReplacer("'", "’", `"`, "”", "\n", " ", "`", "", "$", "", `\`, "", "<", "", ">", "", "&", "").Replace(text)
}

// SetAskLanguage says which language the question is in: the console's default
// one, since nobody knows what the person at the computer reads.
func (g *Gateway) SetAskLanguage(language func() string) { g.askLanguage.Store(&language) }

// askTexts are the texts of the question, English for one a language lacks.
func (g *Gateway) askTexts() map[string]string {
	out := map[string]string{}
	languages := []string{"en"}
	if f := g.askLanguage.Load(); f != nil {
		languages = append(languages, (*f)())
	}
	for _, language := range languages {
		for key, text := range meshTexts(language) {
			if text != "" {
				out[key] = text
			}
		}
	}
	return out
}

var meshTextsRead sync.Map

// meshTexts are the texts of the section mesh in one of the console's
// languages.
func meshTexts(language string) map[string]string {
	if kept, ok := meshTextsRead.Load(language); ok {
		return kept.(map[string]string)
	}
	files, err := static.Files()
	if err != nil {
		return nil
	}
	raw, err := fs.ReadFile(files, "lang/"+language+".json")
	if err != nil {
		return nil
	}
	var texts struct {
		Mesh map[string]any `json:"mesh"`
	}
	if err := json.Unmarshal(bytes.TrimPrefix(raw, []byte("\ufeff")), &texts); err != nil {
		log.Printf("[mesh] the texts in %s: %v", language, err)
		return nil
	}
	out := map[string]string{}
	for key, v := range texts.Mesh {
		if text, ok := v.(string); ok {
			out[key] = text
		}
	}
	meshTextsRead.Store(language, out)
	return out
}

// askGate holds a relay back until the person at the computer said yes. Every
// tunnel has one; asked says whether it holds anything.
type askGate struct {
	asked bool
	open  atomic.Bool
}

// askStates are what the agent's core says about the question, as it goes into
// the audit log.
var askStates = map[string]bool{"waiting": true, "allowed": true, "refused": true, "timeout": true, "nobody": true, "failed": true}

// agentFrame reports whether a message of the agent goes on to the browser.
// Before a yes only what came of the question does.
func (g *Gateway) agentFrame(meta *relayMeta, f relayFrame) bool {
	if meta == nil || !meta.ask.asked || meta.ask.open.Load() {
		return true
	}
	if f.typ != websocket.MessageText {
		return false
	}
	var msg struct {
		Channel string `json:"ctrlChannel"`
		Type    string `json:"type"`
		State   string `json:"state"`
	}
	if json.Unmarshal(f.data, &msg) != nil || msg.Channel != relayCtrlChannel || msg.Type != "ask" || !askStates[msg.State] {
		return false
	}
	if msg.State == "waiting" {
		return true
	}
	if msg.State == "allowed" {
		meta.ask.open.Store(true)
	}
	if g.auditLog != nil {
		g.auditLog.Log(audit.ActionPeerUpdated, meta.UserID, meta.PeerID, map[string]string{
			"event": "mesh_ask_answer", "type": meta.SessionType, "answer": msg.State,
		})
	}
	return true
}

// RelayAsks reports whether the person at the computer is asked before the
// relay opens.
func (g *Gateway) RelayAsks(relayID string) bool {
	meta := g.getRelayMeta(relayID)
	return meta != nil && meta.ask.asked
}
