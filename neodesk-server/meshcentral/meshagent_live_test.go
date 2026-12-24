//go:build meshagent_live

package meshcentral

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
}
