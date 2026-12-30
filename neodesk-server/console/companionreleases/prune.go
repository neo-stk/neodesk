package companionreleases

import (
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const (
	// KeepReleases is how many of the newest releases stay in a cache.
	KeepReleases = 3
	// KeepImportedFor is how long an older release stays after its import:
	// somebody imported it by hand to put a group on it.
	KeepImportedFor = 7 * 24 * time.Hour
)

// Prune removes the releases that are not needed any more and returns their
// tags. The newest KeepReleases stay, the newest one Companions can update to
// (LatestSigned), the ones imported in the last KeepImportedFor, and those
// pinned names, which is asked right before each one goes; an error of it ends
// the pruning. Folders whose name is no release
// tag stay.
func (s *Service) Prune(pinned func(tag string) (bool, error)) ([]string, error) {
	var removed []string
	kept := 0
	offered, _ := s.LatestSigned()
	for _, release := range s.ListCached() {
		if !isReleaseTag(release.Tag) {
			continue
		}
		if kept < KeepReleases {
			kept++
			continue
		}
		dir := filepath.Join(s.root, release.Tag)
		if release.Tag == offered.Tag || s.opts.Now().Sub(importedAt(release, dir)) < KeepImportedFor {
			continue
		}
		keep, err := pinned(release.Tag)
		if err != nil {
			return removed, err
		}
		if keep {
			continue
		}
		// Under a staging folder's name it is no release from one moment to
		// the next, and what a stopped server leaves of it goes with the next
		// import (removeStaleStaging)
		going := dir + ".tmp-" + strconv.Itoa(s.opts.PID) + "-" + strconv.FormatInt(s.opts.Now().UnixMilli(), 10)
		if err := os.Rename(dir, going); err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return removed, err
		}
		removed = append(removed, release.Tag)
		if err := os.RemoveAll(going); err != nil {
			return removed, err
		}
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
