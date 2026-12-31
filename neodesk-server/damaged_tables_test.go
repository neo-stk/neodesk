package main

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// startNeeds are the tables without which the server or its console doesn't
// start: accounts, permissions, settings, what is blocked, and the servers
// that run on the database (server_instances, read right after a crash). A
// server that can't read them must not run as if they were empty. Every
// other table may be damaged, and a new one belongs here only for the same
// reason.
var startNeeds = []string{
	"access_tokens", "admin_tokens", "blocklist_entries", "chat_settings", "org_settings",
	"role_permissions", "server_config", "server_instances", "settings", "users",
}

// TestDamagedTablesServerHelper is the server of the test below, in a
// process of its own.
func TestDamagedTablesServerHelper(t *testing.T) {
	if os.Getenv("NEODESK_TEST_SERVER") != "1" {
		t.Skip("only a helper")
	}
	os.Args = []string{"neodesk-server", "-db", "db.sqlite3", "-key-file", "id"}
	main()
}

// A table the start doesn't need may be damaged: the server and the console
// come up, and the log names each table whose rows the start would have
// brought up to date, once.
func TestTheServerStartsWithDamagedTables(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "db.sqlite3")
	runUntilConsole(t, dir)

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	var size int64
	if err := db.QueryRow(`PRAGMA page_size`).Scan(&size); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query(`SELECT name, rootpage FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND rootpage > 0`)
	if err != nil {
		t.Fatal(err)
	}
	pages := map[string]int64{}
	for rows.Next() {
		var name string
		var page int64
		if err := rows.Scan(&name, &page); err != nil {
			t.Fatal(err)
		}
		pages[name] = page
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	db.Close()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	damaged := 0
	for name, page := range pages {
		if slices.Contains(startNeeds, name) {
			continue
		}
		if _, err := f.WriteAt(bytes.Repeat([]byte{0xff}, int(size)), (page-1)*size); err != nil {
			t.Fatal(err)
		}
		damaged++
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if damaged < 150 {
		t.Fatalf("damaged only %d of %d tables", damaged, len(pages))
	}

	log := runUntilConsole(t, dir)
	for _, table := range []string{"saved_reports", "studio_flows", "tickets", "remote_commands", "wazuh_link_suggestions", "user_preferences"} {
		if n := strings.Count(log, "the database table "+table+" is damaged"); n != 1 {
			t.Errorf("the log names %s %d times, want once", table, n)
		}
	}
}

// runUntilConsole starts the server in dir, waits until its console listens,
// ends it and returns its log.
func runUntilConsole(t *testing.T, dir string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	logFile := filepath.Join(dir, "log")
	out, err := os.Create(logFile)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDamagedTablesServerHelper$")
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, out, out
	signal, port := freePorts(t, 10), strconv.Itoa
	cmd.Env = append(os.Environ(), "NEODESK_TEST_SERVER=1", "DATABASE_URL="+filepath.Join(dir, "db.sqlite3"), "DB_PATH="+filepath.Join(dir, "db.sqlite3"),
		"DATA_DIR="+filepath.Join(dir, "data"), "SIGNAL_PORT="+port(signal+1), "RELAY_PORT="+port(signal+2), "GO_API_PORT="+port(signal+5),
		"API_PORT="+port(signal+6), "CDAP_PORT="+port(signal+7), "NODE_CONTROL_PORT="+port(signal+8), "CONSOLE_PORT="+port(signal+9))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	read := func() string {
		raw, _ := os.ReadFile(logFile)
		return string(raw)
	}
	for {
		log := read()
		if strings.Contains(log, "[console] listening on") {
			cancel()
			<-ended
			return log
		}
		if strings.Contains(log, "Failed to start console") {
			cancel()
			<-ended
			t.Fatalf("the console did not start:\n%s", tail(log))
		}
		select {
		case err := <-ended:
			t.Fatalf("the server ended (%v):\n%s", err, tail(read()))
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func tail(log string) string { return log[max(0, len(log)-2000):] }

// freePorts is the first of n free TCP ports in a row.
func freePorts(t *testing.T, n int) int {
	t.Helper()
next:
	for range 50 {
		first, err := net.Listen("tcp", ":0")
		if err != nil {
			t.Fatal(err)
		}
		from := first.Addr().(*net.TCPAddr).Port
		first.Close()
		for i := range n {
			l, err := net.Listen("tcp", fmt.Sprintf(":%d", from+i))
			if err != nil {
				continue next
			}
			l.Close()
		}
		return from
	}
	t.Fatal("no free ports in a row")
	return 0
}
