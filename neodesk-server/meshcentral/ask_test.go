package meshcentral

import (
	"context"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/neodeskapp/neodesk/neodesk-server/audit"
)

// agentCore reports the core an agent runs, as its coreinfo message does.
func agentCore(gw *Gateway, peerID string, info map[string]any) {
	v, _ := gw.agents.Load(peerID)
	v.(*AgentConn).handleCoreInfo(info)
}

// askWorld is a relay world whose agent is in a group that asks.
func askWorld(t *testing.T, asks Asks) *relayWorld {
	t.Helper()
	w := newRelayWorld(t, 5*time.Second)
	if err := w.gw.SaveGroups([]MeshGroup{{ID: "default", Name: "Default", Asks: asks}}); err != nil {
		t.Fatal(err)
	}
	if err := w.gw.AssignDeviceGroup("Mpeer0001", "default"); err != nil {
		t.Fatal(err)
	}
	agentCore(w.gw, "Mpeer0001", map[string]any{"value": "NeoCore", "asks": 1.0})
	return w
}

// A device somebody moved to another group stays there when its agent connects
// again, until that group is gone.
func TestAMovedDeviceStaysInItsGroup(t *testing.T) {
	gw, srv := newTestGateway(t)
	groups := []MeshGroup{{ID: "default", Name: "Default", MeshID: strings.Repeat("ab", 48)}, {ID: "lab", Name: "Lab", MeshID: strings.Repeat("cd", 48)}}
	if err := gw.SaveGroups(groups); err != nil {
		t.Fatal(err)
	}
	raw, err := hex.DecodeString(groups[0].MeshID)
	if err != nil {
		t.Fatal(err)
	}
	key, cert, node := generateAgentKeyAndCert(t)
	approveAgent(t, gw, node)
	peerID := meshPeerID(node)
	connect := func() string {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		conn, ok := agentHandshakeAs(t, ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/agent.ashx", key, cert, raw, "PC")
		if !ok {
			t.Fatal("the agent did not get in")
		}
		defer conn.CloseNow()
		for range 200 {
			if gw.IsConnected(peerID) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		stored, err := gw.db.GetConfig("mesh_group_id_" + peerID)
		if err != nil {
			t.Fatal(err)
		}
		return stored
	}
	own := connect()
	if err := gw.AssignDeviceGroup(peerID, "lab"); err != nil {
		t.Fatal(err)
	}
	if got := connect(); got != "lab" {
		t.Errorf("after the move and a new connection the group is %q, want lab", got)
	}
	if err := gw.SaveGroups(groups[:1]); err != nil {
		t.Fatal(err)
	}
	if got := connect(); got != own {
		t.Errorf("without that group it is %q, want the agent's own %q", got, own)
	}
}

// Each switch asks for its own kind of session, a port tunnel for any of them.
func TestWhichSessionsAsk(t *testing.T) {
	kinds := map[string]int{"desktop": relayProtocolKVM, "terminal": relayProtocolTerminal, "files": relayProtocolFiles, "tcp": relayProtocolTCP, "udp": relayProtocolTCP}
	for name, c := range map[string]struct {
		asks Asks
		want string
	}{
		"nothing":  {Asks{}, ""},
		"desktop":  {Asks{Desktop: true}, "desktop tcp udp"},
		"terminal": {Asks{Terminal: true}, "terminal tcp udp"},
		"files":    {Asks{Files: true}, "files tcp udp"},
	} {
		w := askWorld(t, c.asks)
		for kind, protocol := range kinds {
			opts := &TunnelOpts{}
			switch kind {
			case "tcp":
				opts.TCPAddr, opts.TCPPort = "127.0.0.1", 3389
			case "udp":
				opts.UDPAddr, opts.UDPPort = "127.0.0.1", 161
			}
			id, _, err := w.gw.createRelayTunnel("Mpeer0001", "anna", "/", protocol, kind, false, false, opts)
			if err != nil {
				t.Fatalf("%s, %s: %v", name, kind, err)
			}
			if got, want := w.gw.RelayAsks(id), strings.Contains(c.want, kind); got != want {
				t.Errorf("with %s on, a %s session asks: %v, want %v", name, kind, got, want)
			}
		}
	}
}

// An agent without our current core would open the session when it can't show
// the question, so it gets none while a switch is on.
func TestAnAgentThatCannotAskGetsNoSession(t *testing.T) {
	w := askWorld(t, Asks{Terminal: true})
	open := func(protocol int) error {
		_, _, err := w.gw.createRelayTunnel("Mpeer0001", "anna", "/", protocol, "kind", false, false, nil)
		return err
	}
	for name, info := range map[string]map[string]any{
		"an older NeoCore":   {"value": "NeoCore"},
		"MeshCentral's core": {"value": "MeshCore", "asks": 1.0},
	} {
		agentCore(w.gw, "Mpeer0001", info)
		if err := open(relayProtocolTerminal); !errors.Is(err, ErrCannotAsk) {
			t.Errorf("%s: %v, want the refusal", name, err)
		}
		if err := open(relayProtocolFiles); err != nil {
			t.Errorf("%s, files don't ask: %v", name, err)
		}
	}
}

// Until the person said yes nothing of the computer reaches the browser,
// whatever the agent sends, and the audit log has the answer.
func TestNothingComesThroughBeforeAYes(t *testing.T) {
	for _, state := range []string{"refused", "timeout", "nobody", "failed", "allowed"} {
		w := askWorld(t, Asks{Terminal: true})
		log := audit.NewLogger("")
		w.gw.SetAuditLogger(log)
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		agent, browser := pairedRelay(t, w, ctx, relayProtocolTerminal, false)
		say := func(typ websocket.MessageType, data string) {
			t.Helper()
			if err := agent.Write(ctx, typ, []byte(data)); err != nil {
				t.Fatal(err)
			}
		}
		ask := func(s string) string { return `{"ctrlChannel":"102938","type":"ask","state":"` + s + `"}` }
		say(websocket.MessageText, ask("waiting"))
		say(websocket.MessageBinary, "secret$ ")
		say(websocket.MessageText, `{"ctrlChannel":"102938","type":"console","msg":"secret"}`)
		say(websocket.MessageText, ask("made up"))
		say(websocket.MessageText, ask(state))
		say(websocket.MessageBinary, "after$ ")
		agent.Close(websocket.StatusNormalClosure, "")
		var got []string
		for {
			_, data, err := browser.Read(ctx)
			if err != nil {
				break
			}
			got = append(got, string(data))
		}
		want := []string{ask("waiting"), ask(state)}
		if state == "allowed" {
			want = append(want, "after$ ")
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s: the browser got %q, want %q", state, got, want)
		}
		answers := 0
		for _, e := range log.Recent(20) {
			if e.Details["event"] == "mesh_ask_answer" && e.Details["answer"] == state && e.Actor == "anna" && e.Target == "Mpeer0001" {
				answers++
			}
		}
		if answers != 1 {
			t.Errorf("%s: %d audit entries with the answer, want 1", state, answers)
		}
		cancel()
	}
}

// The agent builds a script or markup from the question: a name can't bring
// any into it, and the text has none in any language.
func TestTheQuestionIsPlainText(t *testing.T) {
	if got := askName(`ann"a' & do shell script \x <b>$(id)` + "\n`x`"); strings.ContainsAny(got, "'\"&\\<>$`\n") {
		t.Errorf("the name became %q", got)
	}
	if got := askName("apikey:backup"); got != "backup (API)" {
		t.Errorf("an API key is called %q", got)
	}
	w := askWorld(t, Asks{Files: true})
	for _, language := range []string{"ar", "cs", "da", "de", "en", "es", "fi", "fr", "hi", "hu", "id", "it", "ja", "ko", "nb", "nl", "pl", "pt", "ro", "sv", "th", "tr", "uk", "vi", "zh", "zh-TW"} {
		w.gw.SetAskLanguage(func() string { return language })
		v, _ := w.gw.agents.Load("Mpeer0001")
		for protocol, opts := range map[int]*TunnelOpts{relayProtocolFiles: {}, relayProtocolTCP: {TCPAddr: "10.0.0.5", TCPPort: 22}} {
			q, err := w.gw.questionFor(v.(*AgentConn), "anna", protocol, opts)
			if err != nil || !strings.Contains(q.text, "anna") || strings.ContainsAny(q.text, "'\"&\\<>$`{}\n") || opts.TCPPort > 0 && !strings.Contains(q.text, "10.0.0.5:22") {
				t.Errorf("%s: %q %v", language, q.text, err)
			}
		}
	}
}
