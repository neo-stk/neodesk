package updater

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/internal/files"
)

const (
	osStatusFile         = "os-status.json"
	osRequestFile        = "os-request.json"
	osRestartRequestFile = "os-restart-request.json"
	osRestartKeptFile    = "os-restart-kept.json"
	// MaxOSWaiting caps the pending package list stored in os-status.json.
	MaxOSWaiting = 300
	// MaxOSWindowHours is the longest nightly update window allowed.
	MaxOSWindowHours = 8
)

// OSSettings configures the appliance's nightly Debian security update window.
type OSSettings struct {
	WindowStart int  `json:"window_start_hours"`
	WindowHours int  `json:"window_hours"`
	Restart     bool `json:"restart"`
}

// DefaultOSSettings starts at 03:00 for 3 hours with auto-restart enabled.
var DefaultOSSettings = OSSettings{WindowStart: 3, WindowHours: 3, Restart: true}

// ErrOSSettings is returned when window_start_hours or window_hours is out of range.
var ErrOSSettings = errors.New("window_start_hours must be 0 to 23 and window_hours must be 1 to 8")

// Check validates OSSettings.
func (s OSSettings) Check() error {
	if s.WindowStart < 0 || s.WindowStart > 23 || s.WindowHours < 1 || s.WindowHours > MaxOSWindowHours {
		return ErrOSSettings
	}
	return nil
}

// InWindow reports whether t (in the VM's local timezone) falls within the window.
func (s OSSettings) InWindow(t time.Time) bool {
	return (t.Hour()-s.WindowStart+24)%24 < s.WindowHours
}

// OSRequest is written by the console to os-request.json.
type OSRequest struct {
	OSSettings
	By string    `json:"by,omitempty"`
	At time.Time `json:"at"`
}

// OSRestartRequest is written by the console to os-restart-request.json when
// an admin clicks "Restart now".
type OSRestartRequest struct {
	By string    `json:"by,omitempty"`
	At time.Time `json:"at"`
}

// OSPackage describes one pending Debian package update.
type OSPackage struct {
	Name     string    `json:"name"`
	Version  string    `json:"version"`
	Security bool      `json:"security"`
	Since    time.Time `json:"since"`
}

// OSStatus is written by the root timer and read by the web console.
type OSStatus struct {
	At              time.Time      `json:"at"`
	Settings        OSSettings     `json:"settings"`
	Updates         int            `json:"updates"`
	SecurityUpdates int            `json:"security_updates"`
	SecuritySince   *time.Time     `json:"security_since"`
	Waiting         []OSPackage    `json:"waiting"`
	LastRun         *time.Time     `json:"last_run"`
	RestartNeeded   bool           `json:"restart_needed"`
	RestartPackages []string       `json:"restart_packages"`
	RestartSince    *time.Time     `json:"restart_since"`
	RestartHold     *OSRestartHold `json:"restart_hold"`
	LastRestart     *OSRestart     `json:"last_restart"`
	ClockSynced     bool           `json:"clock_synced"`
	JournalBytes    int64          `json:"journal_bytes"`
	Error           string         `json:"error,omitempty"`
}

// WriteOSRequest writes os-request.json for the root unit.
func WriteOSRequest(dataDir string, r OSRequest) error {
	if err := r.Check(); err != nil {
		return err
	}
	if r.At.IsZero() {
		r.At = time.Now().UTC()
	}
	return writeJSONAtomic(filepath.Join(ApplianceDir(dataDir), osRequestFile), r, 0o640)
}

// OSRequestWaits reports whether an OS settings request is waiting.
func OSRequestWaits(dataDir string) bool {
	_, err := os.Lstat(filepath.Join(ApplianceDir(dataDir), osRequestFile))
	return err == nil
}

// TakeOSRequest atomically reads and unlinks os-request.json and validates it.
func TakeOSRequest(dataDir string) (OSRequest, error) {
	var r OSRequest
	if err := takeRegularJSON(ApplianceDir(dataDir), osRequestFile, maxControlJSONBytes, &r); err != nil {
		return r, err
	}
	return r, r.Check()
}

// WriteOSRestartRequest writes os-restart-request.json for immediate reboot.
func WriteOSRestartRequest(dataDir string, r OSRestartRequest) error {
	if r.At.IsZero() {
		r.At = time.Now().UTC()
	}
	return writeJSONAtomic(filepath.Join(ApplianceDir(dataDir), osRestartRequestFile), r, 0o640)
}

// OSRestartRequestWaits reports whether an immediate reboot request is
// waiting, for the root unit or for an update to end.
func OSRestartRequestWaits(dataDir string) bool {
	dir := ApplianceDir(dataDir)
	return files.Exists(filepath.Join(dir, osRestartRequestFile)) || files.Exists(filepath.Join(dir, osRestartKeptFile))
}

// TakeOSRestartRequest atomically reads and unlinks os-restart-request.json.
func TakeOSRestartRequest(dataDir string) (OSRestartRequest, error) {
	var r OSRestartRequest
	err := takeRegularJSON(ApplianceDir(dataDir), osRestartRequestFile, maxControlJSONBytes, &r)
	return r, err
}

// WriteOSStatus writes the console's readable copy of os-status.json.
func WriteOSStatus(dataDir string, s OSStatus) error {
	return writeJSONAtomic(filepath.Join(ApplianceDir(dataDir), osStatusFile), s, 0o644)
}

// WriteOSStatusIn writes root's authoritative copy of os-status.json.
func WriteOSStatusIn(dir string, s OSStatus) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return writeJSONAtomic(filepath.Join(dir, osStatusFile), s, 0o600)
}

// ReadOSStatus reads the console's copy of os-status.json.
func ReadOSStatus(dataDir string) *OSStatus {
	return ReadOSStatusIn(ApplianceDir(dataDir))
}

// ReadOSStatusIn reads os-status.json from dir, returning nil if missing.
func ReadOSStatusIn(dir string) *OSStatus {
	var s OSStatus
	if err := readRegularJSON(dir, osStatusFile, 256<<10, &s); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return &OSStatus{Error: fmt.Sprintf("read os-status: %v", err)}
	}
	return &s
}

// Record reads the system update status and saves it both to root's ownDir
// and to the console's dataDir copy.
func (a OSAccess) Record(ctx context.Context, ownDir, dataDir string) (OSStatus, error) {
	st := a.Status(ctx, ReadOSStatusIn(ownDir))
	if st.RestartNeeded {
		st.RestartHold = readOSRestartHold(ownDir)
	}
	st.LastRestart = readOSRestartLast(ownDir)
	if err := WriteOSStatusIn(ownDir, st); err != nil {
		return st, fmt.Errorf("write root os status: %w", err)
	}
	if err := WriteOSStatus(dataDir, st); err != nil {
		return st, fmt.Errorf("write console os status: %w", err)
	}
	return st, nil
}
