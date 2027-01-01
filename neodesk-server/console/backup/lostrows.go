package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/branding"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/logging"
)

// LostRows are the tables whose rows the database can't give a backup any
// more: a damaged one, and one a repair emptied that no restore has filled.
// The value is the time from which on the backups hold the table empty, zero
// for a damaged one, which a backup says it lacks. As long as there are any,
// the newest backup with the rows of each stays, whatever the number to keep
// says.
type LostRows map[string]time.Time

// LostRowsOf reads them for the database db; path is its file, "" on
// PostgreSQL.
func LostRowsOf(db *store.DB, path string) (LostRows, error) {
	lost := LostRows{}
	for _, table := range db.DamagedTables() {
		lost[table] = time.Time{}
	}
	if path == "" {
		return lost, nil
	}
	state, err := ReadRepairState(path)
	if err != nil {
		return nil, fmt.Errorf("the state of the last repair: %w", err)
	}
	if state != nil {
		for _, table := range state.Unfilled {
			lost[table] = state.emptiedAt(table)
		}
	}
	return lost, nil
}

// LostRows is LostRowsOf for the database of the service.
func (s *Service) LostRows() (LostRows, error) { return LostRowsOf(s.o.Store, s.DatabaseFile()) }

// holders are the archives of list that stay for lost, each with the tables
// it stays for. An archive that can't be read holds nothing.
func (lost LostRows) holders(list []folderArchive) map[string][]string {
	list = slices.Clone(list)
	made := func(a folderArchive) time.Time {
		if at, err := time.Parse(time.RFC3339, a.Created); err == nil {
			return at
		}
		return a.mod
	}
	slices.SortStableFunc(list, func(a, b folderArchive) int { return made(b).Compare(made(a)) })
	out := map[string][]string{}
	for table, emptied := range lost {
		i := slices.IndexFunc(list, func(a folderArchive) bool {
			return !a.unread && slices.Contains(a.Tables, table) && !slices.Contains(a.lacks, table) && (emptied.IsZero() || made(a).Before(emptied))
		})
		if i >= 0 {
			out[list[i].name] = append(out[list[i].name], table)
		}
	}
	for _, tables := range out {
		slices.SortFunc(tables, coreFirst)
	}
	return out
}

// Holders are the archives at paths that hold lost rows and have to stay,
// each with the tables it stays for.
func (s *Service) Holders(ctx context.Context, paths []string) (map[string][]string, error) {
	lost, err := s.LostRows()
	if err != nil || len(lost) == 0 {
		return nil, err
	}
	var list []folderArchive
	for _, path := range paths {
		info, err := os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) || err == nil && !info.Mode().IsRegular() {
			continue
		} else if err != nil {
			return nil, err
		}
		a := folderArchive{name: path, mod: info.ModTime()}
		if err := a.read(ctx, path); ctx.Err() != nil {
			return nil, ctx.Err()
		} else if err != nil {
			logging.Logf("backup", "Whether this backup holds the rows of a damaged or emptied table is unknown, it can't be read: %s", err.Error())
			a.unread = true
		}
		list = append(list, a)
	}
	return lost.holders(list), nil
}

// HoldersIn is Holders for the full backups in a folder.
func (s *Service) HoldersIn(ctx context.Context, dir string) (map[string][]string, error) {
	complete, incomplete, err := listArchives(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var paths []string
	for _, a := range slices.Concat(complete, incomplete) {
		paths = append(paths, dir+string(os.PathSeparator)+a.name)
	}
	return s.Holders(ctx, paths)
}

// emptiedAt is when a repair emptied table.
func (s *RepairState) emptiedAt(table string) time.Time {
	if at, ok := s.Since[table]; ok {
		return at
	}
	return s.At
}

// EmptiedFirst is when the first of the unfilled tables was emptied, zero
// without one.
func (s *RepairState) EmptiedFirst() time.Time {
	var first time.Time
	if s == nil {
		return first
	}
	for _, table := range s.Unfilled {
		if at := s.emptiedAt(table); first.IsZero() || at.Before(first) {
			first = at
		}
	}
	return first
}

// heldRows says whether a backup made at created has the rows a repair took
// from table. A backup without a time counts as an old one.
func (s *RepairState) heldRows(table, created string) bool {
	at, err := time.Parse(time.RFC3339, created)
	return err != nil || at.Before(s.emptiedAt(table))
}

// filled takes tables out of the emptied ones.
func (s *RepairState) filled(tables ...string) {
	s.Unfilled = slices.DeleteFunc(s.Unfilled, func(name string) bool { return slices.Contains(tables, name) })
	for _, table := range tables {
		delete(s.Since, table)
	}
}

// noteFilled notes that a restore of a whole part, from a backup made at
// created, brought tables back; nil means all.
func (s *Service) noteFilled(created string, tables []string) error {
	path := s.DatabaseFile()
	if path == "" {
		return nil
	}
	state, err := ReadRepairState(path)
	if err != nil || state == nil {
		return err
	}
	var back []string
	for _, table := range state.Unfilled {
		if (tables == nil || slices.Contains(tables, table)) && state.heldRows(table, created) {
			back = append(back, table)
		}
	}
	if len(back) == 0 {
		return nil
	}
	state.filled(back...)
	return SaveRepairState(path, *state)
}

// createdOf is the time a manifest names, "" without one.
func createdOf(manifest any) string {
	text, _ := branding.Field(manifest, "_created").(string)
	return strings.TrimSpace(text)
}
