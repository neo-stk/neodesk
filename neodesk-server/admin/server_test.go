package admin

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/config"
	"github.com/neodeskapp/neodesk/neodesk-server/db"
	"github.com/neodeskapp/neodesk/neodesk-server/peer"
	"github.com/neodeskapp/neodesk/neodesk-server/security"
)

const testAdminPassword = "test-admin-password"

func setupTestAdmin(t *testing.T) (*Server, int) {
	t.Helper()

	cfg := config.DefaultConfig()
	// Find a free port
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to find free port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	cfg.AdminPort = port
	cfg.AdminPassword = testAdminPassword

	database, err := db.Open(":memory:")
	if err != nil {
		t.Fatalf("failed to open db: %v", err)
	}
	database.Migrate()
	t.Cleanup(func() { database.Close() })

	peerMap := peer.NewMap()
	srv := New(cfg, database, peerMap, "test")
	srv.SetAdminPassword(testAdminPassword)
	srv.SetBlocklist(security.NewBlocklist())

	ctx := context.Background()
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("failed to start admin: %v", err)
	}
	t.Cleanup(srv.Stop)

	return srv, port
}

func connectAdmin(t *testing.T, port int) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 2*time.Second)
	if err != nil {
		t.Fatalf("failed to connect to admin: %v", err)
	}
	t.Cleanup(func() { conn.Close() })

	// Read banner
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	reader := bufio.NewReader(conn)
	if prompt, err := reader.ReadString(' '); err != nil || prompt != "Password: " {
		t.Fatalf("expected password prompt, got %q (err: %v)", prompt, err)
	}
	fmt.Fprintf(conn, "%s\r\n", testAdminPassword)
	reader.ReadString('\n') // Authenticated.
	reader.ReadString('\n') // NeoDesk Admin Console
	reader.ReadString('\n') // Type 'help'...
	reader.ReadString('\n') // blank line

	return conn
}

func sendCommand(conn net.Conn, cmd string) string {
	// Read the prompt first
	buf := make([]byte, 4096)
	conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	conn.Read(buf) // "> " prompt

	// Send command
	fmt.Fprintf(conn, "%s\r\n", cmd)

	// Read response
	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var response strings.Builder
	for {
		n, err := conn.Read(buf)
		if n > 0 {
			response.Write(buf[:n])
		}
		if err != nil || n == 0 {
			break
		}
		// Check if we've received the next prompt
		if strings.Contains(response.String(), "> ") && response.Len() > 2 {
			break
		}
	}
	return response.String()
}

func TestAdminStatusCommand(t *testing.T) {
	_, port := setupTestAdmin(t)
	conn := connectAdmin(t, port)

	resp := sendCommand(conn, "status")
	if !strings.Contains(resp, "NeoDesk") {
		t.Errorf("status should contain server name, got: %s", resp)
	}
	if !strings.Contains(resp, "DB Peers") {
		t.Errorf("status should contain peer info, got: %s", resp)
	}
}

func TestAdminHelpCommand(t *testing.T) {
	_, port := setupTestAdmin(t)
	conn := connectAdmin(t, port)

	resp := sendCommand(conn, "help")
	if !strings.Contains(resp, "Available commands") {
		t.Errorf("help should list commands, got: %s", resp)
	}
}

func TestAdminPeersCount(t *testing.T) {
	_, port := setupTestAdmin(t)
	conn := connectAdmin(t, port)

	resp := sendCommand(conn, "peers count")
	if !strings.Contains(resp, "Total:") {
		t.Errorf("peers count should show total, got: %s", resp)
	}
}

func TestAdminDisabledByDefault(t *testing.T) {
	cfg := config.DefaultConfig()
	// AdminPort defaults to 0 (disabled)
	database, _ := db.Open(":memory:")
	database.Migrate()
	defer database.Close()

	srv := New(cfg, database, peer.NewMap(), "test")
	err := srv.Start(context.Background())
	if err != nil {
		t.Errorf("should not error when disabled, got: %v", err)
	}
	srv.Stop()
}

func TestAdminRejectsEnabledPortWithoutPassword(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.AdminPort = 21115

	srv := New(cfg, nil, peer.NewMap(), "test")
	if err := srv.Start(context.Background()); err == nil {
		t.Fatal("expected enabled admin interface without password to be rejected")
	}
}

// The password the connection handler asks for is the one set on the
// server; a server that has none must not listen, whatever the config holds.
func TestAdminRefusesToListenWithoutServerPassword(t *testing.T) {
	cfg := config.DefaultConfig()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cfg.AdminPort = ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	cfg.AdminPassword = testAdminPassword

	srv := New(cfg, nil, peer.NewMap(), "test")
	if err := srv.Start(context.Background()); err == nil {
		srv.Stop()
		t.Fatal("the admin interface listened without a password to ask for")
	}
}

