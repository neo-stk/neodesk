package updater

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A restart asked for during an update waits for its end, also with
// automatic restart off, and happens once.
func TestRestartNowWaitsForAnUpdate(t *testing.T) {
	root, own, data := t.TempDir(), t.TempDir(), t.TempDir()
	now := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	busy, reboots := true, 0
	access := OSAccess{Root: root, Now: func() time.Time { return now }, Run: func(_ context.Context, _ string, args ...string) (string, error) {
		switch {
		case args[0] == "reboot":
			reboots++
		case busy && args[1] == "apt-daily-upgrade.service":
			return "activating\ninactive\n", nil
		}
		return "inactive\n", nil
	}}
	uptime := func(seconds string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, "proc"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "proc", "uptime"), []byte(seconds+" 1.00\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	due := func(want int, waits bool) {
		t.Helper()
		if did, err := access.RestartIfDue(context.Background(), own, data); err != nil || reboots != want || OSRestartRequestWaits(data) != waits {
			t.Fatalf("%s, %v: %d restarts, waits %t", did, err, reboots, OSRestartRequestWaits(data))
		}
	}
	ask := func() {
		t.Helper()
		if did, err := access.RestartNow(context.Background(), own, data); err != nil || !OSRestartRequestWaits(data) {
			t.Fatalf("%s, %v: the request is gone", did, err)
		}
	}
	uptime("86400.00")
	ask()
	due(0, true)
	busy = false
	due(1, false)
	due(1, false)

	// The VM was started again meanwhile: nothing is left to do
	busy = true
	ask()
	busy = false
	now = now.Add(time.Minute)
	uptime("30.00")
	due(1, false)
}
