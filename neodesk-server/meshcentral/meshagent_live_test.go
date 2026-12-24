//go:build meshagent_live

package meshcentral

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// TestMeshAgentLiveConnect runs an unmodified MeshCentral agent with the
// settings file the gateway writes: it asks to be enrolled and, approved,
// signs in.
func TestMeshAgentLiveConnect(t *testing.T) {
	gw, plain := newTestGateway(t)
	// Over TLS, as a server that knows its certificate: the agent's hash of
	// the certificate it saw is part of the sign-in
	srv := httptest.NewTLSServer(plain.Config.Handler)
	defer srv.Close()
	if !gw.SetWebCert(srv.Certificate().Raw) {
		t.Fatal("the gateway doesn't take the server's certificate")
	}
	queue := &recordedQueue{}
	gw.SetEnrollmentQueue(queue)
	meshID, err := NewMeshIDHex()
	if err != nil {
		t.Fatal(err)
	}
	if err := gw.SaveGroups([]MeshGroup{{ID: "default", Name: "NeoDeskInterop", MeshID: meshID}}); err != nil {
		t.Fatal(err)
	}

	// The agent reads the settings file named after it, next to it
	dir := t.TempDir()
	agent := filepath.Join(dir, "meshagent")
	if own := os.Getenv("MESHAGENT_BIN"); own != "" {
		err = copyFile(own, agent)
	} else {
		err = downloadMeshAgentLinux64(agent)
	}
	if err != nil {
		t.Fatal(err)
	}
	msh := gw.BuildMSH("NeoDeskInterop", meshID, strings.Replace(srv.URL, "https://", "wss://", 1)+"/agent.ashx")
	if err := os.WriteFile(filepath.Join(dir, "meshagent.msh"), []byte(msh), 0600); err != nil {
		t.Fatal(err)
	}

	ctx, stop := context.WithTimeout(context.Background(), 2*time.Minute)
	defer stop()
	// connect: stay in the foreground instead of asking to be installed
	cmd := exec.CommandContext(ctx, agent, "connect")
	cmd.Dir = dir
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan struct{})
	go func() { _ = cmd.Wait(); close(ended) }()
	defer func() { stop(); <-ended }()

	wait := func(what string, done func() bool) {
		t.Helper()
		for !done() {
			select {
			case <-ended:
				t.Fatalf("the agent ended before %s:\n%s", what, out.String())
			case <-time.After(200 * time.Millisecond):
			}
		}
	}
	wait("it asked to be enrolled", func() bool { return len(queue.taken()) > 0 })
	req := queue.taken()[0]
	approveAgent(t, gw, req.NodeID)
	wait("it signed in", func() bool { _, in := gw.agents.Load(req.DeviceID); return in })

	// The core must load and run a command: write a marker file in the
	// agent's working directory and wait for it. This fails if the core
	// never starts on the agent (e.g. a top-level require of a module the
	// agent's JavaScript engine does not have).
	marker := filepath.Join(dir, "command-ran")
	ran := func() bool { _, err := os.Stat(marker); return err == nil }
	wait("the core loaded and ran a command", func() bool {
		if ran() {
			return true
		}
		_ = gw.SendRunCommand(req.DeviceID, "test", "printf ok > "+marker, true)
		return ran()
	})

	// The browser names the protocol of its tunnel and sends its window's
	// size, as the console does: in a terminal tunnel a terminal of that size
	// starts, in a desktop tunnel it ends the tunnel.
	open := func(cctx context.Context, tunnel int, viewOnly bool) *websocket.Conn {
		t.Helper()
		id, _, err := gw.createRelayTunnel(req.DeviceID, "test", "/", tunnel, "test", false, viewOnly, nil)
		if err != nil {
			t.Fatal(err)
		}
		auth, err := gw.cookies.Encode(&RelayCookieData{RUserID: "test", NodeID: gw.MeshNodeID(req.DeviceID), ExpireMin: 240}, 240)
		if err != nil {
			t.Fatal(err)
		}
		url := fmt.Sprintf("%s/meshrelay.ashx?browser=1&p=%d&id=%s&auth=%s", strings.Replace(srv.URL, "https://", "wss://", 1), tunnel, id, auth)
		c, _, err := websocket.Dial(cctx, url, &websocket.DialOptions{HTTPClient: srv.Client()})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.CloseNow() })
		return c
	}
	shell := func(tunnel int) string {
		t.Helper()
		cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		c := open(cctx, tunnel, false)
		got := ""
		for sent := false; !strings.Contains(got, "33 101"); {
			_, data, err := c.Read(cctx)
			if err != nil {
				if cctx.Err() != nil {
					t.Fatalf("a terminal in a tunnel for %d neither starts nor ends: %q", tunnel, got)
				}
				return got
			}
			got += string(data)
			if !sent {
				sent = true
				_ = c.Write(cctx, websocket.MessageText, []byte("1"))
				_ = c.Write(cctx, websocket.MessageText, []byte(`{"ctrlChannel":"102938","type":"termsize","cols":101,"rows":33}`))
				_ = c.Write(cctx, websocket.MessageBinary, []byte("stty size\n"))
			}
		}
		return got
	}
	if got := shell(relayProtocolTerminal); strings.Contains(got, "ctrlChannel") {
		t.Errorf("the size went to the shell: %q", got)
	}
	if got := shell(relayProtocolKVM); got != RelayConnectSignal(false) {
		t.Errorf("a desktop tunnel gives a terminal: %q", got)
	}

	// A session that only watches: an agent ends the tunnel at once when the
	// rights don't let it see the desktop
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	c := open(cctx, relayProtocolKVM, true)
	for sent := false; ; sent = true {
		if _, _, err := c.Read(cctx); err != nil {
			if cctx.Err() == nil {
				t.Errorf("the agent refuses a view only session: %v", err)
			}
			break
		}
		if !sent {
			_ = c.Write(cctx, websocket.MessageText, []byte("2"))
		}
	}
}