// Commands sent in the same write as the password are run: the password
// prompt and the command loop read from one buffer.
func TestAdminRunsCommandsSentWithThePassword(t *testing.T) {
	_, port := setupTestAdmin(t)
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	fmt.Fprintf(conn, "%s\nstatus\nquit\n", testAdminPassword)
	conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	var out strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := conn.Read(buf)
		out.Write(buf[:n])
		if err != nil {
			break
		}
	}
	if !strings.Contains(out.String(), "DB Peers") || !strings.Contains(out.String(), "Bye!") {
		t.Fatalf("status and quit sent with the password were not run, got: %q", out.String())
	}
}

// Stop closes the connections that are still open and waits for them.
func TestAdminStopClosesOpenConnections(t *testing.T) {
	srv, port := setupTestAdmin(t)
	conn := connectAdmin(t, port)
	sendCommand(conn, "status")

	stopped := make(chan struct{})
	go func() {
		srv.Stop()
		close(stopped)
	}()
	select {
	case <-stopped:
	case <-time.After(15 * time.Second):
		t.Fatal("Stop did not return")
	}

	conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 4096)
	for {
		_, err := conn.Read(buf)
		if err == nil {
			continue
		}
		if ne, ok := err.(net.Error); ok && ne.Timeout() {
			t.Fatal("the connection is still open after Stop")
		}
		return
	}
}

// ban and unban write the live peer under the map's lock: run with -race,
// this fails when they write through the entry while the map is read.
func TestBanWritesThePeerUnderTheMapLock(t *testing.T) {
	srv, port := setupTestAdmin(t)
	if err := srv.db.UpsertPeer(&db.Peer{ID: "LOCKBAN1", Status: "ONLINE"}); err != nil {
		t.Fatal(err)
	}
	srv.peers.Put(&peer.Entry{ID: "LOCKBAN1", LastReg: time.Now()})
	conn := connectAdmin(t, port)

	done := make(chan struct{})
	read := make(chan struct{})
	go func() {
		defer close(read)
		for {
			select {
			case <-done:
				return
			default:
				srv.peers.GetStats(config.DegradedThreshold, config.CriticalThreshold)
			}
		}
	}()
	sendCommand(conn, "ban LOCKBAN1")
	sendCommand(conn, "unban LOCKBAN1")
	resp := sendCommand(conn, "ban LOCKBAN1")
	close(done)
	<-read

	if !strings.Contains(resp, "banned") {
		t.Fatalf("ban answered %q", resp)
	}
	if snap, ok := srv.peers.GetSnapshot("LOCKBAN1", config.DegradedThreshold, config.CriticalThreshold); !ok || !snap.Banned {
		t.Fatalf("live peer after ban: %+v", snap)
	}
}

// brokenBlocklistStore can't keep an entry.
type brokenBlocklistStore struct{ db.Database }

func (brokenBlocklistStore) SaveBlocklistEntry(*db.BlocklistEntry) error {
	return errors.New("database is locked")
}

// TestAdminReportsAnEntryThatIsNotBlocked: an entry the database didn't
// take is not blocked, and the command says so.
func TestAdminReportsAnEntryThatIsNotBlocked(t *testing.T) {
	srv, _ := setupTestAdmin(t)
	if err := srv.blocklist.UseStore(brokenBlocklistStore{srv.db}); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"203.0.113.9", "123456789", "203.0.113.0/24"} {
		client, server := net.Pipe()
		go func() {
			srv.cmdBlocklist(server, []string{"add", value})
			server.Close()
		}()
		out, err := io.ReadAll(client)
		if err != nil || !strings.Contains(string(out), "database is locked") {
			t.Errorf("%s: %q (%v), want the error", value, out, err)
		}
	}
	if n := srv.blocklist.Count(); n != 0 {
		t.Errorf("%d entries, want none", n)
	}
}

// An entry of the blocklist file would be back after a restart, so rm
// leaves it and names the file.
func TestAdminLeavesAnEntryOfTheBlocklistFile(t *testing.T) {
	srv, _ := setupTestAdmin(t)
	file := filepath.Join(t.TempDir(), "blocklist.txt")
	if err := os.WriteFile(file, []byte("203.0.113.9\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := srv.blocklist.LoadFromFile(file); err != nil {
		t.Fatal(err)
	}
	client, server := net.Pipe()
	go func() {
		srv.cmdBlocklist(server, []string{"rm", "203.0.113.9"})
		server.Close()
	}()
	out, err := io.ReadAll(client)
	if err != nil || !strings.Contains(string(out), file) || !srv.blocklist.IsIPBlocked("203.0.113.9") {
		t.Errorf("rm: %q (%v), want the file named and the address blocked", out, err)
	}
}
