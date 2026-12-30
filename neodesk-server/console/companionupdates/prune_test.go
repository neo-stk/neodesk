package companionupdates

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/neodeskapp/neodesk/neodesk-server/console/companionreleases"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store"
	"github.com/neodeskapp/neodesk/neodesk-server/console/store/storetest"
)

// TestOldReleasesGo: of the imported releases the newest three stay, the one a
// group is pinned to, one that was imported a moment ago, and the newest that
// Companions can update to; everything stays while the automatic import is
// paused or the pins can't be read (#1492).
func TestOldReleasesGo(t *testing.T) {
	ctx := context.Background()
	storetest.EachMigrated(t, func(t *testing.T, db *store.DB) {
		data := t.TempDir()
		now := time.Now()
		releases := companionreleases.New(companionreleases.Options{DataDir: data})
		s := New(Options{Store: db, Releases: releases, DataDir: data, Now: func() time.Time { return now }})
		put := func(tag string, signed bool, age time.Duration) {
			release(t, releases, tag, signed)
			dir := filepath.Join(releases.Root(), tag)
			files, _ := os.ReadDir(dir)
			for _, f := range files {
				if err := os.Chtimes(filepath.Join(dir, f.Name()), now.Add(-age), now.Add(-age)); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chtimes(dir, now.Add(-age), now.Add(-age)); err != nil {
				t.Fatal(err)
			}
		}
		const month = 30 * 24 * time.Hour
		put("companion-v1.0.0", true, month)
		put("companion-v1.1.0", true, month)
		put("companion-v1.2.0", true, time.Hour)
		put("companion-v1.3.0", true, month)
		put("companion-v1.9.0", true, month)
		for _, tag := range []string{"companion-v1.10.0", "companion-v1.11.0", "companion-v1.12.0"} {
			put(tag, false, month)
		}
		put("my-notes", false, month)
		tags := func() []string {
			var out []string
			for _, r := range releases.ListCached() {
				out = append(out, r.Tag)
			}
			slices.Sort(out)
			return out
		}
		all := tags()

		if _, err := db.Exec(ctx, "INSERT INTO settings (key, value) VALUES (?, ?)", rolloutKey, "no json"); err != nil {
			t.Fatal(err)
		}
		s.prune(ctx)
		if got := tags(); !slices.Equal(got, all) {
			t.Fatalf("with pins that can't be read: %v", got)
		}
		if _, err := db.Exec(ctx, "UPDATE settings SET value = ? WHERE key = ?", `{"production":{"tag":"companion-v1.1.0","version":"1.1.0","at":1}}`, rolloutKey); err != nil {
			t.Fatal(err)
		}
		if _, err := releases.SetPaused(true, "admin"); err != nil {
			t.Fatal(err)
		}
		s.prune(ctx)
		if got := tags(); !slices.Equal(got, all) {
			t.Fatalf("while the import is paused: %v", got)
		}
		if _, err := releases.SetPaused(false, "admin"); err != nil {
			t.Fatal(err)
		}
		s.prune(ctx)
		want := []string{"companion-v1.1.0", "companion-v1.10.0", "companion-v1.11.0", "companion-v1.12.0", "companion-v1.2.0", "companion-v1.9.0", "my-notes"}
		if got := tags(); !slices.Equal(got, want) {
			t.Fatalf("what stays:\n got %v\nwant %v", got, want)
		}
		entries, _ := os.ReadDir(releases.Root())
		if len(entries) != len(want) {
			t.Fatalf("something is left of the removed ones: %v", entries)
		}
	})
}
