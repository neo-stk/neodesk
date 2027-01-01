package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/logging"
)

// Checked is what reading an archive whose manifest lists no tables gave.
// The whole dump is read for it, once: Prune's caller keeps the results by
// file name.
type Checked struct {
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"`
	Created  string `json:"created"`
	Version  string `json:"version"`
	// Tables are the tables of the dump, null for a damaged archive.
	Tables []string `json:"tables"`
}

// folderArchive is a full backup in a folder.
type folderArchive struct {
	name     string
	mod      time.Time
	isFolder bool
	Checked
	// listed says the manifest lists the tables, missing that it lacks
	// some, unread that the file can't be read
	listed, missing, unread bool
	// lacks are the tables the manifest says it lacks
	lacks []string
}

// Prune deletes the full backups in dir that the retention doesn't keep,
// each with its .sha256, an incomplete one also with the recordings beside
// it, and returns their names. The newest keep complete ones stay (all of
// them for a keep of 0) and the newest incomplete one, which doesn't count
// for keep.
//
// An older archive says nothing about what it lacks. It is read and counts
// as complete when its dump holds the tables its server had: the accounts,
// the devices, the audit log, and every table of db that an archive of the
// same version or an older one in the folder holds. One that doesn't, or is
// damaged, never makes a complete one go. The oldest of these go while the
// folder holds more than keep, once it has a complete one.
//
// known keeps what was read, by file name: Prune adds to it and drops the
// archives that are gone. An archive that can't be read stays and doesn't
// count for keep either, which the log says. When the database can't be
// read, nothing is deleted. A file that can't be deleted stays and is not
// returned.
//
// The newest archive with the rows of each table of lost stays too.
func Prune(ctx context.Context, db *store.DB, dir string, keep int, known map[string]Checked, lost LostRows) ([]string, error) {
	complete, incomplete, err := listArchives(dir)
	if err != nil {
		return nil, err
	}
	var holders map[string][]string
	if len(lost) > 0 {
		all := slices.Concat(complete, incomplete)
		if err := readArchives(ctx, dir, all, known); err != nil {
			return nil, err
		}
		holders = lost.holders(all)
	}
	var goes []folderArchive
	if keep > 0 && len(complete) > keep {
		if err := readArchives(ctx, dir, complete, known); err != nil {
			return nil, err
		}
		live, err := tableNames(ctx, db)
		if err != nil {
			return nil, err
		}
		kept := 0
		var doubtful []folderArchive
		for _, a := range complete {
			switch {
			case a.unread:
			case a.listed && a.missing:
				incomplete = append(incomplete, a)
			case !a.listed && a.isShort(complete, live):
				doubtful = append(doubtful, a)
			case kept == keep:
				goes = append(goes, a)
			default:
				kept++
			}
		}
		if room := keep - kept; kept > 0 && len(doubtful) > room {
			goes = append(goes, doubtful[room:]...)
		}
		newestFirst(incomplete)
	}
	whole := len(goes)
	if len(incomplete) > 1 {
		goes = append(goes, incomplete[1:]...)
	}
	deleted := []string{}
	for i, a := range goes {
		path := filepath.Join(dir, a.name)
		if a.isFolder || holders[a.name] != nil || remove(path) != nil || remove(path+".sha256") != nil {
			continue
		}
		if i >= whole {
			_ = os.RemoveAll(RecordingsBeside(path))
		}
		delete(known, a.name)
		deleted = append(deleted, a.name)
	}
	return deleted, nil
}

// RecordingsBeside is the folder of the recordings that neodesk-server
// backup --recordings writes beside the archive at path.
func RecordingsBeside(path string) string {
	return strings.TrimSuffix(path, ".tar.gz") + "-recordings"
}

