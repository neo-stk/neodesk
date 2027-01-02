//go:build meshagent_live

package meshcentral

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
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
	certFile := filepath.Join(t.TempDir(), "web.der")
	setWebCert := func(der []byte) {
		t.Helper()
		if err := os.WriteFile(certFile, der, 0600); err != nil {
			t.Fatal(err)
		}
		gw.SetWebCertFile(certFile)
	}
	setWebCert(srv.Certificate().Raw)
	if gw.webCertDigest() == "" {
		t.Fatal("the gateway doesn't take the server's certificate")
	}
	queue := &recordedQueue{}
	gw.SetEnrollmentQueue(queue)
	meshID := NewMeshIDHex()
	if err := gw.SaveGroups([]MeshGroup{{ID: "default", Name: "NeoDeskInterop", MeshID: meshID}}); err != nil {
		t.Fatal(err)
	}

	// The agent reads the settings file named after it, next to it
	dir := t.TempDir()
	agent := filepath.Join(dir, "meshagent")
	var err error
	if own := os.Getenv("MESHAGENT_BIN"); own != "" {
		err = copyFile(own, agent)
	} else {
		err = downloadMeshAgentLinux64(agent)
	}
	if err != nil {
		t.Fatal(err)
	}
	msh, err := gw.BuildMSH("NeoDeskInterop", meshID, strings.Replace(srv.URL, "https://", "wss://", 1)+"/agent.ashx")
	if err != nil {
		t.Fatal(err)
	}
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

	// A command that still runs doesn't keep the next one from running: the
	// first ends when the second has written its file
	second := filepath.Join(dir, "second-ran")
	if err := gw.SendRunCommand(req.DeviceID, "test", "while [ -d "+dir+" ] && [ ! -e "+second+" ]; do sleep 0.1; done", true); err != nil {
		t.Fatal(err)
	}
	if err := gw.SendRunCommand(req.DeviceID, "test", "printf ok > "+second, true); err != nil {
		t.Fatal(err)
	}
	wait("it ran a second command beside the first", func() bool { _, err := os.Stat(second); return err == nil })

	// The agent names the address to wake it by
	wait("it sent its network addresses", func() bool { return MeshMACFromPeerConfig(gw.db, req.DeviceID) != "" })

	// The browser names the protocol of its tunnel and sends its window's
	// size, as the console does: in a terminal tunnel a terminal of that size
	// starts, in a desktop tunnel it ends the tunnel.
	open := func(cctx context.Context, tunnel int, viewOnly bool) *websocket.Conn {
		t.Helper()
		id, _, err := gw.createRelayTunnel(req.DeviceID, "test", "/", tunnel, "test", false, viewOnly, nil)
		if err != nil {
			t.Fatal(err)
		}
		auth, err := gw.cookies.Encode(&RelayCookieData{RUserID: "test", NodeID: gw.MeshNodeID(req.DeviceID), ExpireMin: 240, Browser: true, RelayID: id}, 240)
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

	// Files: what is a folder, a file whose pieces start with a zero and a
	// brace, and one sent to the agent
	share := t.TempDir()
	if err := os.Mkdir(filepath.Join(share, "a.folder"), 0755); err != nil {
		t.Fatal(err)
	}
	content := bytes.Repeat([]byte("\x00{\x01"), 200_000)
	if err := os.WriteFile(filepath.Join(share, "file"), content, 0644); err != nil {
		t.Fatal(err)
	}
	fctx, stopFiles := context.WithTimeout(ctx, 40*time.Second)
	defer stopFiles()
	files := open(fctx, relayProtocolFiles, false)
	type message struct {
		Action string
		Name   string
		Error  string
		Dir    []struct {
			N string
			T int
		}
	}
	send := func(v map[string]any) {
		t.Helper()
		b, _ := json.Marshal(v)
		if err := files.Write(fctx, websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
	}
	// next is the agent's next message, or a piece of a file without its zero
	next := func() (m message, piece []byte) {
		t.Helper()
		for {
			typ, data, err := files.Read(fctx)
			if err != nil {
				t.Fatal(err)
			}
			if typ == websocket.MessageBinary && data[0] == 0 {
				return m, data[1:]
			}
			if json.Unmarshal(data, &m) == nil && m.Action != "" {
				return m, nil
			}
		}
	}
	if _, _, err := files.Read(fctx); err != nil {
		t.Fatal(err)
	}
	if err := files.Write(fctx, websocket.MessageText, []byte("5")); err != nil {
		t.Fatal(err)
	}
	send(map[string]any{"action": "ls", "reqid": 1, "path": share})
	kinds := map[string]int{}
	m, _ := next()
	for _, e := range m.Dir {
		kinds[e.N] = e.T
	}
	if kinds["a.folder"] != 2 || kinds["file"] != 3 {
		t.Errorf("the folder's list: %v", kinds)
	}
	send(map[string]any{"action": "download", "reqid": 2, "path": filepath.Join(share, "file")})
	var got []byte
	for m, piece := next(); m.Action != "downloaddone"; m, piece = next() {
		if piece != nil {
			got = append(got, piece...)
			send(map[string]any{"action": "downloadack", "reqid": 2})
		} else if m.Action != "downloadstart" {
			t.Fatalf("the download: %s", m.Action)
		}
	}
	if !bytes.Equal(got, content) {
		t.Errorf("%d of %d bytes came, or others", len(got), len(content))
	}
	send(map[string]any{"action": "upload", "reqid": 3, "path": filepath.Join(share, "sent")})
	for rest := content; len(rest) > 0; {
		n := min(len(rest), 65536)
		if err := files.Write(fctx, websocket.MessageBinary, append([]byte{0}, rest[:n]...)); err != nil {
			t.Fatal(err)
		}
		rest = rest[n:]
		if m, _ := next(); m.Action != "uploadack" {
			t.Fatalf("the upload: %s", m.Action)
		}
	}
	send(map[string]any{"action": "uploaddone", "reqid": 3})
	if m, _ := next(); m.Action != "uploaddone" {
		t.Fatalf("the upload's end: %s", m.Action)
	}
	if sent, err := os.ReadFile(filepath.Join(share, "sent")); err != nil || !bytes.Equal(sent, content) {
		t.Errorf("%d of %d bytes arrived, or others: %v", len(sent), len(content), err)
	}

	// Changes: each is answered, with the reason when it wasn't made. A
	// folder goes with what is in it, and never what a link in it points to
	old := filepath.Join(share, "old $(touch ran)")
	kept := filepath.Join(share, "kept")
	for _, dir := range []string{filepath.Join(old, "deep", ".er"), kept} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "file"), nil, 0644); err != nil {
			t.Fatal(err)
		}
	}
	for _, link := range []string{filepath.Join(old, "link"), filepath.Join(share, "link")} {
		if err := os.Symlink(kept, link); err != nil {
			t.Fatal(err)
		}
	}
	for i, c := range []struct {
		ask  map[string]any
		want string
	}{
		{map[string]any{"action": "mkdir", "path": filepath.Join(share, "new")}, ""},
		{map[string]any{"action": "mkdir", "path": filepath.Join(share, "new")}, "exists"},
		{map[string]any{"action": "mkdir", "path": filepath.Join(share, "none", "new")}, "access"},
		{map[string]any{"action": "rm", "path": share, "delfiles": []string{filepath.Base(old)}, "rec": 1}, ""},
		{map[string]any{"action": "rm", "path": share, "delfiles": []string{"link"}, "rec": 1}, ""},
		{map[string]any{"action": "rm", "path": share, "delfiles": []string{"file"}}, ""},
		{map[string]any{"action": "rm", "path": share, "delfiles": []string{""}, "rec": 1}, "access"},
		{map[string]any{"action": "rm", "path": share, "delfiles": []string{".."}, "rec": 1}, "access"},
		{map[string]any{"action": "ls", "path": filepath.Join(share, "none")}, "gone"},
		{map[string]any{"action": "ls", "path": filepath.Join(share, "new")}, ""},
	} {
		c.ask["reqid"] = 10 + i
		send(c.ask)
		if m, _ := next(); m.Action != c.ask["action"] || m.Error != c.want {
			t.Errorf("%v: %+v, want the error %q", c.ask, m, c.want)
		}
	}
	for path, want := range map[string]bool{old: false, filepath.Join(share, "file"): false, filepath.Join(share, "link"): false,
		filepath.Join(share, "new"): true, filepath.Join(kept, "file"): true} {
		if _, err := os.Lstat(path); (err == nil) != want {
			t.Errorf("%s is there: %v, want %v", path, err == nil, want)
		}
	}

	// A tunnel to a server with another certificate than the control channel's
	// is refused, unless the gateway names that certificate as its own
	key, der, _ := generateAgentKeyAndCert(t)
	reached := make(chan struct{}, 8)
	other := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached <- struct{}{} }))
	other.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	shaken := make(chan struct{}, 8)
	other.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		if s == http.StateClosed {
			shaken <- struct{}{}
		}
	}
	other.StartTLS()
	defer other.Close()
	tunnel := func() {
		t.Helper()
		if err := gw.SendTunnel(req.DeviceID, strings.Replace(other.URL, "https://", "wss://", 1)+"/meshrelay.ashx?p=1", 0, false, nil); err != nil {
			t.Fatal(err)
		}
	}
	tunnel()
	select {
	case <-reached:
		t.Error("the agent opens a tunnel to a server with a foreign certificate")
	case <-shaken:
	case <-ctx.Done():
		t.Fatal("the agent doesn't try the tunnel")
	}
	setWebCert(der)
	tunnel()
	select {
	case <-reached:
	case <-shaken:
		t.Error("the agent refuses the renewed certificate the gateway names")
	case <-ctx.Done():
		t.Fatal("the agent doesn't try the tunnel with the renewed certificate")
	}
	setWebCert(srv.Certificate().Raw)

	// Without a named certificate a refused tunnel makes the agent sign in
	// again, so that it sees the present one
	gw.webCert = webCertHashes{}
	before, _ := gw.agents.Load(req.DeviceID)
	tunnel()
	wait("it signed in again", func() bool {
		now, in := gw.agents.Load(req.DeviceID)
		return in && now != before || len(reached) > 0
	})
	if len(reached) > 0 {
		t.Error("the agent opens a tunnel to a server with a foreign certificate when none is named")
	}
}
