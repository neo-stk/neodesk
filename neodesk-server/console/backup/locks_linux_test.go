package backup

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// What the Backups page reads leaves the server's locks on its SQLite file
// alone. Without them another program that reads the database and closes it
// removes the -wal and -shm files, the server goes on writing to the removed
// ones, and what it wrote is gone when it ends without a clean stop. The
// server and the other program are processes of their own here: the locks are
// a process's. The other program is Python, whose SQLite is the system's:
// newer versions, as the one in this binary, leave the files alone.
func TestTheBackupsPageKeepsTheDatabaseLocks(t *testing.T) {
	if os.Getenv("DATABASE_LOCKS_SERVER") != "" {
		in := newInstall(t, "sqlite")
		mustExec(t, in.db, `INSERT INTO users (id, username, password_hash, role) VALUES (70, 'before', 'x', 'viewer')`)
		if !in.service(t, "x").FullBackupStats(context.Background()).Components.GoDB {
			t.Fatal("the page doesn't count the database")
		}
		if !storetest.FileLocked(t, in.dbPath) {
			fmt.Println("the page dropped the locks")
		}
		fmt.Println("database", in.dbPath)
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		mustExec(t, in.db, `INSERT INTO users (id, username, password_hash, role) VALUES (71, 'after', 'x', 'viewer')`)
		fmt.Println("written")
		select {} // until the test ends it
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	t.Cleanup(cancel)
	server := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestTheBackupsPageKeepsTheDatabaseLocks$", "-test.v")
	server.Env = append(os.Environ(), "TMPDIR="+t.TempDir(), "DATABASE_LOCKS_SERVER=1")
	in, err := server.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := server.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Process.Kill(); _ = server.Wait() })
	lines := bufio.NewScanner(out)
	hear := func(word string) string {
		t.Helper()
		var said []string
		for lines.Scan() {
			if rest, ok := strings.CutPrefix(lines.Text(), word); ok {
				return strings.TrimSpace(rest)
			}
			if lines.Text() == "the page dropped the locks" {
				t.Error("the Backups page dropped the server's locks on its database")
			}
			said = append(said, lines.Text())
		}
		t.Fatalf("the server ended before %q: %s", word, strings.Join(said, "\n"))
		return ""
	}
	path := hear("database")

	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("no Python to read the database with")
	}
	if text, err := exec.CommandContext(ctx, python, "-I", "-c", `import sqlite3, sys
db = sqlite3.connect(sys.argv[1])
db.execute("SELECT count(*) FROM users").fetchone()
db.close()`, path).CombinedOutput(); err != nil {
		t.Fatalf("the other program: %v\n%s", err, text)
	}
	for _, side := range []string{"-wal", "-shm"} {
		if _, err := os.Stat(path + side); err != nil {
			t.Errorf("the other program removed the %s file of the open database: %v", side, err)
		}
	}
	if _, err := io.WriteString(in, "\n"); err != nil {
		t.Fatal(err)
	}
	hear("written")
	if err := server.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = server.Wait()
	db, err := store.OpenSQLite(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got := names(t, db, `SELECT username FROM users WHERE id IN (70, 71) ORDER BY id`); !slices.Equal(got, []string{"before", "after"}) {
		t.Errorf("after the server was ended the database has %v, want both accounts", got)
	}
}
