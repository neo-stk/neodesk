package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/internal/pgpool"
	_ "github.com/neodeskapp/neodesk/neodesk-server/internal/pgpool/pgpooltest" // one connection on request
)

// smallPool is a fresh PostgreSQL whose pool has two connections, fewer
// than the callers of manyAtOnce.
func smallPool(t *testing.T) *PostgresDB {
	t.Helper()
	return openTestPostgres(t, pgTestDSN(t, pgFreshDatabase(t), map[string]string{"pool_max_conns": "2"}))
}

// manyAtOnce calls call from eight goroutines, many times each, and fails
// the test when they are not through after 20 seconds.
func manyAtOnce(t *testing.T, call func() error) {
	t.Helper()
	const callers, times = 8, 20
	done := make(chan error, callers)
	for range callers {
		go func() {
			for range times {
				if err := call(); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}()
	}
	deadline := time.After(20 * time.Second)
	for range callers {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-deadline:
			t.Fatal("the callers wait for each other's connections")
		}
	}
}

// TestDeviceGroupsAreReadByManyAtOnce: more callers than the pool has
// connections, as when many devices report at once, all get the device
// groups by name, each with its accounts and user groups by name (#1413).
func TestDeviceGroupsAreReadByManyAtOnce(t *testing.T) {
	database := smallPool(t)
	for _, name := range []string{"zoe", "amy"} {
		if err := database.CreateUser(&User{Username: name, PasswordHash: "x", Role: "viewer"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, g := range []*UserGroup{{GUID: "guid-1", Name: "Sales"}, {GUID: "guid-2", Name: "Finance"}} {
		if err := database.CreateUserGroup(g); err != nil {
			t.Fatal(err)
		}
	}
	for name, acl := range map[string]*DeviceGroupACL{
		"Paris":  {AllowedUsers: []string{"zoe", "amy"}, AllowedUserGroups: []string{"guid-1", "guid-2"}},
		"Berlin": {AllowedUsers: []string{"zoe"}},
		"Madrid": {AllowedUserGroups: []string{"guid-1"}},
		"London": nil,
	} {
		group := &DeviceGroup{Name: name, SourceType: "manual"}
		if err := database.CreateDeviceGroup(group); err != nil {
			t.Fatal(err)
		}
		if err := database.SetDeviceGroupACL(group.GUID, acl); err != nil {
			t.Fatal(err)
		}
	}
	const want = "Berlin [zoe] [], London [] [], Madrid [] [guid-1], Paris [amy zoe] [guid-2 guid-1]"
	manyAtOnce(t, func() error {
		groups, err := database.ListPanelDeviceGroups()
		if err != nil {
			return err
		}
		var got []string
		for _, g := range groups {
			got = append(got, fmt.Sprint(g.Name, " ", g.AllowedUsers, " ", g.AllowedGroupGUIDs))
		}
		if text := strings.Join(got, ", "); text != want {
			return fmt.Errorf("device groups %s, want %s", text, want)
		}
		return nil
	})
}

// TestDevicesWithoutAGUIDAreListedByManyAtOnce: the list gives a device
// without a GUID one, for more callers at once than the pool has
// connections.
func TestDevicesWithoutAGUIDAreListedByManyAtOnce(t *testing.T) {
	database := smallPool(t)
	for i := range 20 {
		if err := database.UpsertPeer(&Peer{ID: fmt.Sprintf("70000%04d", i), Status: "OFFLINE"}); err != nil {
			t.Fatal(err)
		}
	}
	manyAtOnce(t, func() error {
		if _, err := database.pool.Exec(context.Background(), `UPDATE peers SET guid = '' WHERE id = '700000007'`); err != nil {
			return err
		}
		refs, total, err := database.ListProDeviceRefs("", 50, 0)
		if err != nil {
			return err
		}
		if len(refs) != 20 || total != 20 {
			return fmt.Errorf("%d devices of %d, want 20", len(refs), total)
		}
		for i, ref := range refs {
			if ref.ID != fmt.Sprintf("70000%04d", i) || ref.GUID == "" {
				return fmt.Errorf("device %d is %+v", i, ref)
			}
		}
		return nil
	})
}

// TestAWaitForAConnectionEnds: a query that finds every connection in use
// fails at the limit, on the server's side and on the console's, which
// share the pool, and leaves a line in the log. Later ones work again.
func TestAWaitForAConnectionEnds(t *testing.T) {
	limit, late := pgpool.WaitLimit, pgpool.Late
	t.Cleanup(func() { pgpool.WaitLimit, pgpool.Late = limit, late })
	pgpool.WaitLimit = time.Second
	var lines []string
	pgpool.Late = func(line, _ string) { lines = append(lines, line) }

	database := smallPool(t)
	console := store.OpenPostgres(database.Pool())
	t.Cleanup(func() { _ = console.Close() })
	ctx := context.Background()
	var held []*pgxpool.Conn
	for range 2 {
		conn, err := database.Pool().Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, conn)
	}
	queries := map[string]func() error{
		"server": func() error { _, err := database.GetUser("amy"); return err },
		"console": func() error {
			var n int
			return console.QueryRow(ctx, `SELECT 1`).Scan(&n)
		},
	}
	for name, query := range queries {
		lines = nil
		start := time.Now()
		if err := query(); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 10*time.Second {
			t.Errorf("%s: %v after %s, want an error at the limit", name, err, time.Since(start))
		}
		if len(lines) != 1 || !strings.Contains(lines[0], "2 of 2 are in use") || !strings.Contains(lines[0], "pool_test.go") && !strings.Contains(lines[0], "GetUser") {
			t.Errorf("%s: logged %q", name, lines)
		}
	}
	// A caller's own shorter limit is not the server's trouble
	lines = nil
	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, err := console.Exec(short, `SELECT 1`); err == nil || len(lines) != 0 {
		t.Errorf("a caller with a limit of its own: %v, logged %q", err, lines)
	}
	for _, conn := range held {
		conn.Release()
	}
	for name, query := range queries {
		if err := query(); err != nil {
			t.Errorf("%s, with free connections: %v", name, err)
		}
	}
}
