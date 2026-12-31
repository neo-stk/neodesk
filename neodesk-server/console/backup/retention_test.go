package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Which backups go when a folder holds more than the retention keeps.
func TestPrune(t *testing.T) {
	in := newInstall(t, "sqlite")
	core := []string{"audit_log", "peers", "users"}
	old := func(created, version string, tables ...string) []byte {
		return unlistedArchive(t, created, version, tables)
	}
	listed := func(missing string) []byte {
		archive, err := CreateTarGz([]Entry{{Name: "manifest.json", Data: []byte(`{"tables":["users"]` + missing + `}`)}}, 1)
		if err != nil {
			t.Fatal(err)
		}
		return archive
	}
	whole, short := listed(""), old("2026-11-05", "4.3.4", "peers")
	incomplete := listed(`,"missing":[{"table":"users","reason":"x"}]`)
	type file struct {
		name string // the time in the name; the first is the newest
		data []byte
	}
	for _, c := range []struct {
		what  string
		keep  int
		files []file
		goes  string
	}{
		{"complete ones up to the number", 2, []file{{"5", whole}, {"4", whole}, {"3", whole}, {"2", whole}}, "3 2"},
		{"incomplete ones don't count, only the newest stays", 2,
			[]file{{"6-incomplete", incomplete}, {"5", whole}, {"4-incomplete", incomplete}, {"3", whole}}, "4-incomplete"},
		{"an incomplete one without its name", 1, []file{{"6", incomplete}, {"5", whole}, {"4", whole}}, "4"},
		{"complete ones of an older version count", 2, []file{{"5", whole}, {"4", old("2026-11-04", "4.3.4", core...)}, {"3", old("2026-11-03", "4.3.4", core...)}}, "3"},
		{"short ones never push the complete one out", 2, []file{{"5", short}, {"4", short}, {"3", old("2026-11-03", "4.3.4", core...)}}, "4"},
		{"nothing goes without a complete one", 1, []file{{"5", short}, {"4", short}, {"3", []byte("damaged")}}, ""},
		{"a damaged one goes before a complete one", 2, []file{{"5", whole}, {"4", []byte("damaged")}, {"3", old("2026-11-03", "4.3.4", core...)[:200]}, {"2", whole}}, "4 3"},
		{"a table an older one has", 1,
			[]file{{"5", old("2026-11-05", "4.3.4", core...)}, {"4", old("2026-11-04", "4.3.3", append([]string{"settings"}, core...)...)}}, "5"},
		{"a table a newer version brought", 1,
			[]file{{"5", old("2026-11-05", "4.3.4", append([]string{"settings"}, core...)...)}, {"4", old("2026-11-04", "4.3.3", core...)}}, "4"},
	} {
		dir := t.TempDir()
		for i, f := range c.files {
			path := filepath.Join(dir, "neodesk-backup-"+f.name+".tar.gz")
			at := time.Date(2026, 11, 20-i, 0, 0, 0, 0, time.UTC)
			for _, path := range []string{path, path + ".sha256"} {
				if err := os.WriteFile(path, f.data, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chtimes(path, at, at); err != nil {
				t.Fatal(err)
			}
		}
		known := map[string]Checked{}
		deleted, err := Prune(t.Context(), in.db, dir, c.keep, known, nil)
		if err != nil {
			t.Fatalf("%s: %v", c.what, err)
		}
		for i, name := range deleted {
			deleted[i] = strings.TrimSuffix(strings.TrimPrefix(name, "neodesk-backup-"), ".tar.gz")
		}
		want := strings.Fields(c.goes)
		slices.Sort(want)
		slices.Sort(deleted)
		if !slices.Equal(deleted, want) {
			t.Errorf("%s: deleted %q, want %q", c.what, deleted, want)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 2*(len(c.files)-len(want)) {
			t.Errorf("%s: %d files left", c.what, len(entries))
		}
	}
}

// An older archive is read once. One that can't be read stays, doesn't
// count, and doesn't keep the others from going.
func TestPruneReadsAnOlderArchiveOnce(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads every file")
	}
	in := newInstall(t, "sqlite")
	dir := t.TempDir()
	file := func(day string) string { return filepath.Join(dir, "neodesk-backup-"+day+".tar.gz") }
	for i, day := range []string{"01", "02", "03", "04", "05"} {
		if err := os.WriteFile(file(day), unlistedArchive(t, "2026-11-"+day, "4.3.4", []string{"audit_log", "peers", "users"}), 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Date(2026, 11, 1+i, 0, 0, 0, 0, time.UTC)
		if err := os.Chtimes(file(day), at, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(os.Chmod(file("02"), 0), os.Chmod(file("05"), 0), os.Symlink("nothing", file("06"))); err != nil {
		t.Fatal(err)
	}
	known := map[string]Checked{}
	if deleted, err := Prune(t.Context(), in.db, dir, 2, known, nil); err != nil || !slices.Equal(deleted, []string{"neodesk-backup-01.tar.gz"}) {
		t.Fatalf("beside files that can't be read: %q %v", deleted, err)
	}
	// what was read is known now, the file isn't opened again
	if err := os.Chmod(file("04"), 0); err != nil {
		t.Fatal(err)
	}
	if deleted, err := Prune(t.Context(), in.db, dir, 1, known, nil); err != nil || !slices.Equal(deleted, []string{"neodesk-backup-03.tar.gz"}) || len(known) != 1 {
		t.Fatalf("deleted %q %v, known %v", deleted, err, known)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if deleted, err := Prune(ctx, in.db, dir, 1, map[string]Checked{}, nil); err == nil || len(deleted) != 0 {
		t.Errorf("after the caller went away: %q %v", deleted, err)
	}
}
