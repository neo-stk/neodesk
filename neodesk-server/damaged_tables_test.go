package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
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

	"github.com/neodeskapp/neodesk/neodesk-server/console/backup"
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
	if os.Getenv("NEODESK_TEST_NAMES") == "silent" {
		silentNames(t)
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

	if damaged := damageTables(t, path, func(table string) bool { return !slices.Contains(startNeeds, table) }); len(damaged) < 150 {
		t.Fatalf("damaged only %d tables", len(damaged))
	}

	log, _ := runUntilConsole(t, dir)
	for _, table := range []string{"saved_reports", "studio_flows", "tickets", "remote_commands", "wazuh_link_suggestions", "user_preferences"} {
		if n := strings.Count(log, "the database table "+table+" is damaged"); n != 1 {
			t.Errorf("the log names %s %d times, want once", table, n)
		}
	}
}

// Every table of a server is sorted for the repair (package backup), and the
// repair of all it may empty at once gives a server that runs. A table that
// counts its rows without AUTOINCREMENT fails it here.
func TestTheStartRepairsADamagedDatabase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "db.sqlite3")
	runUntilConsole(t, dir)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO tickets (id, title, created_by) VALUES (41, 'lost', 'a')`); err != nil {
		t.Fatal(err)
	}
	var accounts int
	if err := errors.Join(db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&accounts), db.Close()); err != nil {
		t.Fatal(err)
	}
	tables := damageTables(t, path, func(table string) bool {
		sorted, emptied := backup.SortedForRepair(table)
		if !sorted {
			t.Errorf("%s is in none of the lists of console/backup/repairtables.go", table)
		}
		return emptied
	})
	var out strings.Builder
	if code := subcommands["repair-database"].run([]string{"--yes"}, strings.NewReader(""), &out, &out); code == 0 {
		t.Errorf("repaired without a database: %s", &out)
	}
	t.Setenv("DATABASE_URL", path)
	out.Reset()
	if code := subcommands["repair-database"].run([]string{"--check"}, strings.NewReader(""), &out, &out); code != 3 || !strings.Contains(out.String(), "tickets") {
		t.Errorf("--check: %d, %s", code, &out)
	}
	if code := subcommands["repair-database"].run(nil, strings.NewReader("n\n"), &out, &out); code != 1 || !strings.Contains(out.String(), "Nothing changed") {
		t.Errorf("answered no: %d, %s", code, &out)
	}
	if code := subcommands["repair-database"].run([]string{"--yes"}, strings.NewReader(""), &out, &out); code != 0 {
		t.Fatalf("the command answers %d: %s", code, &out)
	}

	rowsBefore := func() string {
		out.Reset()
		if code := subcommands["repair-database"].run([]string{"--rows-before"}, strings.NewReader(""), &out, &out); code != 0 {
			t.Errorf("--rows-before answers %d", code)
		}
		return strings.TrimSpace(out.String())
	}
	if got := rowsBefore(); got != "0" {
		t.Errorf("--rows-before says %q while tables are damaged, want 0", got)
	}
	before := time.Now().Unix()
	log, earlier := runUntilConsole(t, dir)
	if log = earlier + log; strings.Contains(log, "is damaged") || !strings.Contains(log, "Database repaired") {
		t.Errorf("the log after the repair of %d tables:\n%s", len(tables), log)
	}
	if at, err := strconv.ParseInt(rowsBefore(), 10, 64); err != nil || at < before || at > time.Now().Unix() {
		t.Errorf("--rows-before says %d after the repair, %v", at, err)
	}
	if db, err = sql.Open("sqlite", path); err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO tickets (title, created_by) VALUES ('new', 'a')`); err != nil {
		t.Fatal(err)
	}
	var ticket, still, entries int
	if err := db.QueryRow(`SELECT (SELECT id FROM tickets), (SELECT COUNT(*) FROM users),
		(SELECT COUNT(*) FROM audit_log WHERE action = 'database_repaired' AND details LIKE '%tickets%By: the server''s command line%')`).Scan(&ticket, &still, &entries); err != nil {
		t.Fatal(err)
	}
	if ticket != 42 || still != accounts || entries != 1 {
		t.Errorf("the new ticket is number %d, %d of %d accounts are there, %d audit entries", ticket, still, accounts, entries)
	}
}

// damageTables overwrites the first page of each table which picks, and
// names them.
func damageTables(t *testing.T, path string, which func(table string) bool) []string {
	t.Helper()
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
	var damaged []string
	for name, page := range pages {
		if !which(name) {
			continue
		}
		if _, err := f.WriteAt(bytes.Repeat([]byte{0xff}, int(size)), (page-1)*size); err != nil {
			t.Fatal(err)
		}
		damaged = append(damaged, name)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return damaged
}

// runUntilConsole starts the server in dir, waits until its console listens,
// ends it and returns its log. When another program took one of the free
// ports meanwhile, it tries others; earlier is the log of those starts, which
// have done what a server does only once, such as a repair.
func runUntilConsole(t *testing.T, dir string) (log, earlier string) {
	t.Helper()
	for range 3 {
		log, ok := tryUntilConsole(t, dir)
		if ok {
			return log, earlier
		}
		earlier += log
	}
	t.Fatal("no free ports")
	return "", ""
}

// tryUntilConsole is one start of runUntilConsole; false says that a port was
// taken.
func tryUntilConsole(t *testing.T, dir string) (string, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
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
			return log, true
		}
		if strings.Contains(log, "Failed to start console") {
			cancel()
			<-ended
			if strings.Contains(log, "address already in use") {
				return log, false
			}
			t.Fatalf("the console did not start:\n%s", tail(log))
		}
		select {
		case err := <-ended:
			if log := read(); strings.Contains(log, "address already in use") {
				return log, false
			}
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