// remove deletes a file; one that is gone is fine.
func remove(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func newestFirst(list []folderArchive) {
	slices.SortStableFunc(list, func(a, b folderArchive) int { return b.mod.Compare(a.mod) })
}

var archiveName = regexp.MustCompile(`^neodesk-backup-[^\n\r\x{2028}\x{2029}]*\.tar\.gz$`)

// listArchives lists the full backups in dir, newest first: those whose
// name doesn't say incomplete, and those whose name does.
func listArchives(dir string) (complete, incomplete []folderArchive, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, err
	}
	for _, e := range entries {
		if !archiveName.MatchString(e.Name()) {
			continue
		}
		info, err := os.Stat(filepath.Join(dir, e.Name()))
		if err != nil {
			// gone meanwhile, or a link to nothing
			continue
		}
		a := folderArchive{name: e.Name(), mod: info.ModTime(), isFolder: info.IsDir(),
			Checked: Checked{Size: info.Size(), Modified: info.ModTime().UnixMilli()}}
		if strings.HasSuffix(a.name, incompleteSuffix) {
			incomplete = append(incomplete, a)
		} else {
			complete = append(complete, a)
		}
	}
	newestFirst(complete)
	newestFirst(incomplete)
	return complete, incomplete, nil
}

// readArchives fills in what each archive holds, from known when the file
// is the one that was read before.
func readArchives(ctx context.Context, dir string, list []folderArchive, known map[string]Checked) error {
	here := map[string]bool{}
	for i := range list {
		a := &list[i]
		here[a.name] = true
		if a.isFolder {
			continue
		}
		if was, ok := known[a.name]; ok && was.Size == a.Size && was.Modified == a.Modified {
			a.Checked = was
			continue
		}
		if err := a.read(ctx, filepath.Join(dir, a.name)); ctx.Err() != nil {
			return ctx.Err()
		} else if err != nil {
			a.unread = true
			logging.Logf("backup", "This backup stays and doesn't count for the number to keep, it can't be read: %s", err.Error())
			continue
		}
		if !a.listed && known != nil {
			known[a.name] = a.Checked
		}
	}
	for name := range known {
		if !here[name] {
			delete(known, name)
		}
	}
	return nil
}

// isShort says that an archive without a list lacks a table its server had,
// or is damaged.
func (a folderArchive) isShort(all []folderArchive, live []string) bool {
	lacks := func(table string) bool { return !slices.Contains(a.Tables, table) }
	if slices.ContainsFunc(coreTables, lacks) {
		return true
	}
	for _, b := range all {
		if b.Created > a.Created && b.Version != a.Version {
			continue
		}
		if slices.ContainsFunc(b.Tables, func(table string) bool { return lacks(table) && slices.Contains(live, table) }) {
			return true
		}
	}
	return false
}

// read takes the manifest of the archive at path, and the names of the
// tables from the dump when the manifest has none. An archive with damaged
// content has no tables; err is a file that can't be read or the end of ctx.
func (a *folderArchive) read(ctx context.Context, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	in := &watchedReader{r: f, ctx: ctx}
	content := func() error {
		unzipped, err := gzip.NewReader(in)
		if err != nil {
			return err
		}
		archive := tar.NewReader(unzipped)
		for {
			header, err := archive.Next()
			if err != nil {
				return err
			}
			switch header.Name {
			case "manifest.json":
				raw, err := io.ReadAll(io.LimitReader(archive, 64<<20))
				if err != nil {
					return err
				}
				var m Manifest
				m, a.listed = readManifest(raw)
				a.Created, a.Version = m.Created, m.ConsoleVersion
				if a.listed {
					a.Tables, a.missing = m.Tables, len(m.Missing) > 0
					for _, lacks := range m.Missing {
						a.lacks = append(a.lacks, lacks.Table)
					}
					return nil
				}
			case "console/data.json":
				a.Tables, err = DumpTables(archive)
				return err
			}
		}
	}
	if content(); in.err != nil {
		return fmt.Errorf("check %s: %w", path, in.err)
	}
	return nil
}

// watchedReader keeps the error of a read that failed, to tell it from
// damaged content, and ends with ctx.
type watchedReader struct {
	r   io.Reader
	ctx context.Context
	err error
}

func (w *watchedReader) Read(p []byte) (int, error) {
	if w.err == nil {
		w.err = w.ctx.Err()
	}
	if w.err != nil {
		return 0, w.err
	}
	n, err := w.r.Read(p)
	if err != nil && err != io.EOF {
		w.err = err
	}
	return n, err
}
