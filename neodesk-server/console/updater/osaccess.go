package updater

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Root-owned configuration and system paths inspected/written by OSAccess.
const (
	OSWindowFile  = "/etc/systemd/system/apt-daily-upgrade.timer.d/zz-neodesk-window-set.conf"
	OSRestartFile = "/etc/neodesk-appliance/os-restart.conf"
	osUpgradeLog  = "/var/log/unattended-upgrades/unattended-upgrades.log"
	osRebootFlag  = "/run/reboot-required"
	osJournal     = "/var/log/journal"
)

var (
	reOSWindow  = regexp.MustCompile(`(?m)^OnCalendar=\*-\*-\* (\d{2}):00$`)
	reOSTimer   = regexp.MustCompile(`OnCalendar=\*-\*-\* (\d{2}):00:00`)
	reOSRestart = regexp.MustCompile(`(?m)^restart=(true|false)$`)
	reOSHours   = regexp.MustCompile(`(?m)^hours=(\d)$`)
	reOSInst    = regexp.MustCompile(`^Inst (\S+) (?:\[[^\]]*\] )?\((\S+) ([^\[)]*)`)
)

// OSAccess applies OS update window settings and reads Debian package/reboot state.
type OSAccess struct {
	Run  func(ctx context.Context, name string, args ...string) (string, error)
	Root string
	Now  func() time.Time
	Loc  *time.Location
	Wait func(time.Duration)
}

func (a OSAccess) now() time.Time {
	if a.Now != nil {
		return a.Now().UTC()
	}
	return time.Now().UTC()
}

// Apply writes the systemd timer drop-in and restart config, and reloads systemd.
func (a OSAccess) Apply(ctx context.Context, s OSSettings) error {
	if err := s.Check(); err != nil {
		return err
	}
	window := fmt.Sprintf(`# Written by the NeoDesk appliance from the console settings.
[Timer]
OnCalendar=
OnCalendar=*-*-* %02d:00
`, s.WindowStart)
	restart := fmt.Sprintf(`# Written by the NeoDesk appliance from the console settings.
restart=%t
hours=%d
`, s.Restart, s.WindowHours)
	if err := writeRootFile(a.Root+OSWindowFile, window, 0o644); err != nil {
		return fmt.Errorf("write update window: %w", err)
	}
	if err := writeRootFile(a.Root+OSRestartFile, restart, 0o644); err != nil {
		return fmt.Errorf("write restart setting: %w", err)
	}
	if _, err := a.Run(ctx, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	if _, err := a.Run(ctx, "systemctl", "restart", "apt-daily-upgrade.timer"); err != nil {
		return fmt.Errorf("restart apt-daily-upgrade.timer: %w", err)
	}
	return nil
}

// Settings returns the effective OS update settings.
func (a OSAccess) Settings(ctx context.Context) OSSettings {
	s := a.fileSettings()
	if out, err := a.Run(ctx, "systemctl", "show", "-p", "TimersCalendar", "--value", "apt-daily-upgrade.timer"); err == nil {
		if m := reOSTimer.FindAllStringSubmatch(out, -1); len(m) == 1 {
			if h, err := strconv.Atoi(m[0][1]); err == nil && h >= 0 && h <= 23 {
				s.WindowStart = h
			}
		}
	}
	return s
}

func (a OSAccess) fileSettings() OSSettings {
	s := DefaultOSSettings
	if b, err := os.ReadFile(a.Root + OSWindowFile); err == nil {
		if m := reOSWindow.FindSubmatch(b); m != nil {
			if h, err := strconv.Atoi(string(m[1])); err == nil && h >= 0 && h <= 23 {
				s.WindowStart = h
			}
		}
	}
	if b, err := os.ReadFile(a.Root + OSRestartFile); err == nil {
		if m := reOSRestart.FindSubmatch(b); m != nil {
			s.Restart = string(m[1]) == "true"
		}
		if m := reOSHours.FindSubmatch(b); m != nil {
			if h, err := strconv.Atoi(string(m[1])); err == nil && h >= 1 && h <= MaxOSWindowHours {
				s.WindowHours = h
			}
		}
	}
	return s
}

// Status reads pending Debian updates, reboot state, clock sync, and journal size.
func (a OSAccess) Status(ctx context.Context, prev *OSStatus) OSStatus {
	now := a.now()
	st := OSStatus{At: now, Settings: a.Settings(ctx), Waiting: []OSPackage{}, RestartPackages: []string{}}
	var errs []error

	since := map[string]time.Time{}
	if prev != nil {
		for _, p := range prev.Waiting {
			since[p.Name+" "+p.Version] = p.Since
		}
	}
	out, err := a.Run(ctx, "apt-get", "-s", "-q", "-o", "Debug::NoLocking=1", "dist-upgrade")
	if err != nil {
		errs = append(errs, fmt.Errorf("pending updates: %w", err))
	}
	for _, line := range strings.Split(out, "\n") {
		m := reOSInst.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		p := OSPackage{Name: m[1], Version: m[2], Security: strings.Contains(m[3], "-security"), Since: now}
		if t, ok := since[p.Name+" "+p.Version]; ok && !t.IsZero() {
			p.Since = t
		}
		st.Waiting = append(st.Waiting, p)
	}
	sort.Slice(st.Waiting, func(i, j int) bool {
		x, y := st.Waiting[i], st.Waiting[j]
		if x.Security != y.Security {
			return x.Security
		}
		if !x.Since.Equal(y.Since) {
			return x.Since.Before(y.Since)
		}
		return x.Name < y.Name
	})
	st.Updates = len(st.Waiting)
	for _, p := range st.Waiting {
		if p.Security {
			st.SecurityUpdates++
			if t := p.Since; st.SecuritySince == nil || t.Before(*st.SecuritySince) {
				st.SecuritySince = &t
			}
		}
	}
	if len(st.Waiting) > MaxOSWaiting {
		st.Waiting = st.Waiting[:MaxOSWaiting]
	}

	if info, err := os.Stat(a.Root + osUpgradeLog); err == nil {
		t := info.ModTime().UTC()
		st.LastRun = &t
	}
	if info, err := os.Stat(a.Root + osRebootFlag); err == nil {
		st.RestartNeeded = true
		t := info.ModTime().UTC()
		st.RestartSince = &t
		if f, err := os.Open(a.Root + osRebootFlag + ".pkgs"); err == nil {
			seen := map[string]bool{}
			sc := bufio.NewScanner(f)
			for sc.Scan() {
				if p := strings.TrimSpace(sc.Text()); p != "" && !seen[p] {
					seen[p] = true
					st.RestartPackages = append(st.RestartPackages, p)
				}
			}
			f.Close()
		}
	}
	synced, err := a.Run(ctx, "timedatectl", "show", "-p", "NTPSynchronized", "--value")
	if err != nil {
		errs = append(errs, fmt.Errorf("clock status: %w", err))
	}
	st.ClockSynced = strings.TrimSpace(synced) == "yes"
	_ = filepath.WalkDir(a.Root+osJournal, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				st.JournalBytes += info.Size()
			}
		}
		return nil
	})
	if err := errors.Join(errs...); err != nil {
		st.Error = err.Error()
	}
	return st
}
