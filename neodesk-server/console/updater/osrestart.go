package updater

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/serverzone"
)

const (
	osRestartHoldFile = "os-restart-hold.json"
	osRestartLastFile = "os-restart-last.json"
	osUpdateUnit      = "neodesk-appliance-update.service"
)

// Reasons a scheduled OS update restart was deferred.
const (
	RestartHeldByUpdates      = "updates_running"
	RestartHeldByServerUpdate = "server_update"
)

// OSRestartHold records why a scheduled restart was held during the window.
type OSRestartHold struct {
	At     time.Time `json:"at"`
	Reason string    `json:"reason"`
	Since  time.Time `json:"since"`
}

// OSRestart records the last VM reboot initiated for OS updates.
type OSRestart struct {
	At          time.Time  `json:"at"`
	Packages    []string   `json:"packages"`
	NeededSince *time.Time `json:"needed_since"`
	HeldSince   *time.Time `json:"held_since"`
}

// RestartOutcome is a plain English summary for the systemd journal.
type RestartOutcome string

// RestartIfDue reboots the VM when /run/reboot-required exists, auto-restart
// is enabled, the current local time is inside the configured update window,
// and neither apt nor a NeoDesk appliance update is currently running.
func (a OSAccess) RestartIfDue(ctx context.Context, ownDir, dataDir string) (RestartOutcome, error) {
	s := a.Settings(ctx)
	flag, err := os.Stat(a.Root + osRebootFlag)
	if err != nil || !s.Restart {
		_ = os.Remove(filepath.Join(ownDir, osRestartHoldFile))
		if err != nil {
			return "no restart is needed", nil
		}
		return "a restart is needed, but automatic restart is turned off", nil
	}
	loc := a.Loc
	if loc == nil {
		loc = serverzone.Location()
	}
	if !s.InWindow(a.now().In(loc)) {
		return "a restart is needed and waits for the update window", nil
	}
	prev := readOSRestartHold(ownDir)
	if h, why := a.restartHeld(ctx, dataDir); h != nil {
		h.At = a.now()
		h.Since = h.At
		if prev != nil && !prev.Since.IsZero() {
			h.Since = prev.Since
		}
		if err := os.MkdirAll(ownDir, 0o700); err != nil {
			return why, err
		}
		return why, writeJSONAtomic(filepath.Join(ownDir, osRestartHoldFile), h, 0o600)
	}
	return a.doReboot(ctx, ownDir, flag, prev)
}

// RestartNow triggers an immediate reboot requested from the web console, as
// long as no apt upgrade or NeoDesk appliance update is currently running.
func (a OSAccess) RestartNow(ctx context.Context, ownDir, dataDir string) (RestartOutcome, error) {
	if h, why := a.restartHeld(ctx, dataDir); h != nil {
		return why, nil
	}
	flag, _ := os.Stat(a.Root + osRebootFlag)
	return a.doReboot(ctx, ownDir, flag, readOSRestartHold(ownDir))
}

func (a OSAccess) doReboot(ctx context.Context, ownDir string, flag os.FileInfo, prev *OSRestartHold) (RestartOutcome, error) {
	last := OSRestart{At: a.now(), Packages: a.restartPackages()}
	if flag != nil {
		needed := flag.ModTime().UTC()
		last.NeededSince = &needed
	}
	if prev != nil && !prev.Since.IsZero() {
		since := prev.Since
		last.HeldSince = &since
	}
	if err := os.MkdirAll(ownDir, 0o700); err != nil {
		return "failed to record restart", err
	}
	if err := writeJSONAtomic(filepath.Join(ownDir, osRestartLastFile), last, 0o600); err != nil {
		return "failed to record restart", err
	}
	_ = os.Remove(filepath.Join(ownDir, osRestartHoldFile))
	if _, err := a.Run(ctx, "systemctl", "reboot"); err != nil {
		return "restart failed", err
	}
	return "restarting VM for system updates", nil
}

func (a OSAccess) restartHeld(ctx context.Context, dataDir string) (*OSRestartHold, RestartOutcome) {
	out, _ := a.Run(ctx, "systemctl", "is-active", "apt-daily-upgrade.service", "apt-daily.service")
	for _, state := range strings.Fields(out) {
		if unitBusy(state) {
			return &OSRestartHold{Reason: RestartHeldByUpdates}, "restart waits: system updates are running"
		}
	}
	out, _ = a.Run(ctx, "systemctl", "is-active", osUpdateUnit)
	fresh := func(path string) bool {
		info, err := os.Lstat(path)
		return err == nil && a.now().Sub(info.ModTime()) < ApplianceRunLimit
	}
	if unitBusy(strings.TrimSpace(out)) ||
		fresh(filepath.Join(ApplianceDir(dataDir), applianceRequestFile)) ||
		fresh(filepath.Join(ApplianceDir(dataDir), applianceProgressFile)) {
		return &OSRestartHold{Reason: RestartHeldByServerUpdate}, "restart waits: NeoDesk update is running"
	}
	return nil, ""
}

func unitBusy(state string) bool {
	return state == "active" || state == "activating" || state == "reloading"
}

func (a OSAccess) restartPackages() []string {
	b, _ := os.ReadFile(a.Root + osRebootFlag + ".pkgs")
	seen := map[string]bool{}
	pkgs := []string{}
	for _, p := range strings.Fields(string(b)) {
		if !seen[p] {
			seen[p] = true
			pkgs = append(pkgs, p)
		}
	}
	return pkgs
}

func readOSRestartHold(ownDir string) *OSRestartHold {
	var h OSRestartHold
	if err := readRegularJSON(ownDir, osRestartHoldFile, maxControlJSONBytes, &h); err != nil {
		return nil
	}
	return &h
}

func readOSRestartLast(ownDir string) *OSRestart {
	var r OSRestart
	if err := readRegularJSON(ownDir, osRestartLastFile, maxControlJSONBytes, &r); err != nil {
		return nil
	}
	return &r
}
