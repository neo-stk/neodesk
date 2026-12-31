package relay

import (
	"bytes"
	"fmt"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
)

type lockedBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestAPortCheckLeavesNoLogLine: a connection that closes before its
// first byte is a port check (the relay node container's health check
// every 10 s, nc -z, a load balancer) and logs nothing; a connection that
// breaks off in the middle of a frame is still logged.
func TestAPortCheckLeavesNoLogLine(t *testing.T) {
	logs := &lockedBuf{}
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	cfg := config.DefaultConfig()
	cfg.RelayPort = relayPort(t)
	srv := New(cfg)
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	addr := fmt.Sprintf("127.0.0.1:%d", cfg.RelayPort)

	for i := 0; i < 3; i++ {
		c, err := net.DialTimeout("tcp", addr, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
	}
	// A frame header announcing more bytes than ever come
	c, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c.Write([]byte{0x41})
	c.Close()

	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(logs.String(), "ReadRawProto failed") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := strings.Count(logs.String(), "ReadRawProto failed"); n != 1 {
		t.Fatalf("%d ReadRawProto lines, want 1 (the broken frame only):\n%s", n, logs.String())
	}
}
