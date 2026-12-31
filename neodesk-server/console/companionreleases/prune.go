package companionreleases

import (
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const (
	// DefaultKeepReleases is how many of the newest releases stay in a cache
	// when nobody chose a number (SetKeepReleases).
	DefaultKeepReleases = 3
	// MaxKeepReleases is the highest number to choose; KeepAll keeps every
	// release.
	MaxKeepReleases = 1000
	KeepAll         = 0
	// KeepImportedFor is how long an older release stays after its import:
	// somebody imported it by hand to put a group on it.
	KeepImportedFor = 7 * 24 * time.Hour
)

// Prune removes the releases that are not needed any more and returns their
// tags. The newest keep stay (KeepAll: all of them), the newest one Companions can update to
// (LatestSigned), the ones imported in the last KeepImportedFor, and those
// pinned names, which is asked right before each one goes; an error of it ends
// the pruning. Folders whose name is no release tag stay, and so does a
// release that can't be moved, as on Windows while somebody downloads a file
// of it: the next run takes it. Elsewhere such a download goes on to its end.
func (s *Service) Prune(keep int, pinned func(tag string) (bool, error)) ([]string, error) {
	if keep <= KeepAll {
		return nil, nil
	}
	var removed []string
	kept := 0
	offered, _ := s.LatestSigned()
	for _, release := range s.ListCached() {
		if !isReleaseTag(release.Tag) {
			continue
		}
		if kept < keep {
			kept++
			continue
		}
		dir := filepath.Join(s.root, release.Tag)
		if release.Tag == offered.Tag || s.opts.Now().Sub(importedAt(release, dir)) < KeepImportedFor {
			continue
		}
		needed, err := pinned(release.Tag)
		if err != nil {
			return removed, err
		}
		if needed {
			continue
		}
		// Under a staging folder's name it is no release from one moment to
		// the next, and what a stopped server leaves of it goes with the next
		// import (removeStaleStaging)
		going := dir + ".tmp-" + strconv.Itoa(s.opts.PID) + "-" + strconv.FormatInt(s.opts.Now().UnixMilli(), 10)
		if err := os.Rename(dir, going); err != nil {
			continue
		}
		removed = append(removed, release.Tag)
		_ = os.RemoveAll(going)
	}
	return removed, nil
}

// importedAt is when a release was imported, by its manifest or else by its
// folder's time.
func importedAt(release Release, dir string) time.Time {
	if text, ok := release.ImportedAt.(string); ok {
		if at, err := time.Parse(time.RFC3339, text); err == nil {
			return at
		}
	}
	return lastWrite(dir)
}

// KeepReleases is how many of the newest releases stay, KeepAll for all.
func (state AutoImportState) KeepReleases() int {
	if state.Keep == nil || *state.Keep < 0 {
		return DefaultKeepReleases
	}
	return *state.Keep
}

// SetKeepReleases chooses how many of the newest releases stay.
func (s *Service) SetKeepReleases(keep int) (AutoImportState, error) {
	return s.updateState(func(state *AutoImportState) { state.Keep = &keep })
}
