package companionreleases

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// The automatic import: the console imports the newest Companion release
// by itself every AutoImportInterval, and sooner after a failed look
// (NextLook), unless an admin paused it. Its state
// is a JSON file next to the release folder, not in it: the folder's
// existence says whether a release was ever imported (CacheExists).
const (
	autoImportFile = "neodesk-companion-auto-import.json"
	// AutoImportInterval is how often the import looks for a new release,
	// as often as the client release cache asks GitHub.
	AutoImportInterval = 6 * time.Hour
	// AutoImportFirst is how long after the start the first look waits.
	AutoImportFirst = time.Minute
	// AutoImportRetry is how long it waits instead when the import before
	// the start ended in the middle. An import that ends the server (out of
	// memory, say) would end it again a minute after every start.
	AutoImportRetry = time.Hour
)

// failedLookWaits are the waits after the first failed looks in a row: a
// connection cut in the middle of a download is mostly there again soon.
var failedLookWaits = []time.Duration{5 * time.Minute, 15 * time.Minute, time.Hour}

// NextLook is how long the next look waits after failed looks in a row (0
// after one that worked). After the last of failedLookWaits it is the usual
// AutoImportInterval again, until a look works.
func NextLook(failed int) time.Duration {
	if failed < 1 || failed > len(failedLookWaits) {
		return AutoImportInterval
	}
	return failedLookWaits[failed-1]
}

// AutoImportState is what the automatic import did last.
type AutoImportState struct {
	// Paused stops the automatic import; importing by hand still works.
	Paused bool `json:"paused"`
	// PausedBy and PausedAt name who paused it and when.
	PausedBy string `json:"paused_by,omitempty"`
	PausedAt string `json:"paused_at,omitempty"`
	// LastCheck is when the import last asked GitHub, LastResult what came
	// of it: "imported", "up_to_date" or "failed".
	LastCheck  string `json:"last_check,omitempty"`
	LastResult string `json:"last_result,omitempty"`
	// LastImport and LastImportAt are the release the import last took.
	LastImport   string `json:"last_import,omitempty"`
	LastImportAt string `json:"last_import_at,omitempty"`
	// LastError is the error of the last failed look, cleared by the next
	// one that works.
	LastError string `json:"last_error,omitempty"`
	// Keep is how many of the newest releases stay (KeepReleases), nil while
	// nobody chose.
	Keep *int `json:"keep_releases,omitempty"`
}

// The results of a look.
const (
	ResultImported = "imported"
	ResultUpToDate = "up_to_date"
	ResultFailed   = "failed"
)

var stateMu sync.Mutex

func (s *Service) statePath() string {
	name := s.stateFile
	if name == "" {
		name = autoImportFile
	}
	return filepath.Join(filepath.Dir(s.root), name)
}

// AutoImport reads the automatic import's state; a missing or unreadable
// file is the default state (running, never looked).
func (s *Service) AutoImport() AutoImportState {
	stateMu.Lock()
	defer stateMu.Unlock()
	return s.readState()
}

func (s *Service) readState() AutoImportState {
	var state AutoImportState
	if raw, err := os.ReadFile(s.statePath()); err == nil {
		_ = json.Unmarshal(raw, &state)
	}
	return state
}

func (s *Service) updateState(change func(*AutoImportState)) (AutoImportState, error) {
	stateMu.Lock()
	defer stateMu.Unlock()
	state := s.readState()
	change(&state)
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return state, err
	}
	if err := os.MkdirAll(filepath.Dir(s.statePath()), 0o750); err != nil {
		return state, err
	}
	tmp := s.statePath() + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o640); err != nil {
		return state, err
	}
	return state, os.Rename(tmp, s.statePath())
}

func (s *Service) stamp() string { return s.opts.Now().UTC().Format("2006-01-02T15:04:05.000Z") }

// SetPaused pauses or resumes the automatic import; by names who did it.
func (s *Service) SetPaused(paused bool, by string) (AutoImportState, error) {
	return s.updateState(func(state *AutoImportState) {
		state.Paused = paused
		if paused {
			state.PausedBy, state.PausedAt = by, s.stamp()
		} else {
			state.PausedBy, state.PausedAt = "", ""
		}
	})
}

// ImportIfDue runs one look of the automatic import: nothing while it is
// paused, else ImportLatest. A release that is in the cache already, or
// not newer than the cache's newest, is up to date. It returns the release
// it imported, if any.
func (s *Service) ImportIfDue(ctx context.Context) (*Imported, AutoImportState, error) {
	if state := s.AutoImport(); state.Paused {
		return nil, state, nil
	}
	imported, err := s.ImportLatest(ctx)
	// An import by hand runs: it records its own result, and the next look
	// comes in AutoImportInterval
	if errors.Is(err, ErrImportRunning) {
		return nil, s.AutoImport(), nil
	}
	return s.recordLook(imported, err)
}

// RecordLook notes what an import by hand found, as a look of the
// automatic import does, so the page shows its result and the newest
// import whoever made it.
func (s *Service) RecordLook(imported Imported, err error) {
	_, _, _ = s.recordLook(imported, err)
}

func (s *Service) recordLook(imported Imported, err error) (*Imported, AutoImportState, error) {
	state, stateErr := s.updateState(func(state *AutoImportState) {
		state.LastCheck = s.stamp()
		switch {
		case err == nil:
			state.LastResult, state.LastError = ResultImported, ""
			state.LastImport, state.LastImportAt = imported.Tag, state.LastCheck
		case errors.Is(err, ErrAlreadyImported) || errors.Is(err, ErrNotNewer):
			state.LastResult, state.LastError = ResultUpToDate, ""
		default:
			state.LastResult, state.LastError = ResultFailed, err.Error()
		}
	})
	if err != nil {
		if errors.Is(err, ErrAlreadyImported) || errors.Is(err, ErrNotNewer) {
			return nil, state, stateErr
		}
		return nil, state, err
	}
	return &imported, state, stateErr
}
